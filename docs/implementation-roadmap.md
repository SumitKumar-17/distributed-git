# Implementation roadmap

Status legend: [ ] not started, [~] partial, [x] done and tested.

- [x] M0 Research notes, design decisions, protocol draft
- [ ] M1 `storage`: Store interface, memory + filesystem backends with CAS, fault wrapper
- [ ] M2 `wal` + `index`: entry format, publish algorithm, idempotency
- [ ] M3 `git` + `refs`: git wrapper, CAS-validated ref transactions, concurrent push tests
- [ ] M4 `materializer`: rebuild a repo from snapshot + WAL, integrity check
- [ ] M5 Gateway: smart HTTP clone/fetch/push with a stock git client
- [ ] M6 `replication`: replica state, catch-up, UDP gossip, freshness
- [ ] M7 `compaction`: snapshots, GC, crash safety
- [ ] M8 `scheduler` + coordinator: rendezvous, health, failover, rebalance
- [ ] M9 Fault-injection suite (12 scenarios)
- [ ] M10 S3 backend + MinIO compose
- [ ] M11 Benchmarks: baseline, sync-replica, WAL architecture
- [ ] M12 Dashboard site
- [ ] M13 Blog-style write-ups in `docs/blog/`

## Known gaps

Updated as we go. Nothing is implemented yet beyond docs.
