# Chaos and linearizability testing

Our own test design (not from the article). Code: `internal/chaos`, suite: `tests/concurrency`.

## What exists

- `internal/chaos/gitobj.go`: deterministic in-process commit, tree, blob and pack builder. Nodes still run real `git index-pack`, connectivity checks and ref transactions on these packs.
- `internal/chaos/cluster.go`: multi-node in-process cluster over one memory store behind `storage.Faulty`, with real UDP gossip, anti-entropy and scrub loops. Kill (cancels the node context, in-flight calls die), restart (new process over the same disk, optionally wiped), atomic disk wipe, gossip loss and delay.
- `internal/chaos/workload.go`: seeded workload (pushes to random branches through random nodes, including deliberately stale pushes and client retries of unknown-outcome pushes; reads via `Fresh` plus ref listing) and a seeded nemesis (store faults before and after write, delays, outage, compaction, Collect, idle eviction, scrub, kill, restart, wipe, gossip faults). Every op is recorded with logical invoke and complete ticks, node, args and result (`ok`, `rejected`, `unpack_error`, `error` = unknown outcome).
- Checkers: `linearizable.go` (per-ref CAS register, Wing and Gong search with Lowe style memoization of (linearized set, state); unknown-outcome pushes are optional and never complete; an acknowledged retry of an earlier attempt may also linearize where the value already equals `new`; rejected pushes need value != old unless another push to the ref overlaps), `checks.go` (read-your-writes and monotonic reads from the acknowledged CAS chain; index invariants: tiling, duplicate ids, entry and pack presence, log is a valid CAS chain, refs map equals replay of the log; durability: every acknowledged commit is reachable in a repository materialized by a brand new node, plus fsck), convergence of every node after healing, and a final synthetic read of the durable index.
- Failure output: seed, reproduce command, and a minimized trace (shortest failing prefix, unneeded reads and rejections removed, writes kept; not a proof of minimality) plus overlapping nemesis steps.
- Mutation tests (`tests/concurrency/mutation_test.go`): `DropCAS` (index PutIf ignores its precondition), `StaleReplica` (one node's freshness probe is frozen), `LostWALWrites` (acknowledged WAL puts dropped). All three are flagged by the checker. Checker unit tests with hand written valid and invalid histories are in `internal/chaos/checker_test.go`.

Determinism: the operation plan is a pure function of the seed. Interleavings are real concurrency and are not reproducible; a seed usually, not always, reproduces a failure. Set `DGIT_CHAOS_DUMP=<dir>` to write the full history as JSON.

## How to run

    go test -p 2 ./tests/concurrency ./internal/chaos                 # smoke, about 20 s
    DGIT_CHAOS_SEED=11 go test -p 2 ./tests/concurrency -run TestChaosNemesis -count=1 -v
    DGIT_CHAOS_LONG=1 DGIT_CHAOS_SEEDS=40 go test -p 2 ./tests/concurrency -timeout 60m -v

The smoke nemesis uses the full fault mix (store, gossip, compaction, Collect, wipe, evict, scrub, kill, restart) at 4 workers and 25 ops. The long profile uses the same mix with 6 workers, 200 ops and 4 nodes.

## What ran (honest numbers)

Long profile (DGIT_CHAOS_LONG=1, 6 workers, 200 ops, 4 nodes, seeds 1000 to 1024, `-p 2`, machine load average 20 to 50 from other agents, 1 to 5 minutes per seed): seeds 1000 to 1012 passed (13 seeds), seed 1013 FAILED and the run stopped there (the test aborts at the first failing seed), so 14 of the requested 25 seeds ran. An earlier interrupted run passed seeds 1000 to 1005. Totals for the 14 runs: 10176 pushes (2670 acknowledged, 3497 rejected, 3807 unknown-outcome errors, 202 unpack errors), 6712 reads (4501 ok), 11133 nemesis steps. Seeds 1014 to 1024 were not run.

Open failure, seed 1013 (`DGIT_CHAOS_SEED=1013 DGIT_CHAOS_LONG=1 go test -p 2 ./tests/concurrency -run TestChaosNemesis -count=1 -v`): read #336 on n2 (late in the run, after the nemesis had wiped n1 with `node.Wipe`, killed and restarted several nodes, and run Collect with deleted entries) returned all three refs absent (read-your-writes and monotonic-reads violations against pushes #4, #22 and earlier reads on n1 and n3). Not triaged: the read went through `Acquire`, so the node believed its replica matched the index; candidate causes are a replica state recorded as current for an empty index read after a restart, or Collect deleting entries a rebuild needed (the Collect race is tracked separately, `internal/compaction`). Needs its own investigation.

Mutation tests still flag all three planted bugs. Smoke profile with the full mix: 14 seeds (11, 12, 100 to 111) run one by one, all green.

## Findings and fixes

1. Empty reads after local disk faults (fixed). Root causes:
   - `materializer.rebuild` deleted the live repository directory, re-initialised it and replayed entries in place. A reader that held the handle from `Fresh` listed refs on the emptied or half replayed directory and got an empty (or old) ref set with no error. Eviction did the same with a non-atomic `RemoveAll` after `Fresh` had returned. `node.Wipe` removed directories one by one.
   - The 304 path trusted the recorded state, so a repository that kept HEAD and `objects/` but lost its refs or packs was served as is (`Repo.Refs` returns no error for it).
   Fixes: rebuild builds in a sibling directory and swaps it in with a rename (`materializer.swapIn`); eviction and wipe rename into `Root/.trash`, deleted after `Replica.Grace` (3 s) so a git process that already started finishes on an intact copy. The replica state records the ref count; on a 304 `sync` checks `Repo.Intact`, `HasAnyRef` and `HasAnyObjects` (stat and one directory listing, no git process) and rebuilds before serving when the state claims refs but the disk has none. `Node.Acquire` is `Fresh` plus a shared lease: while held the directory is not swapped, evicted or wiped (`Evict` returns `ErrBusy` and is skipped; `Wipe` and rebuild swaps wait). Reads in the chaos harness use `Acquire`. Cost of the added check on the 304 path, measured on a busy 4 core machine (load about 20): about 45 microseconds per read, against about 2.2 ms for one `git for-each-ref` (`TestFastPathCheckCost`); no connectivity scan is added.
   Wipe semantics: serialized with catch-up, scrub, evict and rebuild of every repository the node has touched; atomic per repository; in-flight leased requests finish first; unleased readers with an old handle get an error, never an empty answer; a push loses only its local ref application if wiped between prepare and commit (the log is the truth). Limit: an external non-atomic `rm -rf` racing a read of a repository can still be listed as ref-less by git for that one read; the next request detects it. `http.go` still calls `Fresh` and should move to `Acquire` to get lease protection.
   Deterministic tests (`internal/node/damage_test.go`, `internal/materializer/damage_test.go`): `TestFreshRebuildsWhenRefsVanish`, `...ObjectsVanish`, `...HeadVanishes`, `TestReaderNeverSeesRebuildInProgress` (uses `Replica.Hook`), `TestFastPathNoticesVanishedRefs`, `TestEvictIsRefusedWhileLeased`, plus stress tests `TestLeasedReadersSurviveEvictAndWipe` and `TestUnleasedReadersNeverSeeAPartialAnswer`. All failed before the fix.
2. Rejections with a matching old value (fixed). Root cause: a push ingests its pack into the local repository and prepares the ref transaction in later steps without anything pinning the directory. A rebuild (scrub repair, hint driven catch-up fallback), eviction or wipe between those steps replaced the repository by one without the pushed objects or with other ref state, so `update-ref` prepare failed and `Push` reported "stale info: ref changed or is locked" although the index held the pusher's old value. A transient ref lock held by a concurrent catch-up could do the same.
   Fix (`node.Push`, `node.prepare`): the local steps run under a lease with a generation check; on a prepare failure the index is re-read. If it disagrees with the client's old value the push is a genuine conflict. If it agrees, stale lock files are cleared (only when this is the sole push in flight, under the replica lock) and the whole local preparation is retried up to 4 times with backoff; after that the push fails with `node.ErrRetryable` (nothing was published, the client may re-send). A damaged or vanished repository during index-pack or the connectivity check is retried instead of being reported as an unpack error.
   Deterministic tests: `TestPushSurvivesRebuildBetweenFreshAndPrepare` (uses `Node.TestHook`) and `TestPrepareFailureWithMatchingIndexIsRetryable`; both failed before the fix. The smoke chaos profile with all faults is the randomized guard.
3. Checker bug found and fixed earlier: pruning unknown-outcome writes too eagerly gave false "spurious rejection" reports (`linearizable.go`).

## Unfinished

- Real git client over HTTP is not used by the generator (direct `node.Push` with in-process packs); ref deletion is not generated.
- Collect with retention 0 is unsafe by design; the harness uses 300 ms.
- External non-atomic deletion of a repository concurrent with a read is not generated (see the limit above).
