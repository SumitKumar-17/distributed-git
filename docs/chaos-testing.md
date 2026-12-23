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

The smoke nemesis uses only store faults, gossip faults, compaction and Collect (see findings). The long profile uses every fault.

## What ran (honest numbers)

The long profile was NOT run to completion. Totals while developing: about 5 smoke-sized runs of the final smoke profile (green), plus roughly 60 exploratory nemesis runs of 4 to 6 workers and 25 to 200 ops each (several thousand pushes and reads in total) with the full or partial fault mix. Mutation tests: each mutant flagged in the first seed tried (DropCAS 2 of 3 seeds in an earlier run).

## Findings (not fixed, outside owned paths)

1. Empty or stale reads after local disk faults. With wipe, evict or scrub in the mix, a node sometimes answers a read with an empty ref list (all refs absent) after pushes were acknowledged (read-your-writes and monotonic-reads violations, seen in several seeds, e.g. seed 11 of TestChaosNemesis). `node.Fresh` returns success on a 304 (`internal/node/node.go` Fresh, `internal/materializer/materializer.go` sync) and the listing (`git for-each-ref` via `Repo.Refs`, `internal/git/git.go:90`) runs afterwards on a repository that may have been wiped or half removed, and returns no refs without error. Not isolated to a minimal root cause: it could be the design trade-off documented in `Scrub` (a 304 proves currency, not disk integrity) or a missing re-verification between `Fresh` and listing. A minimal failing test is: `EXP_MIX` style run of seeds 100..107 with Mix {wipe} or {evict, scrub}.
2. Rejections with a matching old value. Under the full mix, pushes were rejected ("ref changed or is locked", `internal/node/node.go` push step 3a) while the index held exactly their old value and no push to that ref overlapped. A sequential pusher with concurrent readers, gossip and anti-entropy is never rejected (`TestSequentialPusherIsNeverRejected`), and fault-only and compaction-only mixes are clean, so the trigger involves the disk or process faults. Likely the same local-replica divergence as finding 1; unconfirmed.
3. Checker bug found and fixed along the way: pruning unknown-outcome writes too eagerly gave false "spurious rejection" reports. Fixed in `linearizable.go`.

## Unfinished

- Full long profile run and triage of findings 1 and 2 (smoke excludes wipe, evict, scrub, kill and restart for that reason).
- Real git client over HTTP is not used by the generator (direct `node.Push` with in-process packs); ref deletion is not generated.
- Collect with retention 0 is unsafe by design (it can delete staged, unpublished entries); the harness uses 300 ms.
