# Halyard (distributed-git)

**Halyard** is a research implementation of a distributed Git storage engine: repositories whose source of truth is a write-ahead log in S3-compatible object storage, served by disposable local replicas that speak the ordinary Git smart HTTP protocol. It is an independent study inspired by the public article ["Git at any scale"](https://cursor.com/blog/git-at-any-scale), not Cursor's code. What the article states and what we designed ourselves are kept apart in `docs/research-notes.md` and `docs/design-decisions.md`.

## How it works in one paragraph

A push is ingested into a local bare repo, its pack and a WAL entry are uploaded to object storage (invisible), then one compare-and-swap on a per-repository index object publishes it. The CAS is the linearization point: of two pushes expecting the same old ref value, one wins. Replicas learn of updates from UDP gossip hints, but every read is verified with a conditional GET on the index (304 means fresh), and periodic anti-entropy repairs lost hints. Compaction merges adjacent log pointers geometrically and is itself recorded in the log. Any node can be deleted and rebuilt from the object store alone.

## Quickstart

Needs Go, git and Docker.

```bash
go test ./internal/... ./tests/integration ./tests/fault-injection   # core suites
docker compose up -d --build                                          # MinIO, coordinator, 3 nodes, gateway on :8000
scripts/demo.sh                                                       # push, kill a node, keep pushing, wipe, rebuild from the store
git clone http://localhost:8000/org/repo.git                          # an ordinary git client
```

Without Docker, build `./cmd/...` and run a coordinator, nodes and gateway with `DGIT_STORE=fs:/some/dir` (flags in `docs/admin-api.md`).

The research site lives in `dashboard/` (`npm install && npm run dev`).

## Where things are

| Path | What |
|---|---|
| `internal/storage` | object store contract with CAS: memory, filesystem, S3 (SigV4), fault injection |
| `internal/wal`, `internal/index`, `internal/refs` | entry format, CAS publication with group commit, reference transactions |
| `internal/materializer`, `internal/replication`, `internal/compaction`, `internal/scheduler` | catch-up and rebuild, gossip, geometric compaction and GC, rendezvous hashing |
| `internal/node`, `internal/gateway`, `internal/coordinator`, `cmd/` | the services |
| `tests/` | integration, 12 fault-injection scenarios (`tests/fault-injection/results`), git compatibility matrix, chaos |
| `benchmarks/`, `simulation/`, `formal/` | measured benchmarks, scaling simulator, protocol model checking (see their docs for status) |
| `dashboard/` | Next.js research website with step-through diagrams and live views |
| `docs/` | research notes, design decisions, protocol, guarantees, paper draft, related work, blog posts |

## Honest status

- Built and tested: the engine, all 12 fault scenarios, S3 against real MinIO, git client compatibility (`docs/git-compatibility.md`).
- Benchmarks were run on a shared 4 core machine under heavy load; treat any committed numbers as exploratory, see `docs/benchmarks.md` if present.
- Chaos testing, formal verification and the simulator were wrapped up early; see their docs for what exists and what is unfinished.
- Known limitations: `docs/guarantees.md`. No authentication, fail-closed reads during store outages, push memory proportional to push size.
- `docs/paper/halyard.md` has TODO placeholders for measured results.

See `AGENTS.md` for contribution rules and `docs/implementation-roadmap.md` for milestones.
