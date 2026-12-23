# AGENTS.md

Guidance for AI agents and humans working in this repository. This is a research project: a from-scratch study and implementation of a WAL-on-object-storage distributed Git architecture, inspired by the public article "Git at any scale" (https://cursor.com/blog/git-at-any-scale).

## Ground rules

1. Research first, then build. Every component gets a design note in `docs/` before or with its code.
2. Never attribute an undocumented detail to the article. Article facts live in `docs/research-notes.md`. Our own choices live in `docs/design-decisions.md` and are labelled as independent designs.
3. Correctness before performance. Durability before convenience. No silent data loss.
4. No fabricated numbers. Benchmark output in `benchmarks/results/` must come from a real run and carry hardware, config and git commit metadata.
5. No fake implementations. If something is partial, say so in `docs/implementation-roadmap.md` under "Known gaps".
6. Style: no em dashes or en dashes anywhere (code, docs, commits). Small modular Go packages, minimal dependencies, context-aware cancellation, bounded retries with backoff, structured logging via `log/slog`.

## Workflow

- Commit small and often, one logical change per commit, imperative subject line under 72 chars.
- Run `make test` before every commit. Run `make race` before touching concurrency code.
- Update the relevant doc in the same commit as the behavior change.
- Each milestone ends with: tests green, docs updated, limitations recorded, push to origin.

## Layout

| Path | Purpose |
|---|---|
| `cmd/gateway` | Git smart HTTP gateway |
| `cmd/storage-node` | Repository node (local bare repos, replication, materialization) |
| `cmd/coordinator` | Placement, node registry, health |
| `internal/storage` | Object store abstraction: memory, filesystem, S3, fault injection wrapper |
| `internal/wal` | WAL entry format, writer, reader |
| `internal/index` | Durable WAL index with CAS publication |
| `internal/refs` | Reference transaction manager |
| `internal/git` | Wrapper over the upstream `git` binary |
| `internal/materializer` | Rebuild local repos from snapshot plus WAL |
| `internal/replication` | UDP gossip and catch-up loop |
| `internal/compaction` | Snapshot generation and WAL GC |
| `internal/scheduler` | Rendezvous hashing and placement |
| `tests/` | Integration, concurrency and fault-injection suites |
| `benchmarks/` | Reproducible benchmark harness and results |
| `dashboard/` | Next.js research site |
| `docs/` | Research notes, design, protocol, blog posts |

## Local test environment

- Unit and most integration tests use the in-memory or filesystem object store and need only `git`.
- S3 tests use MinIO via `docker compose up -d minio` and are gated by `DGIT_S3_ENDPOINT`.
- Never point tests at real cloud credentials.
