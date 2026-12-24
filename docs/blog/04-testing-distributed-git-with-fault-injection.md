# Testing distributed Git with fault injection

*Halyard research notes, part 4 of 7*

**Abstract.** The safety claims in posts 2 and 3 are only as good as the failures we have tried. Halyard tests them with `storage.Faulty`, a wrapper around the object store contract that fails, delays, or disconnects individual operations deterministically, including the nasty case where a write lands and its acknowledgement is lost. We describe the wrapper, what it can and cannot model, and then the twelve scripted failure scenarios of `tests/fault-injection`, with the result of their most recorded run. The honest summary: all twelve pass, with zero acknowledged commits lost and zero duplicated operations, but the scenarios are fixed scripts, the recorded run predates later fixes, and the scripts are not where the interesting bugs were. Randomized testing found those (post 7).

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

## 2. The twelve scenarios

At the time this post was first written the `tests/fault-injection` directory was empty and each scenario was covered, if at all, by adjacent unit tests. It now holds twelve scripted scenarios (`scenarios_test.go`) driven by a harness that writes a machine-readable report, `tests/fault-injection/results/latest.json`. The most recent recorded run has `generated_at` 2026-12-23T06:14:06Z and every scenario has `passed: true`, `lost_acked_commits: 0` and `duplicated_operations: 0`:

| # | Scenario | acked commits | recovery ms | what it asserts |
|---|---|---|---|---|
| 1 | Node crash during push | 3 | 1058.867 | the interrupted push is unpublished or published once; retry through another node succeeds; the restarted node cleans its stale ref lock |
| 2 | Upload succeeds, index publication fails | 2 | 99.546 | index untouched, orphans collected, retry succeeds |
| 3 | Index published, gateway crashes before responding | 2 | 30.703 | exactly one WAL entry after the dropped response |
| 4 | Two concurrent pushes, same branch | 25 | 0 | 12 rounds, one winner each, 12 losers rejected then rebased and accepted |
| 5 | Gossip lost | 6 | 0.132 | the replica dropped 6 datagrams and still converged via anti-entropy |
| 6 | Gossip out of order | 11 | 40.804 | 4 stale and 2 duplicate hints, converged to seq 11 |
| 7 | Replica offline during several pushes | 7 | 124.415 | 6 missed entries applied incrementally on first read |
| 8 | Replica returns stale | 14 | 88.796 | log compacted (1 merge) and collected while away; the replica converged |
| 9 | Local repository corrupted | 4 | 78.983 | scrub found corrupt packs and rebuilt from object storage |
| 10 | Compaction crashes halfway | 11 | 12.381 | crash left the index intact; retry merged 10 pointers into 1 |
| 11 | Object store unavailable | 3 | 111.502 | writes failed cleanly, reads failed closed, full recovery after the outage |
| 12 | Two gateways publish concurrently | 3 | 0 | same branch: one winner; 8 parallel branch creations all published |

The "what it asserts" column paraphrases the `expected` and `observed` fields of the report; the numbers are copied from the file. The adjacent unit tests that the earlier version of this post listed still exist and still matter: `TestDuplicateAfterLostAck` and `TestSameBranchRaceExactlyOneWins` at the index layer, `TestAllGossipLostAntiEntropyStillConverges` and `TestReadsAreFreshEvenWithoutGossip` for gossip, `TestStaleReplicaRecoversAfterCompactionAndGC` and `TestStaleReplicaStateAheadOfIndexRebuilds` for stale replicas, `TestCorruptedLocalRepoIsDetectedAndRebuilt` and `TestTamperedPackInStoreIsRejected` for corruption, `TestCrashBeforeIndexPublishLeavesRepoIntact` and `TestCompactionRacesWithPushes` for compaction. Two examples from the scenarios, because they changed our minds:

**Scenario 3 and the lost acknowledgement.** The lost-ack case is exactly `Rule{After: true}` on `putif`: the CAS lands and the caller sees an error. At the index layer `TestDuplicateAfterLostAck` shows that a retry with the same id reports `Duplicate`. A Git client cannot supply an id, so the node-level retry is recognized by `alreadyApplied` in `node.Push`, which accepts the retry when the conflicting ref already holds the value the push wanted (post 2). The scenario exercises that path end to end, including the case where the client library retries a POST transparently; there is still no dedicated unit test of `alreadyApplied`.

**Scenario 12 found a bug.** The commit history records that scenario 12 (two gateways publishing concurrently) exposed a rebuild-under-concurrent-push bug in the replica, fixed in 05d6212 by retrying a sync against a fresh index before declaring a replica damaged. That was the first sign that the local replica handling had races that scripted scenarios could only hit by luck, which is why we built the randomized harness.

## 3. What the tests do not prove

- They validate logic against `Memory` (mutex CAS) and, for S3, against whichever store `DGIT_S3_ENDPOINT` points at; they do not prove behaviour on a real WAN with real partial failures.
- The in-process cluster shares memory, so "node crash" is a cancelled context or a flag and a deleted directory, not a killed process.
- The recorded report was generated before the write-once key change, the node repair and lease changes and the compaction rule change (commits 8f12d1d, c0f690a, 790a4bc). It must be regenerated before it is quoted as evidence for the current code.
- Race tests are statistical. 400 racing publishes that never produce two winners is evidence supporting the proof in post 2, not a substitute for it. The race detector (`make race`) is the tool for data races, separate from logical races.
- None of this is a performance claim. `docs/benchmarks.md` describes exploratory runs on a loaded machine; we quote no benchmark numbers here. The `recovery_ms` values are wall clock on a shared host.

## 4. Related work

*General background, not a claim about the article.* Fault injection at a narrow interface is an old idea in dependable systems: failpoints inside storage engines, Jepsen-style external fault injection against running clusters with a history checker, and deterministic simulation (as used for some distributed databases), where all nondeterminism is controlled by one seeded scheduler. Halyard's wrapper sits at the weakest-but-cheapest end: it injects at one interface, is deterministic by construction, and checks invariants on durable state, but has no history checker and no scheduler control. The history checker exists elsewhere in the repository, in the Jepsen-style harness of post 7, which layers a seeded workload and nemesis on top of this wrapper. Its merit is that the interface is small enough, a single CAS plus immutable objects, that covering it covers the protocol's atomic steps.

## 5. Limitations and next steps

- The scenarios are fixed scripts; they show that the specified failures are handled, not that all interleavings are. Post 7 is about what randomization added.
- A process-kill test harness (a subprocess killed with `SIGKILL` mid-push) is still missing; kills in the harnesses are in-process.
- Real-network partitions and delayed delivery are untested; gossip loss and reordering are injected at the receiver.
- The fault-injection report needs regenerating on the current tree.
- Crashes at every point of a push (after the pack `Put`, after the entry `Put`, between the local prepare and commit) are not individually injected.

Next: [post 5](05-geometric-compaction-in-the-log.md), on how the log stays short. Randomized testing is post 7.
