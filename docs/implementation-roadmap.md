# Implementation roadmap

Status legend: [ ] not started, [~] partial, [x] done and tested.

- [x] M0 Research notes, design decisions, protocol draft
- [x] M1 `storage`: Store interface, memory + filesystem backends with CAS, fault wrapper
- [x] M2 `wal` + `index`: entry format, publish algorithm, idempotency
- [x] M3 `git` + `refs`: git wrapper, CAS-validated ref transactions, concurrent push tests
- [x] M4 `materializer`: rebuild a repo by replaying index pointers, integrity check
- [x] M5 Smart HTTP on storage node and gateway work with stock git (compat matrix in docs/git-compatibility.md)
- [x] M6 `replication`: replica state, catch-up, UDP gossip, freshness
- [x] M7 `compaction`: geometric range merging recorded in the log, frontier, GC, crash safety
- [x] M8 `scheduler` + coordinator: rendezvous, health, failover, rebalance
- [x] M9 Fault-injection suite (12 scenarios)
- [x] M10 S3 backend (SigV4, conditional writes) verified against real MinIO; Docker Compose stack and demo script
- [~] M11 Benchmarks: harness and contended quick runs exist; clean headline runs pending
- [x] M12 Research website (dashboard/)
- [x] M13 Blog posts in docs/blog/

## Known gaps and open findings (from the final agent reports)

Unresolved, to be triaged next:

1. **Empty reads after local disk faults (chaos finding 1).** With wipe, evict or scrub in the fault mix, a node can answer a read with all refs absent after acknowledged pushes. `node.Fresh` trusts the index 304 and `Repo.Refs` returns no refs without an error when the local repo is half removed. Fix direction: treat a missing or empty repo whose applied state claims a nonzero sequence as damaged and rebuild before serving. See `docs/chaos-testing.md`.
2. **Pushes rejected with the correct old value under the full fault mix (chaos finding 2).** "ref changed or is locked" at ref-transaction prepare while the index held the pusher's old value. Cause not pinned; probably related to 1 (local repo state under concurrent wipe or rebuild).
3. **Compaction tier rule growth (simulator observation).** The simulator's re-implementation of the tier rule left the index growing about linearly when pack sizes vary; the D15 `size(prev) < 2 * size(next)` rule stayed under 10 pointers. Not yet confirmed against `internal/compaction`.
4. **Benchmarks are contended exploratory runs** (load 10 to 14 on 4 cores). The group commit ablation and a meaningful replica scaling run did not complete. Group commit evidence so far is the unit test in `internal/refs`.
5. **Not verified against live nodes:** the website's kill, wipe and rebuild actions.
6. **Paper:** evaluation tables are TODO; link formal and chaos docs.
7. **Probable `Collect` race (formal model, unconfirmed).** `Collect` deletes an entry it judged expired by key with no condition; if a client re-uploads the same deterministic entry id and pack after the scan listed it, the delete can remove the fresh objects and the client's CAS then publishes a pointer to a missing entry. The model trace is described in `docs/formal-verification.md`; the weak-spot configurations were never run. Mitigation direction: enforce a minimum retention, and re-check the index and entry age immediately before delete.
8. Pushes buffer in memory; gateway has no push limit; HEAD fixed to `refs/heads/main`; no authentication; reads fail closed during a store outage; retention of `Collect` not enforced.
