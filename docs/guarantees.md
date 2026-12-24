# Guarantees, failure handling and known limitations

This is the contract of the implementation as it exists in the repository, with the evidence for each claim. "Tested by" names automated tests; anything without one is called out as unverified.

## Guarantees

**G1. Durability before acknowledgement.** A push is acknowledged to the client only after its pack and WAL entry are persisted in the object store and the index CAS that references them succeeded (`internal/refs`, `internal/node.Push`). Tested by: `tests/fault-injection` scenarios 1, 2, 3, 11 (every acknowledged commit is present on a freshly materialized node).

**G2. Linearizable reference updates per repository.** All publications go through compare-and-swap on one object, the repository index. For two pushes that expect the same old value of a ref, at most one is published; the other receives a stale-info rejection. Because a ref can legitimately return to an earlier value (A to B to A), the precise property is "no lost update": a publication succeeds only if the ref still has the value the pusher expected at the instant of the CAS. Tested by: `internal/index` same-branch race (50 rounds), `internal/refs` group commit race, scenarios 4 and 12.

**G3. Idempotent publication.** An entry id is published at most once. A retry after a lost acknowledgement is recognised by id (index level) or by the requested ref values already holding (node level, because git clients cannot supply an id). Tested by: `TestDuplicateAfterLostAck`, scenario 3 (including libcurl's transparent POST retry).

**G4. Fresh reads.** A node serves a read only after a conditional GET of the index: 304 means its applied state is current, 200 triggers catch-up first. If the object store cannot be reached the read fails closed. Tested by: `TestReadsAreFreshEvenWithoutGossip`, scenario 11.

**G5. Gossip is only a hint.** Losing, duplicating or reordering datagrams changes latency, never state. Tested by: scenarios 5 and 6 and `internal/replication` tests.

**G6. Nodes are disposable.** A node with an empty disk rebuilds any repository from the object store alone, verifies refs and connectivity against the index, and serves. Tested by: materializer tests, `TestKillNodeContinueOnOtherAndRebuild`, scenarios 7 to 9, idle eviction test.

**G7. Compaction preserves state.** Geometric merging replaces adjacent pointers by one pointer whose pack and absolute ref state are equivalent to replaying the range; objects are deleted only after the index stopped referencing them and a retention window passed. Tested by: `internal/compaction` (race with pushes, crash before CAS, stale replica, ref create/delete), scenarios 8 and 10.

## Failure handling matrix

| Failure | Behaviour | Test |
|---|---|---|
| Node dies mid push | Client sees an error; the push is either unpublished or published exactly once; retry via another node succeeds; restarted node removes stale ref locks | S1 |
| Pack and entry uploaded, index CAS fails | Push fails cleanly, index unchanged, orphans collected after retention | S2 |
| Index published, response lost | Retry recognised as already applied, one WAL entry | S3 |
| Concurrent same-branch pushes (same or different node or gateway) | One winner, losers rejected and can rebase | S4, S12 |
| Gossip lost or reordered | Anti-entropy and read-time checks converge | S5, S6 |
| Replica offline or stale (even past compaction and GC) | Incremental catch-up, or rebuild when needed entries are gone | S7, S8 |
| Local repo corrupted | Scrub detects (refs and connectivity), rebuilds from the object store | S9 |
| Compaction crashes | Index untouched; retry completes | S10 |
| Object store outage | Writes fail cleanly with bounded retries; reads fail closed; full recovery after | S11 |

Recovery times from the latest run are in `tests/fault-injection/results/latest.json`.

## Known limitations

- **Authentication is static and coarse.** Static bearer tokens with read, write and admin roles and optional repository prefixes (`security.md`). No TLS (terminate it in front), no per-user identity, no audit log, no revocation without restart, no brute-force throttling, no ref-level permissions. With `DGIT_AUTH_TOKENS` unset, authentication is off and the admin and fault endpoints are disabled unless `DGIT_ADMIN_ENABLED=1`; the admin API can kill nodes by design and must never be reachable by untrusted clients. Gossip and object store credentials are outside this scheme.
- **Reads fail closed during an object store outage.** The opt-in stale read mode (design D8) is not implemented.
- **Compaction retention is not enforced.** `Collect(retention)` accepts any value. A retention shorter than the longest push can delete a staged but unpublished entry which would then be published pointing at a missing object. The default node retention is one hour; the formal model (`formal-verification.md`, if present) examines this weak spot.
- **Late retry window.** Idempotency by entry id covers the last 256 publications after pointers are merged away. A retry arriving later than that is only caught by the ref-value check.
- **Rebuilds are coordinated with requests, with one residual window.** A rebuild builds in a sibling directory and swaps it in by an atomic rename; it never waits for request leases, and the replaced directory stays in `.trash` until its leases end (and `Replica.Grace`, 3 s, passed; at most 10 minutes). Reads hold a lease for the whole request (a slow clone survives a scrub repair). A push holds a lease only while it prepares locally, checks the replacement generation, and retries the local preparation up to 4 times if the directory was replaced; after that it fails with a retryable 503 (nothing was published). Residual window: a push whose directory is replaced between prepare and local commit loses only its local ref application (the next catch-up repairs it from the log); a leased git process on a trashed directory older than 10 minutes can fail. Durability is not affected because publication happens before local apply.
- **Same-ref pushes are serialized per node only.** Pushes to one ref of one repository queue in process (bounded wait, 30 s, then a retryable 503); across nodes the index CAS decides and the loser gets a stale-info rejection.
- **Invalid names in an old log are skipped, not repaired.** Ref names and object ids from a push are validated (`wal.ValidRefName`, `wal.ValidSHA`; whole push rejected with report-status `ng`). A log written by an older version may contain an entry with a name no conforming node accepts (for example `HEAD`). Replicas skip such updates with an error log and never fail verification because of them, so the name stays in the index refs but is never served; it is not removed automatically. Unknown (never pushed) repositories are served as an empty repository from a shared read-only empty repo, without creating any local state; a clone gives git's empty repository warning, as with `git http-backend`.
- **A 304 proves currency, not full disk integrity.** The 304 path cross-checks the recorded ref count against the disk with stat calls only (intact directory, any ref, any object) and rebuilds before serving if refs or objects vanished. Subtler corruption (a damaged pack, a wrong ref value) is found by the periodic scrub (every 15 anti-entropy ticks by default) or on the next failed apply, not on every read.
- **Protocol coverage.** Git smart HTTP v0/v1; protocol v2 and partial clone support are being added (`git-compatibility.md`). `HEAD` is fixed to `refs/heads/main`.
- **Push size.** Pushes are buffered in memory on a node up to `MaxPushBytes` (1 GiB by default, enforced after decompression). The gateway caps bodies (256 MiB by default, 413) and spools large ones to disk so that failover can replay them; a push is therefore not forwarded until fully received (`security.md`).
- **Single index object per repository.** Push rate for one repository is bounded by the CAS round trip; group commit amortizes it, but a single repo cannot scale writes beyond what one object's conditional write rate allows.
- **Not a security or cost study.** S3 request costs and multi-region behaviour are out of scope.
