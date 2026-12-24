# Garbage collection races and the model checker

*Halyard research notes, part 6 of 7*

**Abstract.** Halyard's publication protocol is easy to argue safe: stage immutable objects, publish with one compare-and-swap, and nothing is visible until the CAS succeeds. The argument has a hole at the edge, where the garbage collector deletes objects that the protocol itself calls garbage. We wrote a TLA+ specification and an independent Go explicit-state checker of the protocol, ran five weak spots we had flagged in earlier posts, and found that one of them, a race between `Collect` and a retried push, is real. We reproduced it against the code with two failing tests and fixed it in decision D16 with three rules: write-once attempt keys, a publish deadline and a minimum retention. This post tells the story with the traces the checker printed, states what the fixed model does and does not prove, and lists the assumptions that remain. The model checking is bounded and partial, and we say exactly where it stopped.

**Thesis.** Safe deletion in a CAS-published log needs two things beyond "the index does not reference it": a stable verdict about the object, which write-once keys give, and a guarantee that an object judged old can no longer become referenced, which a publish deadline together with a retention margin gives.

## 1. The hole in the early design

Posts 2 and 5 describe the stage-then-publish structure. A push uploads a pack and a WAL entry under keys derived from content (the pack sha256) and from the idempotency id (the entry). Nothing is visible until the index CAS references them. A crash or a lost CAS leaves the objects behind as garbage, and `Collect` removes entries that the index does not reference and that are older than a retention window.

The early design had three properties that look harmless one at a time:

1. Keys were deterministic. A retry of the same push id wrote the same entry key. Two pushes with byte-identical packs wrote the same pack key.
2. `Collect` took a snapshot (list the store, read the index), decided an object was expired, and later deleted it by key, with no condition.
3. `Collect` accepted any retention, including one shorter than a slow push.

Together they let a delete land on an object that a client had just re-uploaded and published.

## 2. What we modelled

The specification and the Go checker (`formal/Halyard.tla`, `formal/model`) encode the same variables and transitions: one mutable index key with a versioned CAS, write-once other keys, clients that stage, validate, publish, acknowledge and may crash or lose the acknowledgement after any step, compactors that plan an adjacent run and publish one CAS, a collector that scans and then deletes object by object, replicas that apply pointers or rebuild, and a ghost history used only by invariants. The invariants include `NoLostUpdate`, `AckedNotLost`, `NoDangling` (the index never points at a missing entry or pack), `IdemPerId` and the action property `GcNeverDeletesProtected`. Details and limits are in `docs/formal-verification.md`; we quote its numbers below and add none.

Two switches matter for this post. `GcSnapshot=TRUE` makes the collector delete from its stale scan, as `Collect` does. `RetSafe` says whether the retention exceeds the staged-to-publish time; `RetSafe=false` lets the collector treat an object of an in-flight attempt as expired.

Before the weak spots, the baseline. With the faithful configuration (`TestFaithfulHolds`: 2 pushes, 1 ref, NV=1, 1 compactor, 1 replica, 1 GC scan, no new-id retries, `Win=4`) the checker explores 121847 states, 729339 transitions, depth 36, and all invariants hold. TLC and the Go checker agree on distinct state counts on small configurations (12769 with 2 pushes and retries, 2511 compaction, 5375 GC, 3981 replica, 47391 with 3 pushes), which cross-validates the two implementations. Six planted mutants (no CAS version check, no old-value validation, no adjacency check in compaction, GC deleting a referenced object, compaction clearing index refs, compaction dropping `refs_after`) are all caught, with traces of 5 to 23 steps. A checker that finds planted bugs is evidence that it can see this kind of bug, not that the protocol has none.

## 3. Five weak spots, run

We had written down five places where the argument leaned on an assumption. `TestWeakSpotsViolate` runs each with the assumption switched off and requires the invariant to break. Bounds: 2 pushes, 1 ref, NV=1, 1 compactor, no replicas, 1 compaction, 1 GC scan, `Win=4`, same-id retries unless noted.

| Weak spot | Switches | Result |
|---|---|---|
| (a) retention shorter than a push | `RetSafe=false` | NoDangling, 7 steps, 827 states |
| (b) `recent_ids` overflow | `Win=2`, 3 pushes, NV=2, 1 compactor | IdemPerId, 25 steps, 1849779 states |
| (c) Collect deletes from a stale scan, retry rewrites the key | `GcSnapshot=true` | GcNeverDeletesProtected, 11 steps, 6372 states |
| (c') as (c) with only a publish deadline | `RetSafe=false, GcSnapshot, Deadline` | GcNeverDeletesProtected, 11 steps |
| (c'') attempt keys but no deadline | `RetSafe=false, GcSnapshot, FreshKeys` | GcNeverDeletesProtected, 7 steps |

All five violate, so all five weak spots are real at the model level. They are not equally serious.

**(a) Retention shorter than a push.** P1 stages its pack and entry and reads the index. The collector scans and deletes the entry, because the retention elapsed while P1 was slow. P1's CAS publishes a pointer to the missing entry. This is a misconfiguration in the early code, which accepted any retention, and the reason for the deadline: a publisher must be forced to give up before the collector is allowed to act.

**(b) `recent_ids` overflow.** P1 publishes (ref 0 to 1) and loses the acknowledgement. P2 (1 to 2) and P3 (2 to 0) publish. A compaction merges pointers 1 to 2, so P1's id now lives only in `recent_ids`, which with `Win=2` has dropped it. P1 retries with the same id, the ref is back at 0, and the CAS publishes P1 a second time (ref 1 again). It needs more publications than the window between the first attempt and the retry, a ref that returns to its old value, and a retry with the same id. `node.Push` never retries with the same id (it generates a fresh `push-<random>` per request), and the window in the code is 256 (`Win=3` also violates, at 2909701 states). We did not fix this one. It is documented, and the exposure is a client library that supplies its own idempotency ids.

**(c) The Collect race.** P1 stages a pack and an entry and crashes. P1 retries with the same id. The collector scans and judges the old entry expired. P1 puts the entry again under the same key, reads the index and publishes. The collector then deletes the entry by key. The index points at nothing. This is not a configuration error. It needs only that the retry lands between the collector's scan and its delete, and that both writes name the same key.

A second variant is worse because the abstract model cannot even express it. Packs were keyed by content hash, so two different pushes with byte-identical packs shared one key. If the first push was abandoned and expired, a second push could re-upload the pack and publish while `Collect` was running. The model has one pack key per push, so it shows the entry variant only; the pack variant is evidenced by a test against the code (section 4).

## 4. Confirming it against the real code

A model finding is only a finding about the model. `internal/compaction/collect_race_test.go` places a client step at an exact point inside `Collect` with a store wrapper that runs a callback just before the first `Delete`:

```go
hs.onDelete = func(string) {
	// Attempt 2, same id: stage again and publish, then Collect resumes.
	e, _ := wal.Stage(ctx, hs, "o/r", "push-1", "n1", pack, upd(wal.ZeroSHA, "A"))
	index.Publish(ctx, hs, e, index.Options{Node: "n1"})
	published = true
}
```

After `Collect` returns, `assertNoDangling` loads the index and fails if any pointer lacks its entry or pack. `TestCollectRacesSameIDRetry` and `TestCollectRacesSharedPack` (the byte-identical pack variant) **both failed before the fix**. That is the evidence we rely on, and it is a deterministic placement of the interleaving, not a stress test.

## 5. The fix, and the alternatives we rejected

D16 makes three changes, shown in the figure.

![Write-once keys, deadline and retention](../diagrams/gc-timeline.svg)

*Figure 1. One staged attempt on a time axis. The deadline and the retention are separated by a margin; a retry stages new keys.*

1. **Write-once attempt keys.** Every staging attempt, client push or compaction merge, writes keys that carry a stamp and a nonce, `wal/<id>.<ms>-<nonce>.wal` and `packs/<sha256>.<ms>-<nonce>.pack`. No key is ever written twice. A retry, an identical pack from another push and a second compactor merging the same range all write fresh keys. A verdict "this key is older than the retention" is then stable, and no delete can race a rewrite, because there is no rewrite.
2. **Publish deadline.** `index.Publish` and `PublishBatch` refuse an entry whose `created_at`, set at the start of staging, is older than `MaxStageAge` (5 minutes), with `ErrStageExpired`. The check runs on every CAS attempt, right before the request is built. The caller stages again as a new attempt.
3. **Minimum retention.** `Collect` rejects a retention below `MinRetention` (15 minutes, three times `MaxStageAge`) with `ErrRetentionTooShort`, and deletes an orphan pack by its own key stamp, which fixes a leak (a client that died between pack and entry upload used to leave a pack that nothing ever removed).

The invariant is: an object that `Collect` may delete is older than the publish deadline, so it can no longer be published, and nothing can have rewritten it. We considered and rejected three alternatives (`docs/design-decisions.md`, D16):

- **Revalidate before delete.** Read the entry again right before deleting it. This leaves a window of one round trip between the re-read and the delete, and the store contract has no conditional delete, so it narrows the race but cannot close it. (Legacy keys written by earlier versions still get this treatment, because they can still be rewritten.)
- **Existence check before the CAS.** The publisher confirms its staged objects exist right before the CAS. A delete between the check and the CAS is still possible, so it cannot give "never acknowledged without its data". It survives as the opt-in `VerifyStaged`, which costs two LIST calls per entry and protects against deletion by something other than `Collect`, such as a bucket lifecycle rule.
- **Tombstones in the index.** Sound, but it adds a protocol round and a failure mode when the collector dies between writing a tombstone and acting on it.

The tradeoffs of the fix are visible and we accept them. A retry after a lost acknowledgement leaves one extra garbage attempt that is collected after the retention. Identical packs are no longer deduplicated across pushes. A push that stalls past the deadline fails and must be retried by the client. And safety depends on bounded clock skew relative to the retention margin.

## 6. What the model says about the fixed design

The `Fixed` configuration is `RetSafe=false, GcSnapshot=true, FreshKeys, Deadline`: the collector deletes from a stale scan, nothing is assumed about in-flight attempts, attempts use fresh keys and an attempt past its deadline can only crash. It holds at the bounds where (c), (c') and (c'') fail.

- `TestFixedHolds`: 2 pushes, same-id retries, 1 compactor, 1 GC scan: **268101 states, complete**, all invariants and `GcNeverDeletesProtected` hold.
- `TestFixedHoldsWithNewIdRetries` (retries with a fresh id as well): 1042838 states, complete, holds.
- TLC on `formal/Halyard.cfg` (the same bounds): 268101 distinct states, 1482671 generated, depth 37, no error, in 1 min 55 s on 2 workers. The distinct state count equals the Go checker's exactly.
- `formal/Legacy.cfg` (fix off, `RetSafe=FALSE`) gives NoDangling with a 7 state trace in TLC, the same shape as the Go trace of (a).

Read the table of weak spots again: (c') keeps only the deadline and still fails in 11 steps, and (c'') keeps only attempt keys and fails in 7. Neither half of the fix is enough alone. That is the useful negative result of the exercise.

## 7. What it does not say

- **It is bounded.** Small values, one ref in most runs, at most 4 pushes, window and retention abstracted, compaction size policy over-approximated by "any adjacent run of at least 2", Git contents abstracted to refs. The larger Go runs (4 pushes with retries; 3 pushes with 2 compactors and 2 replicas; 3 pushes with GC) hit a 6M state limit incomplete with no violation found before the limit, which is not a proof. TLC on the full target configuration (3 clients, 2 refs, 4 pushes, 2 replicas, GC, retries) did not complete (over 1.3M distinct states when stopped, still growing). The `Fixed` runs with replicas were stopped unfinished.
- **The deadline is modelled as atomic with the CAS.** In the implementation the check runs when the CAS request is built, so the real requirement is retention at least `MaxStageAge` plus the CAS latency plus clock skew. `MinRetention` is three times `MaxStageAge` for that reason, leaving a 10 minute margin. The model proves the protocol logic given that timing assumption, not the assumption. We have no test that skews clocks or delays a CAS across the margin.
- **It does not check liveness or freshness**, only safety invariants.
- **Weak spot (b) is open** (see above).

## 8. Related work

*General background, not a claim about the article.* The pattern of putting a stamp in an object name and refusing late publication is the lease idea in object-store form: a publisher's right to make an object visible expires at a fixed time and collection only acts after a margin. Lakehouse table formats face the same problem with unreferenced data files and use retention periods for cleanup that must exceed the longest running writer; we have not compared the details with any of them. Model checking a protocol alongside its implementation (TLA+ and an explicit-state checker in the implementation language) is a standard practice, and its value here came from the traces, not from the green runs.

## 9. Limitations

- Bounded and partial verification, as above. Nothing here is a proof of the whole protocol.
- The two timing assumptions (CAS latency and clock skew within the margin) are stated and not tested.
- The pack variant of the race is evidenced by a failing test, not by the model.
- Weak spot (b), the `recent_ids` window, is documented and not fixed.
- Legacy objects written before the fix keep the old race, narrowed by a re-read, until they age out.

Previous: [post 5](05-geometric-compaction-in-the-log.md). Next: [post 7](07-chaos-testing-found-bugs.md), where randomized fault injection finds two bugs in the replica code instead of the collector.
