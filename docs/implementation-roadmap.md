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

## Known gaps

- Group commit (D6) is not implemented: one index CAS per push.
- Opt-in stale reads (D8) are not implemented: an unreachable object store fails reads closed.
- Local reference transaction around the index CAS (D14) is planned. Validation uses `index.refs` today.
- Replicas verify local state only when they do work; a repository corrupted at the current index version is served until the next publication or an explicit rebuild.
- A git client retry after a lost acknowledgement is recognized by ref value (`node.Push`), not by entry id, and that path has no dedicated test.
- The compaction tests run at a single size tier (test packs are below the default tier base), so multi-tier cascading is untested.
- `Collect` needs a retention window longer than stage-to-publish latency; no floor is enforced.
- The dedicated fault-injection suite (M9) is not written: `tests/fault-injection` and `tests/concurrency` hold no tests.
