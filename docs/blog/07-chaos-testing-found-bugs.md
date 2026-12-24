# What a Jepsen-style harness found in the replica code

*Halyard research notes, part 7 of 7*

**Abstract.** The twelve fault-injection scenarios of post 4 all passed, and the formal model of post 6 found a garbage collection race. Neither found the bugs this post is about. A randomized harness with a linearizability checker, `internal/chaos`, did: after local disk faults a node could answer a read with every ref absent although pushes had been acknowledged, and under the full fault mix pushes were rejected as conflicts while the index held the pusher's exact old value. Both were in the local replica handling (rebuild, eviction, wipe, and the 304 fast path), not in the CAS protocol. We describe the harness and its checkers, the planted-bug tests that show the checker can see failures, the two findings with their root causes and fixes, a bug in the checker itself, and what is still unproven or pending at the time of writing.

**Thesis.** The durable protocol (stage, CAS, replay) held up under randomized faults. The failures were in the cache that the design calls disposable: a node that is deleted and rebuilt is correct only if no reader or writer can observe the rebuild in progress.

## 1. The harness

Code: `internal/chaos`; suite: `tests/concurrency`; full description: `docs/chaos-testing.md`. The design is our own and borrows the shape of Jepsen-style testing: concurrent clients, a nemesis that injects faults, a recorded history and a checker.

- **Cluster.** A multi-node in-process cluster over one memory store behind `storage.Faulty` (post 4), with real UDP gossip, anti-entropy and scrub loops. A node can be killed (its context is cancelled and in-flight calls die), restarted (a new process over the same disk, optionally wiped), wiped atomically, and its gossip can be lost or delayed. Packs are built by a deterministic in-process commit, tree and blob builder, but nodes still run real `git index-pack`, connectivity checks and ref transactions on them.
- **Workload.** Seeded pushes to random branches through random nodes, including deliberately stale pushes and client retries of pushes whose outcome is unknown, plus reads through `Fresh` and a ref listing.
- **Nemesis.** Seeded: store faults before and after a write, delays, an outage, compaction, `Collect`, idle eviction, scrub, kill, restart, wipe and gossip faults.
- **History.** Every operation is recorded with logical invoke and complete ticks, node, arguments and a result: `ok`, `rejected`, `unpack_error`, or `error`, which means unknown outcome.
- **Checkers.** A Wing and Gong style linearizability search per ref, treated as a compare-and-swap register, with memoization on (linearized set, state). Unknown-outcome pushes are optional and never complete; an acknowledged retry of an earlier attempt may also linearize where the value already equals its `new`; a rejected push needs a value different from its `old` unless another push to that ref overlaps. Then read-your-writes and monotonic reads derived from the acknowledged CAS chain, index invariants (tiling, duplicate ids, entry and pack presence, a valid CAS chain, refs equal replay of the log), durability (every acknowledged commit is reachable in a repository materialized by a brand new node, plus `fsck`), and convergence of every node after healing.
- **Failure output.** The seed, the reproduce command and a minimized trace (the shortest failing prefix, with unneeded reads and rejections removed and writes kept; not a proof of minimality) plus the overlapping nemesis steps.

**Determinism.** The operation plan is a pure function of the seed. Interleavings are real concurrency and are not reproducible, so a seed usually, not always, reproduces a failure. `DGIT_CHAOS_DUMP=<dir>` writes the full history as JSON.

## 2. Can the checker see anything?

A checker that never complains is worthless until it has caught something. `tests/concurrency/mutation_test.go` plants three bugs and requires the checker to flag each: `DropCAS` (the index `PutIf` ignores its precondition), `StaleReplica` (one node's freshness probe is frozen) and `LostWALWrites` (acknowledged WAL puts are dropped). All three are flagged. The checker also has unit tests on hand-written valid and invalid histories (`internal/chaos/checker_test.go`). The converse test matters as much: `TestSequentialPusherIsNeverRejected` runs one client pushing strictly in sequence with correct old values while only the system's own background loops (gossip hints, anti-entropy, scrub) run, and requires zero rejections. It passed throughout, which localized the next finding to the disk and process faults and not to the background loops.

## 3. Finding 1: empty reads after local disk faults

**Symptom.** With wipe, evict or scrub in the fault mix, a read sometimes returned an empty ref list after pushes had been acknowledged. The checker reported read-your-writes and monotonic-reads violations on several seeds (the first was seed 11 of `TestChaosNemesis`). The first write-up could not isolate a cause and suspected either a documented trade-off (a 304 proves currency, not disk integrity) or a missing re-verification between `Fresh` and the listing.

**Root causes** (two, both real).

1. `materializer.rebuild` deleted the live repository directory, re-initialized it and replayed entries in place. A reader that held the handle from `Fresh` and listed refs on the emptied or half-replayed directory got an empty or old ref set **with no error**. Eviction did the same with a non-atomic `RemoveAll` after `Fresh` had returned, and `node.Wipe` removed directories one by one.
2. The 304 path trusted the recorded state, so a repository that kept `HEAD` and `objects/` but lost its refs or packs was served as it was. `Repo.Refs` returns no error for such a repository, which is why nothing looked wrong locally.

**Fix** (commit c0f690a).

- Rebuild builds in a sibling directory and swaps it in with a rename (`materializer.swapIn`). Eviction and wipe rename into `Root/.trash`, deleted after `Replica.Grace` (3 seconds), so a git process that already started finishes on an intact copy.
- The replica state records the ref count. On a 304, `sync` checks `Repo.Intact`, `HasAnyRef` and `HasAnyObjects` (stat calls and one directory listing, no git process) and rebuilds before serving when the state claims refs but the disk has none.
- `Node.Acquire` is `Fresh` plus a shared lease: while held, the directory is not swapped, evicted or wiped (`Evict` returns `ErrBusy` and is skipped; `Wipe` and rebuild swaps wait). The harness reads through `Acquire`.
- Wipe is serialized with catch-up, scrub, evict and rebuild of every repository the node has touched, atomic per repository, with in-flight leased requests finishing first. A push loses only its local ref application if wiped between prepare and commit, because the log is the truth.

**Cost.** Measured on a busy 4 core machine (load about 20), the added check on the 304 path is about 45 microseconds per read, against about 2.2 ms for one `git for-each-ref` (`TestFastPathCheckCost`). No connectivity scan was added, so this is not a full integrity check.

**Tests.** Deterministic: `TestFreshRebuildsWhenRefsVanish`, `...ObjectsVanish`, `...HeadVanishes`, `TestReaderNeverSeesRebuildInProgress` (using `Replica.Hook` to stop a rebuild mid-way), `TestFastPathNoticesVanishedRefs` and `TestEvictIsRefusedWhileLeased`, plus stress tests `TestLeasedReadersSurviveEvictAndWipe` and `TestUnleasedReadersNeverSeeAPartialAnswer`. The documentation records that all failed before the fix.

## 4. Finding 2: rejections with a matching old value

**Symptom.** Under the full mix, pushes were rejected with "stale info: ref changed or is locked" while the index held exactly the pusher's old value and no push to that ref overlapped. A sequential pusher with concurrent readers and gossip was never rejected, and fault-only and compaction-only mixes were clean, so the trigger involved the disk or process faults. The first write-up guessed it was the same local divergence as finding 1.

**Root cause.** A push ingests its pack into the local repository and prepares the ref transaction in later steps, with nothing pinning the directory. A rebuild (scrub repair, the hint-driven catch-up fallback), an eviction or a wipe between those steps replaced the repository by one without the pushed objects or with other ref state, so `update-ref` prepare failed and `Push` reported a conflict that did not exist. A transient ref lock held by a concurrent catch-up could do the same.

**Fix.** The local steps of `node.Push` run under a lease with a generation check. On a prepare failure the index is re-read. If it disagrees with the client's old value the push is a genuine conflict. If it agrees, stale lock files are cleared (only when this is the sole push in flight, under the replica lock) and the whole local preparation is retried up to 4 times with backoff. After that the push fails with `node.ErrRetryable`: nothing was published and the client may re-send. A damaged or vanished repository during `index-pack` or the connectivity check is retried instead of being reported as an unpack error.

The semantic point is that a rejection must mean the index disagrees with the client, and never that a local cache was in a bad state. Tests: `TestPushSurvivesRebuildBetweenFreshAndPrepare` (with `Node.TestHook` to place a rebuild exactly between `Fresh` and prepare) and `TestPrepareFailureWithMatchingIndexIsRetryable`; both failed before the fix. The smoke chaos profile with all faults is the randomized guard.

Scenario 12 of post 4 had pointed the same way earlier: it exposed a rebuild-under-concurrent-push bug that was fixed in 05d6212 by retrying a sync against a fresh index before declaring a replica damaged. The chaos findings are the same family of bug found by a more systematic route.

## 5. Finding 3: a bug in the checker

While triaging, the checker itself produced false "spurious rejection" reports. It pruned unknown-outcome writes too eagerly: a push whose outcome was unknown might have been published, and later operations are explained by it. Pruning it made a correct execution look impossible. Fixed in `linearizable.go`. This is worth stating because a harness that finds bugs also contains bugs, and a long triage of a false positive is a real cost.

## 6. What ran, and what is pending

What the documentation records at the time of writing:

- The three planted bugs are still flagged.
- The smoke profile (full mix: store, gossip, compaction, `Collect`, wipe, evict, scrub, kill, restart; 4 workers, 25 operations) ran one seed at a time over 14 seeds (11, 12 and 100 to 111) and all were green. This sentence is in the working-tree version of `docs/chaos-testing.md`, which had uncommitted edits when this post was written.
- **Pending:** the results of the long profile (`DGIT_CHAOS_LONG=1`, 6 workers, 200 operations, 4 nodes, up to 40 seeds). The "What ran" section of `docs/chaos-testing.md` held a placeholder for these results at the time of writing, so we quote none. Until it records them, the claim is only that smoke runs are green.
- **Pending in code:** the HTTP fetch handlers in `internal/node/http.go` still call `Fresh` instead of `Acquire`, so a fetch through the real server has the atomic swap but not the lease.
- Both bug fixes (c0f690a) and the harness changes (1827235) are committed. The fault-injection report of post 4 has not been regenerated since.

## 7. Related work

*General background, not a claim about the article.* Jepsen popularized recording a concurrent history against a real cluster under injected faults and checking it against a model; linearizability checking of such histories is the problem of Wing and Gong, with the memoization improvement from Lowe that we use. Our harness differs from Jepsen in being in-process (a kill is a cancelled context, not a `SIGKILL`) and in having a seeded operation plan, and from deterministic simulation in that interleavings are real and not reproducible.

## 8. Limitations

- In-process kills, not process kills; the generator calls `node.Push` directly with in-process packs, not a real Git client over HTTP; ref deletion is not generated.
- `Collect` with retention 0 is unsafe by design (it bypasses `MinRetention`), so the harness uses 300 ms with `Compactor.Unsafe`.
- An external non-atomic deletion of a repository concurrent with a read is not generated. In production an external `rm -rf` racing a read can still be listed as ref-less by git for that one read; the next request detects it.
- Runs are smoke-sized and seeded plans do not reproduce interleavings. Absence of failures in 14 seeds is not a guarantee.
- The checker checks per-ref CAS registers and the listed invariants. It does not check Git object integrity beyond reachability and `fsck`.

Previous: [post 6](06-garbage-collection-races-and-the-model-checker.md). This is the end of the series.
