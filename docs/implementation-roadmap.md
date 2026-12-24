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

## Status after the second session (2026-12-25)

Fixed and covered by tests: chaos findings 1 and 2 (repair on the 304 path, atomic rebuild swaps, leases, retryable prepare failures), the Collect race (write-once attempt keys, publish deadline, minimum retention, staged-object check before the CAS), compaction index growth (suffix ratio rule with a 1 byte floor so ref-only pushes merge), token authentication and gateway limits, hostile ref name and SHA validation, multi-ref ack and same-ref serialization, repo-name nesting rules.

Verified at the end of the session on a quiet machine: `go build ./...`, `go vet ./...`, `go test ./internal/... ./formal/... ./simulation/... ./tests/integration ./tests/security ./tests/fault-injection ./tests/concurrency` (smoke profile). `tests/compat` was not re-run on the final tree.

## Open items (see docs/HANDOFF.md)

1. **Long chaos profile is NOT clean.** Seed 1013 failed in an earlier run and seed 1009 failed in the last (interrupted) run on the final tree: `DGIT_CHAOS_SEED=1009 DGIT_CHAOS_LONG=1 go test -p 2 ./tests/concurrency -run TestChaosNemesis -count=1 -v`. Not triaged. Smoke profile is green.
2. **Clean benchmarks not run.** Existing results are contended and exploratory and predate the compaction rule, staged-object verification (1 to 2 extra LISTs per push) and leases. Use `make bench-clean` on an idle machine; paper results tables are TODO until then.
3. **Review findings not yet verified fixed:** reviewer items 4 (swap waits on leases, partly addressed in 0aefee2), 5 (reads should hold a lease: check internal/node/http.go uses Acquire), 8 (reads of unknown repos create local state), 9 (bad first push to an empty repo loops as retryable), 10 and 11 (lock handling). Re-check each against the code.
4. Clock skew can still defeat the staged-object check in a short window; a server-side time source in the storage layer would close it.
5. `tests/fault-injection/results/latest.json` predates the latest fixes; rerun with `DGIT_FAULT_REPORT=1`.
6. Simulator: a single sequential compactor falls behind at about 100 pushes per second in the model; unmeasured on the real compactor.
7. No TLS, no token revocation without restart, HEAD fixed to `refs/heads/main`, push memory proportional to size, stale-read mode (D8) not implemented, website `denied` screen and reduced motion not verified live.
