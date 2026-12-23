# Testing distributed Git with fault injection

*Halyard research notes, part 4 of 5*

**Abstract.** The safety claims in posts 2 and 3 are only as good as the failures we have tried. Halyard tests them with `storage.Faulty`, a wrapper around the object store contract that fails, delays, or disconnects individual operations deterministically, including the nasty case where a write lands and its acknowledgement is lost. We describe the wrapper, what it can and cannot model, and then audit the twelve failure scenarios the project requires, stating for each whether a test exists today, what that test really proves, and what remains planned. The honest summary: several scenarios are covered at the unit or integration level, none of the twelve has a dedicated end-to-end fault-injection test yet, and the dedicated suite (`tests/fault-injection`) is still empty at the time of writing.

**Thesis.** For a system whose correctness rests on a few atomic primitives, the cheapest effective test strategy is to inject faults at the primitive boundary (the store contract) and assert invariants on the durable state, not on call traces.

## 1. The wrapper

`internal/storage/faulty.go` wraps any `Store`. A `Rule` selects operations by name and key substring, and says what to do:

```go
type Rule struct {
	Op          string
	KeyContains string
	// After makes the operation take effect and then report failure, which
	// models "write succeeded but the acknowledgement was lost".
	After bool
	Err   error
	Delay time.Duration
	// Times limits how often the rule fires; 0 means unlimited.
	Times int
	fired int
}
```

Operations are `get`, `getifchanged`, `put`, `putif`, `delete`, `list`, or `*`. Beyond rules there are two global controls, `SetDown(true)` (every call returns `ErrUnavailable`, a full outage) and `Calls(op)` (how many times an operation was invoked, useful for asserting "the client retried exactly once").

The decisive design choice is the `After` flag. Most mocks can only fail before an operation. Real object stores also fail *after* applying it: a timeout on the response, a dropped connection, a gateway crash between the store's commit and the reply. For a CAS protocol this is the dangerous case, since the caller believes it lost a race that it actually won. `run` implements it by executing the inner call first and only then reporting the injected error:

```go
err := fn()
if after != nil && err == nil {
	return after.err()
}
return err
```

`TestFaulty` pins the semantics down. After a `putif` rule with `After: true` fires, the caller sees `ErrInjected`, yet a subsequent `Get` finds the data. After a plain rule on `put`, the caller sees the error and a `Get` returns `ErrNotFound`. A shared conformance test runs against the wrapper too, so an unarmed `Faulty` is behaviourally identical to its inner store.

**Determinism.** Rules are matched under a mutex, the first matching unexhausted rule wins, and `Times` counts firings, so `Times: 1` fires on exactly one call even under concurrent callers. There is no randomness in the wrapper. (The gossip layer has its own receiver-side drop rate and jitter, which is probabilistic; the tests that use it set the drop rate to 1 to stay deterministic.)

### 1.1 What it cannot model

A fault model is a claim about which failures we consider. This one covers failures that surface as errors or delays at the store interface. It does **not** cover:

- **A process crash.** An injected error makes the caller return; it does not kill goroutines mid-function. "Crash at step k" is modelled as "step k fails and the caller gives up". This is faithful for steps separated by store calls, because everything durable goes through the store, and imprecise for local state such as the half-written files of a bare repository.
- **Torn or partial objects.** A `Put` either applies fully or not at all.
- **A non-atomic `PutIf`.** The wrapper deliberately cannot make CAS misbehave, because post 2's safety is conditional on it. Whether a real store honours CAS is tested against that store (`TestS3CASRace`, per `docs/s3-notes.md`), not by faking failure here.
- **Stale reads.** The wrapper cannot return an old version from `Get`, so it does not exercise stores with weaker read consistency.
- **Time and clocks.** `Delay` slows an operation. There are no clock skew or lease faults, which Halyard does not rely on.

## 2. The twelve required scenarios

The status below was determined by reading `internal/` and `tests/` at the time of writing. The directories `tests/fault-injection` and `tests/concurrency` exist but contain no tests yet. Roadmap milestone M9 ("Fault-injection suite (12 scenarios)") is unchecked. Where we say "tested" we mean a named test asserts the relevant behaviour; "partial" means a test covers an adjacent or lower-level version of the scenario; "planned" means nothing asserts it.

| # | Scenario | Status | What exists |
|---|---|---|---|
| 1 | Node crash during push | Partial | `TestKillNodeContinueOnOtherAndRebuild`, `TestGatewayFailsOverWhenPreferredNodeDies` |
| 2 | Upload succeeds, index publication fails | Partial | `TestOutageIsRetriedThenSurfaced`; compaction analogue `TestCrashBeforeIndexPublishLeavesRepoIntact` |
| 3 | Index published, gateway crashes before responding | Partial | `TestDuplicateAfterLostAck` (index level) |
| 4 | Two concurrent pushes, same branch | Tested at index level | `TestSameBranchRaceExactlyOneWins`; `TestPushRejectedWhenBehind` (sequential, real git) |
| 5 | Gossip lost | Tested | `TestDropAll`, `TestAllGossipLostAntiEntropyStillConverges`, `TestReadsAreFreshEvenWithoutGossip` |
| 6 | Gossip out of order | Tested at gossiper level | `TestDeliveryDedupeAndStale` |
| 7 | Replica offline during multiple pushes | Tested | `TestReplicaCatchesUpAndIsFresh`, `TestKillNodeContinueOnOtherAndRebuild` |
| 8 | Replica returns stale | Tested | `TestStaleReplicaRecoversAfterCompactionAndGC`, `TestStaleReplicaStateAheadOfIndexRebuilds` |
| 9 | Local repository corrupted | Tested | `TestCorruptedLocalRepoIsDetectedAndRebuilt`, `TestTamperedPackInStoreIsRejected` |
| 10 | Compaction crashes halfway | Tested for one crash point | `TestCrashBeforeIndexPublishLeavesRepoIntact`, `TestCompactionRacesWithPushes` |
| 11 | Object store unavailable | Partial | `TestOutageIsRetriedThenSurfaced`, `Faulty.SetDown` in `TestFaulty` |
| 12 | Two gateways publish concurrently | Partial | same index-level race as 4; no concurrent test through two nodes |

Now each in turn, with the claim it supports.

### 1. Node crash during push (partial)

Design claim: a crash anywhere before the index CAS leaves no visible trace (post 2, I2), and a crash after it loses nothing acknowledged.

What exists: `TestKillNodeContinueOnOtherAndRebuild` disables a node, deletes its repository directory, continues pushing through another node, then revives the first node and checks it rebuilds to the newest commit with a clean `fsck`. `TestGatewayFailsOverWhenPreferredNodeDies` kills the rendezvous-preferred node for a repository and pushes and clones through the gateway. Both kill a node *between* pushes, not during one. Planned: fail the pack `Put` for a given push, then the entry `Put`, then the CAS, assert after each that a fresh replica sees only the old head, and that a retry succeeds.

### 2. Upload succeeds but index publication fails (partial)

`TestOutageIsRetriedThenSurfaced` takes the store down and asserts `Publish` retries and then returns `ErrTooManyRetries` instead of hanging or succeeding. That covers the CAS-unreachable half. The staged-but-unpublished state is tested for compaction by `TestCrashBeforeIndexPublishLeavesRepoIntact`:

```go
// The compactor dies when it tries to publish the merged pointer.
f.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json"})
c := e.compactor(t, f)
if _, err := c.Compact(ctx, "o/r"); err == nil {
	t.Fatal("expected injected failure")
}
after, _, _ := index.Load(ctx, mem, "o/r")
if after.LastSeq != before.LastSeq || len(after.Entries) != len(before.Entries) || after.Frontier != 0 {
	t.Fatal("failed compaction must not change the index")
}
```

The same pattern applies to a push, and the push version is **planned**: a `putif` rule on `index.json`, call `refs.Manager.Commit`, assert the index is unchanged and a new replica does not see the push, then clear the rule and retry with the same id.

### 3. Index published, gateway crashes before responding (partial)

The lost-ack case is exactly `Rule{After: true}` on `putif`. `TestDuplicateAfterLostAck` (quoted in post 2) proves the index layer reports `Duplicate` and `last_seq` stays 1. What is **not** tested is the end-to-end version: a Git client whose connection dies after the CAS and which retries. As post 2 explains, that path relies on `alreadyApplied` in `node.Push` and not on id matching, and it has no test. This is the scenario where we would most like a real test, because it is where the code and the protocol document disagree.

### 4. Two concurrent pushes to the same branch (tested at index level)

`TestSameBranchRaceExactlyOneWins` runs eight racing publishers for 50 rounds and requires one success and seven `*RefConflict`. `TestPushRejectedWhenBehind` shows stock `git push` being rejected when behind, but sequentially. A concurrent race through real nodes and real Git is planned.

### 5. Gossip lost (tested)

Three tests, each asserting a different layer. `TestDropAll`: nothing reaches the handler. `TestAllGossipLostAntiEntropyStillConverges`: a node that drops every datagram still converges through anti-entropy, and the test checks `Dropped > 0` so it fails if loss was never exercised. `TestReadsAreFreshEvenWithoutGossip`: with no gossip at all, reads are fresh (R2 in post 3).

### 6. Gossip out of order (tested at gossiper level)

`TestDeliveryDedupeAndStale` sends sequence numbers 5, 5, 3, 6 and asserts the handler saw `[5 6]`. This tests the dedupe and staleness logic by feeding it an out-of-order sequence. It does not inject real network reordering through the delay and jitter knobs, and no test asserts convergence under those delays. Because hints cannot affect state (G1 in post 3), the integration claim is argued, not tested.

### 7. Replica offline through several pushes (tested)

`TestReplicaCatchesUpAndIsFresh` syncs a replica, publishes three more pushes, then syncs again and asserts `Applied == 3`, no rebuild, sequence 4, correct head, and a clean `fsck`.

### 8. Replica returns stale (tested)

Two tests. `TestStaleReplicaRecoversAfterCompactionAndGC` merges and deletes the entries a stale replica needs, then asserts the replica still converges to the right head. `TestStaleReplicaStateAheadOfIndexRebuilds` covers the opposite staleness: state claiming a sequence the store never had.

### 9. Local repository corrupted (tested, with a caveat)

`TestCorruptedLocalRepoIsDetectedAndRebuilt` deletes all local pack files, publishes another push, and asserts the next sync rebuilds. As post 3 explains, this relies on a publication forcing work; corruption at the current version is not detected. `TestTamperedPackInStoreIsRejected` covers store-side corruption.

### 10. Compaction crashes halfway (tested for one crash point)

The test above kills the compactor at the index CAS, after the compaction entry and its pack were uploaded, and asserts the index is untouched, a new replica still rebuilds the exact head, and a retry succeeds and reuses the leftover objects. `TestCompactionRacesWithPushes` interleaves compaction with 12 pushes over 5 rounds and asserts `last_seq == 15` (nothing lost or duplicated). Crashes at other points (during the compaction entry or pack upload, during `Collect`) are not individually injected.

### 11. Object store unavailable (partial)

`SetDown(true)` makes every operation return `ErrUnavailable`; at the index layer this surfaces as `ErrTooManyRetries`. At the node layer the design says reads fail closed (`Fresh` returns an error and the smart HTTP handler reports "freshness check failed"), but no test brings a node's store down and asserts the HTTP outcome.

### 12. Two gateways publish concurrently (partial)

Gateways are stateless and any node can publish, so this reduces to scenario 4 across nodes sharing one store. The index race proves the core; a test with two real nodes pushing the same ref concurrently is planned.

## 3. What the tests do not prove

- They validate logic against `Memory` (mutex CAS) and, for S3, against whichever store `DGIT_S3_ENDPOINT` points at; they do not prove behaviour on a real WAN with real partial failures.
- The in-process cluster shares memory, so "node crash" is a flag (`SetDisabled`) and a deleted directory.
- Race tests are statistical. 400 racing publishes that never produce two winners is evidence supporting the proof in post 2, not a substitute for it. The race detector (`make race`) is the tool for data races, separate from logical races.
- None of this is a performance claim. `docs/benchmarks.md` does not exist and we quote no numbers.

## 4. Related work

*General background, not a claim about the article.* Fault injection at a narrow interface is an old idea in dependable systems: failpoints inside storage engines, Jepsen-style external fault injection against running clusters with a history checker, and deterministic simulation (as used for some distributed databases), where all nondeterminism is controlled by one seeded scheduler. Halyard's wrapper sits at the weakest-but-cheapest end: it injects at one interface, is deterministic by construction, and checks invariants on durable state, but has no history checker and no scheduler control. Its merit is that the interface is small enough, a single CAS plus immutable objects, that covering it covers the protocol's atomic steps.

## 5. Limitations and next steps

- The twelve-scenario suite is not written. The fastest improvement is a `tests/fault-injection` package that, for each of the planned items above, uses `Faulty` with `After` and `Times` rules around real nodes and asserts the invariants: refs in the index equal refs on every replica after repair, `last_seq` is dense, no acknowledged push is missing.
- A process-kill test harness (a subprocess killed with `SIGKILL` mid-push) is needed to go beyond "the call returns an error".
- Real-network partitions and delayed delivery are untested.
- A cross-check against a model (replaying the WAL entries and comparing to a reference Git) would turn the current spot assertions into a history check.

Next: [post 5](05-geometric-compaction-in-the-log.md), on how the log stays short.
