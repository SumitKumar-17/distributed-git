# Halyard: A Write-Ahead Log on Object Storage for Distributed Git Hosting

An independent research implementation and study. Not affiliated with, endorsed by, or derived from the source code of any company named in this document.

Status: working draft, December 2026. Everything in this paper is traceable to files in this repository. `docs/paper/references.md` lists sources; `docs/related-work.md` is the long form of Section 8.

## Abstract

Hosting Git repositories at scale has historically meant replicating repositories across servers and coordinating the replicas with a commit protocol. In August 2026 Cursor published "Git at any scale", which describes a different design: record each push as an entry in a write-ahead log (WAL) stored in S3-compatible object storage, publish it by a compare-and-swap (CAS) on a small index object, keep ordinary Git repositories as disposable caches on node-local disks, and use gossip only as a hint. The article gives the shape of this design but leaves most mechanism unspecified. We built Halyard, a from-scratch study implementation in Go that reproduces the architecture, and we state, for every mechanism, whether it comes from the article or is our independent design. Halyard linearizes pushes with one conditional write per repository index, makes freshness checks with HTTP conditional GET, replicates by catch-up from the log, places repositories by rendezvous hashing, and keeps the log short with geometric compaction that is itself recorded in the log. We describe the protocol and its invariants, give correctness arguments, and report what is tested: 12 automated fault-injection scenarios all pass with zero acknowledged commits lost and zero duplicated operations in the most recent recorded run, and unit, integration, compatibility and S3 conformance suites cover the components. Performance evaluation is described by a reproducible harness; numeric results are explicitly marked as pending in this draft where the result files have not been quoted. The study is limited to a single host and a MinIO object store, one index object per repository, no authentication, and no comparison against production systems.

## 1. Introduction and problem

A Git repository is a content-addressed directed acyclic graph of immutable objects plus a small set of mutable references (refs). Serving it well has two difficulties.

First, object-level distribution is hard. Walking the graph requires one lookup per hop, because the identity of the next object is unknown until the previous one is read, so a key-value store holding one Git object per key costs one round trip per hop. The Cursor article reports that an earlier DHT-backed approach built on JGit handled ordinary operations but was too slow for `git clone`, because the wire protocol wants packfiles. [Cursor] A 2012 JGit developer-list thread independently records the same project's DHT storage package being dropped for performance and complexity. [jgit-dev 2012; see `docs/related-work.md` A.4] Packfiles are the unit Git itself serves, but their layout bears no relation to the graph layout, so distributing them through a filesystem turns operations into random reads.

Second, replication needs agreement on the refs. GitHub's DGit and Spokes keep at least three copies of every repository on file servers and require a majority of replicas to apply each update. [GitHub 2016a, 2016b] The Cursor article describes Spokes as three-phase commit over Git reference transactions with packfiles fanned out uncoordinated, and lists its costs: push latency bounded by the slowest replica, a replica floor of three even for tiny or idle repositories, and repositories as "pets" that need a routing database, checksums and repair jobs. [Cursor]

The design question Halyard studies is whether the agreement problem can be handed to the object store: if a store offers strongly consistent reads and a conditional write on a single key, then one small object per repository can serialize all pushes, durable data lives in immutable objects, and every Git node becomes a cache that can be deleted and rebuilt. This became practical for general S3 users only recently: S3 provides strong read-after-write consistency [AWS S3 guide] and added `If-None-Match` conditional writes on 2024-08-20 and `If-Match` on 2024-11-25. [AWS 2024a, 2024b]

Contributions and non-contributions. We contribute (i) an independent, complete specification of the protocol parts the article leaves open (publication order, index format, replica apply, compaction policy, idempotency, garbage collection), (ii) a working implementation, (iii) a fault-injection and conformance test suite, and (iv) an evaluation harness. We do not claim to reproduce the article's measurements, to match Cursor's implementation, or to beat any production system.

### 1.1 Provenance conventions

`docs/research-notes.md` tags each statement about the article: **[E]** explicitly stated, **[V]** vague, implied or shown only in a diagram, **[N]** not specified. This paper keeps those tags where it matters. Every design choice labelled **ours** is documented in `docs/design-decisions.md` as an independent design. Statements about other systems carry an evidence label in `docs/related-work.md` (read, digest, snippet, memory, secondhand).

## 2. Background

**Git.** Objects (blobs, trees, commits, tags) are immutable and addressed by hash. Refs map names to object ids and are the only mutable state. A push sends a packfile of new objects and a set of ref updates `(ref, old, new)`; the server accepts a ref update only if the ref still equals `old`. Git supports prepared reference transactions (`git update-ref --stdin` with `start`, `prepare`, `commit`, `abort`) that lock refs and verify old values before committing.

**Object stores.** Amazon S3 provides strong read-after-write consistency for single keys, atomic single-key updates, no atomic multi-key update, and (since 2024) conditional writes whose failure is reported as 412 Precondition Failed; `If-Match` on a missing key returns 404. [AWS S3 guide, AWS conditional writes guide] We assume exactly these semantics and nothing stronger.

**HTTP validators.** An entity tag is an opaque validator; `If-Match` uses strong comparison, `If-None-Match` weak comparison; a conditional GET whose `If-None-Match` matches returns 304 Not Modified. [RFC 9110] Halyard uses these headers both to check freshness (GET) and as the CAS primitive (PUT).

**Table formats on object stores.** Delta Lake commits by creating the next numbered log record with an atomic put-if-absent, which on S3 in 2020 required a separate coordination service; Iceberg atomically swaps a metadata pointer; Hudi uses optimistic concurrency with a lock provider. [Armbrust 2020, Iceberg, Hudi] These are the nearest prior art for "CAS commit on an object store" (see Section 8).

**Log-structured storage.** The log-structured merge tree and tiered merge policies bound the number of immutable runs by merging them geometrically. [O'Neil 1996, Lucene, Git repack] Halyard applies the idea to packs and log entries.

## 3. Design

### 3.1 What the article documents and what is ours

| Mechanism | Source | Notes |
|---|---|---|
| WAL entry per push in S3, separate index object | article [E] | entry encoding and index internals [V] or [N] |
| Upload does not publish; publish is a pointer in the index | article [E] | |
| Index update by atomic CAS on S3, retry on conflict | article [E], figure | conflict policy [V] |
| Local bare repo on NVMe for all Git operations | article [E] | |
| Rendezvous hashing, no routing database | article [E] | hash function and weights [N] |
| UDP gossip then pull from S3; replica stores ETag; conditional GET, 304 means fresh | article [E] | gossip format, membership, fanout, auth [N] |
| Primary-only compaction written into the WAL; replicas download packs | article [E] | triggers, geometric parameters, frontier format [N] |
| Idle repositories evicted and rematerialized | article [E] | |
| Index as JSON, entry format, `refs` stored in the index, `recent_ids` | ours | D3, D4 |
| Replica apply by `index-pack` plus `update-ref` with old-value check | ours | D5 |
| Group commit | ours | D6 |
| Fail-closed reads | ours | D8 |
| Tiering rule `tier = bitlen(size/base)/2`, `MinMerge` 4 | ours | D15 |
| Retention window and GC rules | ours | D9, D15 |

### 3.2 Architecture

Clients speak Git smart HTTP to a stateless gateway, which routes by rendezvous hashing to a storage node. A storage node owns disposable bare repositories on local disk and runs the upstream `git` binary (`receive-pack`, `upload-pack`, `index-pack`, `update-ref`, `repack`) (D11). The object store holds all durable state. A coordinator tracks node heartbeats and exposes the healthy set; placement is a pure function of the repository id and that set, so the coordinator is not on the correctness path (D10). See `docs/architecture.md` and `docs/diagrams/`.

### 3.3 Storage layout and formats

```
repos/<repo>/index.json          CAS-published index (the only mutable key)
repos/<repo>/wal/<id>.wal        immutable WAL entry (JSON header + pack reference)
repos/<repo>/packs/<sha256>.pack immutable pack data
```

Every key except `index.json` is write-once with a content-derived or idempotency-id-derived name. A WAL entry carries `id`, `kind` (`push` or `compaction`), the pack key and checksum, the ref updates `(ref, old, new)`, and for compaction entries the covered range and the absolute ref state after the range, plus a checksum of the canonical header. The index carries `last_seq`, the compaction `frontier`, an ordered list of pointers, the authoritative `refs` at `last_seq`, and `recent_ids`, the last 256 published entry ids for deduplication after pointers are merged away. Each pointer covers a range `[from, seq]` and records the pack size that drives compaction. The sequence number is assigned by the index at publication, so an entry can be staged before its position is known. Full formats: `docs/protocol.md`.

### 3.4 Push protocol

1. Receive the pack in a quarantine on the node. If the Git client cannot supply an idempotency id, the node generates one.
2. Stage: upload the pack and the WAL entry under idempotent keys. Nothing is visible yet (D2).
3. Prepare a local reference transaction on the node's bare repository: lock the refs and verify old values (D14).
4. Publish: read the index and its ETag; check each `old` against `index.refs`; on mismatch reject the push (stale info); otherwise construct the next index with `seq = last_seq + 1` and issue `PutIf(index.json, new, etag)`. On precondition failure, re-read and retry with bounded attempts and jittered backoff.
5. Commit the local transaction, acknowledge the client, then gossip a hint.
6. If publication fails, abort the local transaction and report failure.

A group-commit loop coalesces concurrent publications for one repository into one CAS when their ref updates do not conflict; conflicting updates in the batch fail individually (D6). Steps 1 and 2 correspond to the article's UPLOAD, 3 and 4 to LOCK and PUT, 5 to REF TXN (article figure 5, `docs/research-notes.md` 9.1), with the ordering of our own validation against `index.refs` being our design (D4) rather than a documented detail.

### 3.5 Read protocol and replication

A node serves a fetch only after a conditional GET of `index.json` with the ETag of the last index it applied. 304 means serve; 200 returns a new index and the node catches up first by applying every pointer with `seq > applied_seq` in order (download pack, `index-pack`, `update-ref` with old-value check), persisting `applied_seq` and the ETag; if a needed pointer begins beyond `applied_seq + 1` (a gap) the node rebuilds the repository from scratch. If the store is unreachable the read fails closed. After a publish the primary sends a UDP datagram `{repo, seq, etag, node}`; receivers dedupe by `(repo, seq)`, treat it as an untrusted hint, and catch up immediately. A periodic anti-entropy poll runs regardless, so lost gossip costs latency only (D5, D7, D8). Periodically, a node also scrubs a repository (verifies refs and connectivity against the index) and rebuilds on mismatch, because a 304 proves currency but not disk integrity.

### 3.6 Placement

Rendezvous (highest random weight) hashing of the repository id over healthy node ids yields a ranked list; rank 0 is the preferred primary. Placement is advisory: any node may act as primary because the index CAS arbitrates (D10).

### 3.7 Compaction

Compaction runs on the primary only (article [E]); the policy is ours (D15). Pointers are bucketed into tiers by pack size, `tier = bitlen(size / BaseBytes) / TierBits` with `TierBits = 2` (each tier four times larger). When the trailing run of adjacent same-tier pointers reaches `MinMerge` (default 4), the compactor writes a compaction WAL entry whose pack holds `reachable(refs at to) minus reachable(refs at from-1)` and whose `refs_after` is the absolute ref state at `to`, then replaces the merged pointers with one pointer in a single index CAS that first re-checks the pointers are still adjacent and unchanged. A merged pointer may fill a tier and cascade. Restore replays O(log n) pointers. Replicas apply a compaction pointer that straddles their position in full, which is safe because packs only add objects and ref state is absolute. Garbage collection deletes entries and packs not referenced by the index only after a retention window. This replaces our first design (D9), which rewrote a full snapshot each time and cost O(repository size) per compaction.

### 3.8 Invariants

These are the properties the code is written to preserve; the argument for each is in Section 6.

- **I1 Visibility.** Pushed state is visible if and only if the current index references it. Staged but unpublished objects are invisible.
- **I2 No dangling references.** Every pack and entry referenced by the current index exists in the store. Keys other than `index.json` are write-once, and garbage collection never deletes an object the index references.
- **I3 Dense order.** Pointers tile `[1, last_seq]` without gaps or overlaps; `last_seq` increases by one per published entry.
- **I4 Ref state.** `index.refs` equals the ref state obtained by applying every published entry in order (compaction entries carry absolute state).
- **I5 Acknowledgement implies durability.** A push is acknowledged only after the index CAS that references its pack and entry succeeded.
- **I6 At most once.** An entry id is published at most once; a retry with the same id returns the original result.
- **I7 Replica monotonicity.** A replica's `applied_seq` never decreases, and it serves a read only at a state at least as new as the index version it validated.

## 4. Implementation

Halyard is about 7,400 lines of non-test Go in `internal/` (plus `cmd/` binaries), using a minimal in-repo SigV4 S3 client (D12) so conditional headers are controlled exactly, and the upstream `git` binary for all Git semantics. Packages (from `AGENTS.md`): `storage` (memory, filesystem, S3, and a fault-injecting `Faulty` wrapper, D13), `wal`, `index` (CAS publish, batch publish), `refs` (reference transaction manager with group commit), `git` (wrapper, pkt-line parsing, prepared reference transactions), `materializer` (rebuild and catch-up), `replication` (gossip), `compaction`, `scheduler` (rendezvous, registry), `node`, `gateway`, `coordinator`, `testkit`. Standard library `log/slog` for logging, context cancellation throughout, bounded retries with backoff. `PutIf` is deliberately never retried at the S3 layer: a write that landed and then a lost response would turn a retry into a spurious precondition failure, so the caller re-reads and relies on idempotent entry ids (`docs/s3-notes.md`). S3 behaviour was observed on a real MinIO server (conditional headers honoured, `If-Match` on a missing key returns 404); no real AWS S3 was used.

### 4.1 Status of design decisions D1 to D15

"Implemented" means code exists and is on the push or read path. "Tested" lists the evidence we can point to; it does not mean exhaustively verified. "Planned" means not implemented. Status is derived from the code and test files, not from the roadmap prose alone (the roadmap's "Known gaps" list was stale on D6 and D14 while this paper was written; the code and `docs/design-decisions.md` D6 reflect the implemented state).

| ID | Decision | Status | Evidence |
|---|---|---|---|
| D1 | CAS on a single key is the only coordination primitive | implemented, tested | storage conformance for memory and fs; `TestS3CASRace` (16 concurrent creates give one winner), `TestS3Conformance` against MinIO (gated by `DGIT_S3_ENDPOINT`) |
| D2 | Persist then publish; idempotent keys | implemented, tested | `TestStageIsIdempotent`; fault scenario S2 (upload ok, publish fails, orphans collected, retry succeeds) |
| D3 | JSON index, one object per repository | implemented | `internal/index`; protocol doc; no size benchmark yet |
| D4 | Ref state in index, old values validated at CAS | implemented, tested | `TestSameBranchRaceExactlyOneWins`, `TestDisjointRefsAllSucceedWithDenseSeq`; scenarios S4, S12 |
| D5 | Replica apply by index-pack and update-ref, idempotent by seq | implemented, tested | materializer tests (catch-up, rebuild, tampered pack rejected, stale state ahead of index); S7, S8 |
| D6 | Group commit | implemented, tested | `TestGroupCommitReducesCASCalls`, `TestGroupCommitSameRefStillSingleWinner`, `TestPublishBatchSemantics`; ablation experiment in the benchmark harness (results pending, Section 5) |
| D7 | Gossip is a hint | implemented, tested | `internal/replication` tests; `TestAllGossipLostAntiEntropyStillConverges`; S5, S6 |
| D8 | Freshness before reads, fail closed | partly implemented | conditional GET and fail-closed implemented and tested (`TestReadsAreFreshEvenWithoutGossip`, S11); the opt-in stale-read mode is **planned, not implemented** |
| D9 | Full snapshot compaction | superseded by D15 | kept in the decisions file for the record |
| D10 | Rendezvous placement, advisory | implemented, tested | `TestRankDeterministicAndOrderIndependent`, `TestBalance`, `TestMinimalDisruptionOnNodeLoss`, gateway failover test |
| D11 | Shell out to upstream `git` | implemented | `internal/git`; compatibility suite in `tests/compat` |
| D12 | Minimal in-repo SigV4 S3 client | implemented, tested on MinIO only | `internal/storage/s3.go`, `s3_test.go`; `docs/s3-notes.md` |
| D13 | Fault-injecting store wrapper | implemented, tested | `TestFaulty`; used by all fault scenarios |
| D14 | Local reference transaction around the index CAS | implemented, tested | `TestRefTxnPrepareCommitAbort`; `node.Push` prepares, publishes, then commits or aborts; S1 covers stale ref lock cleanup after a crash. A dedicated test of crashes between prepare and commit at every point is not claimed |
| D15 | Geometric compaction recorded in the log | implemented, tested with limits | `internal/compaction` tests (merge shortens log, race with pushes, crash before CAS, stale replica after GC, ref create/delete); S8, S10. Multi-tier cascading has limited coverage, as recorded in the roadmap |

## 5. Evaluation plan and results

Principle: no number appears in this paper unless it was produced by a run recorded under `benchmarks/results/` (hardware, configuration and git commit metadata are written into each result file) or in `tests/fault-injection/results/latest.json`. At the time of writing, `docs/benchmarks.md` (the interpretation document referenced by `benchmarks/README.md`) is not present in the repository and the `benchmarks/results/` directory was not present in the working tree, so quantitative results below are placeholders.

### 5.1 Systems and workloads

The harness (`benchmarks/cmd/bench`, described in `benchmarks/README.md`) drives real `git` clients over smart HTTP against three systems: `baseline` (one bare repository behind `git upload-pack` and `receive-pack`), `sync-replica` (our own Spokes-style model with three local replicas and all-ack or majority-ack writes; a model, not GitHub's system), and `halyard` (the WAL, index CAS and materializer on a filesystem object store, optionally MinIO). Variants named `sim` inject latency and are labelled simulated. Workloads: `small-repo`, `medium-repo`, `large-repo`, `large-binary`, `many-small-commits`, `concurrent-branches`, `concurrent-clone`. Scenarios: WAL persistence (stage and publish timed separately), replication lag with and without gossip, recovery by rebuilding from the object store, compaction duration and restore time before and after. A replica scaling study varies the number of replicas (limited to one four-core host) and records host CPU saturation. A group commit ablation compares batching on and off. Statistics are per-repetition percentiles summarized across repetitions with a bootstrap confidence interval of the median when at least five repetitions exist.

### 5.2 Measured results

| Question | Metric (key in result JSON) | Result |
|---|---|---|
| Push latency of Halyard versus baseline and sync-replica | `push_p50_ms`, `push_p95_ms`, `push_p99_ms` | TODO: fill from benchmarks/results |
| WAL persistence cost split | `stage_*`, `publish_*`, `total_*` | TODO: fill from benchmarks/results |
| Clone and fetch throughput | `clone_mb_per_s`, `conc_clones_per_s`, `fetch_p50_ms` | TODO: fill from benchmarks/results |
| Replication lag with and without gossip | `lag_p50_ms`, `lag_p99_ms` | TODO: fill from benchmarks/results |
| Recovery from object storage alone | `rebuild_ms`, `rebuild_objstore_down_mb` | TODO: fill from benchmarks/results |
| Compaction effect on restore time | `compact_ms`, `restore_before_ms`, `restore_after_ms` | TODO: fill from benchmarks/results |
| Scaling of reads and pushes with replicas | `clones_per_min`, `pushes_per_min`, `cas_conflicts_per_push` | TODO: fill from benchmarks/results |
| Group commit benefit at high concurrency | CAS calls per push with batching on and off | TODO: fill from benchmarks/results |
| Object store bandwidth per push | `bytes_up_per_commit`, `bytes_down_per_commit` | TODO: fill from benchmarks/results |

Caveats that must accompany any numbers: a single shared host; simulated latency is not measurement of a real network or store; MinIO is not AWS S3; client process start-up is part of every latency; with few samples p95 and p99 approach the maximum. We make no attempt to compare against the article's reported figures (about 120 pushes per second on S3 Standard and above 300 on S3 Express One Zone, from its own unpublished hardware and workload).

### 5.3 Fault injection (recorded results)

`tests/fault-injection` contains 12 scenarios using the fault-injecting store, process kills and dropped responses. In the most recent recorded run (`tests/fault-injection/results/latest.json`, `generated_at` 2026-12-23T06:14:06Z) every scenario has `passed: true`, `lost_acked_commits: 0` and `duplicated_operations: 0`.

| # | Scenario | passed | lost acked commits | duplicated operations |
|---|---|---|---|---|
| 1 | node crash during push | true | 0 | 0 |
| 2 | upload succeeds, index publication fails | true | 0 | 0 |
| 3 | index published, gateway crashes before responding | true | 0 | 0 |
| 4 | two concurrent pushes to the same branch | true | 0 | 0 |
| 5 | gossip packets lost | true | 0 | 0 |
| 6 | gossip packets out of order | true | 0 | 0 |
| 7 | replica offline during multiple pushes | true | 0 | 0 |
| 8 | replica returns with stale local state | true | 0 | 0 |
| 9 | local repository corrupted | true | 0 | 0 |
| 10 | compaction crashes halfway | true | 0 | 0 |
| 11 | object storage temporarily unavailable | true | 0 | 0 |
| 12 | two gateways publish concurrently | true | 0 | 0 |

Recovery times per scenario are in the same file and are not repeated here. The scenarios are fixed scripts on in-process or local components, so they show that specified failures are handled, not that all interleavings are. This is the gap the formal and randomized work in Section 6.3 is meant to narrow.

## 6. Correctness arguments

Informal arguments follow. They are sketches against the invariants of Section 3.8 and assume the object store behaves as specified in Section 2 (single-key strong consistency and atomic conditional writes). Where a stronger or machine-checked statement exists it is linked in Section 6.3.

### 6.1 Safety

**Linearizable ref updates (I4, I5).** Define the linearization point of a push as the instant its `PutIf` on the index succeeds. Conditional writes to one key are serialized by the store, so successful CASes are totally ordered, each from the version it read. A publisher validates its expected old values against `index.refs` of exactly the version it is replacing; the CAS succeeds only if that version is still current. Hence for two pushes expecting the same old value of a ref at most one succeeds, and a successful push moved the ref from the value it expected. This gives "no lost update". Because a ref can legitimately return to an earlier value (A to B to A), the claim is that each publication was valid against the version it replaced, not that old values are never reused. A rejected push is linearized at a version where the ref differed from its expectation.

**No visibility of unpublished state (I1).** All data written before the CAS is under write-once keys not referenced by any index version. Replicas and clones discover data only through the index, so a crash before the CAS leaves invisible garbage that the sweeper may delete after the retention window.

**No dangling references (I2).** The pack and entry are persisted before the CAS that references them (D2). Strong read-after-write consistency implies a reader that sees the new index can read what it points to. Garbage collection deletes only keys absent from the current index and older than the retention window. The weak point is the window: if retention is shorter than the longest stage-to-publish latency, a staged but unpublished entry can be collected and later published. `Collect` accepts any retention value and does not enforce a floor (`docs/guarantees.md`); the default node retention is one hour. This is the one place where an I2 violation is possible by misconfiguration.

**Density and ordering (I3).** Each published index is the previous index plus one entry or a compaction that replaces a run of adjacent pointers by one covering the same range, after re-checking the run is unchanged. Both preserve tiling.

**Compaction correctness.** A merged pointer's pack contains the objects introduced in its range and its absolute ref state is the state at the end of the range, so replaying the merged pointer is equivalent to replaying the range. Applying a straddling pointer is idempotent because packs only add objects. A racing push forces the compactor's CAS to fail and be retried or abandoned; it cannot corrupt the index. Crash before CAS leaves orphans only (scenario S10).

**Idempotency (I6).** A retry with the same entry id finds the id in the index (or in `recent_ids` after merging, with sequence 0) and returns success without publishing again. Git clients cannot supply an id, so a client retry after a lost acknowledgement is recognized by `alreadyApplied` in `node.Push`, which accepts the retry if the conflicting ref already holds the value the push wanted. That path is tested in scenario S3 and the documented limitation is that the `recent_ids` window is 256 publications; a later retry is caught only by the ref-value check. The `alreadyApplied` check is value-based, so a retry after the ref moved on is rejected rather than acknowledged (safe, but the client sees a failure).

**Replica safety (I7).** Each apply step checks old ref values, advances `applied_seq` only after success, and rebuilds on any gap or inconsistency. A tampered pack in the store is rejected by checksum (`TestTamperedPackInStoreIsRejected`). Reads are gated on a conditional GET, so a node serving a read has validated that its state equals the index at some instant during the read.

### 6.2 Liveness and failure behaviour

Writes make progress when the object store is available: CAS failures are caused only by successful concurrent publications, so some writer always succeeds (lock-free in the progress sense), though an individual writer can starve under sustained contention up to its bounded retry limit. When the object store is unavailable, writes fail cleanly and reads fail closed (S11). A crashed node loses only local state, which is rebuilt from the store. Gossip failure affects latency only because the anti-entropy poll and the per-read conditional GET are independent of it (S5, S6).

### 6.3 Machine-checked and randomized evidence

At the time of writing, `docs/formal-verification.md` and `docs/chaos-testing.md` do not yet exist in this repository; they are being written separately. The repository does contain code that bears on this section, which we describe without claiming its results: an `internal/chaos` package with a history checker for compare-and-swap register linearizability (a Wing-and-Gong style search per ref), and a simulation core with models of the protocol. This paper will link those documents only when they exist. TODO: link `docs/formal-verification.md` and `docs/chaos-testing.md` here after they are merged, and quote their results exactly.

### 6.4 Threats to validity

- The object store is assumed correct. A store that ignores `If-Match` (some S3-compatible gateways, older MinIO) would break the design silently; the conformance and race tests detect this on the backends we run them against, and only MinIO was run.
- The ETag of a single-part upload is a content hash, so ABA through identical bytes is possible; the index contains a monotonic `last_seq` so consecutive versions always differ.
- Fault scenarios are scripted and few. Absence of failures in 12 scenarios is not a proof.
- Local disk corruption is detected by periodic scrub, not on every read.

## 7. Limitations and future work

Recorded limitations (`docs/guarantees.md`, `docs/implementation-roadmap.md`):

1. One index object per repository bounds the push rate of a single repository to the conditional-write rate of one key; group commit amortizes but does not remove this. GitHub's 2026 Ref-CAS and per-reference quorum scope point at the alternative of finer-grained agreement. [GitHub 2026a, 2026b]
2. No authentication or authorization; gossip is unauthenticated (hints are verified against the store, but the channel is open).
3. The opt-in stale-read mode (D8) is not implemented.
4. Compaction retention has no enforced floor.
5. Idempotency by entry id covers 256 publications after merging.
6. Repair rebuilds are not coordinated with in-flight requests on that node.
7. `HEAD` is fixed to `refs/heads/main`; Git protocol v2 and partial clone support are in progress per `docs/guarantees.md`.
8. Pushes are buffered in memory up to a configured maximum (1 GiB default).
9. Evaluation is single-host with MinIO; no real S3 or S3 Express One Zone; no multi-region behaviour; no cost model.
10. Compaction parameters (`MinMerge`, `BaseBytes`, `TierBits`) are untuned.

Future work:

- Shard the index (per-ref or per-ref-prefix pointers) and measure contention against the per-repository index, preserving atomic multi-ref pushes.
- Replace the heartbeat registry with SWIM-style membership and authenticate gossip.
- Lease-based compaction ownership, as GitHub describes for its compaction nodes, to avoid duplicated compaction work between nodes that disagree about rank.
- Machine-check the protocol (TLA+ or a model checker over the simulation core) including the retention window assumption.
- Randomized chaos testing with a linearizability checker across crashes and partial object store failures.
- Real S3 and S3 Express One Zone runs with request-cost accounting.
- Use Git's multi-pack-index or reftable for the materialized local repository to reduce pack count effects.
- Partial replicas (a node holds only recent history) and read-your-writes sessions across nodes.

## 8. Related work (summary)

The long form with evidence labels is `docs/related-work.md`; claims below inherit its labels.

**Git hosting.** GitHub DGit and Spokes replicate each repository on at least three file servers and require a majority to apply each update [GitHub 2016a, 2016b]; a pair of 2026 GitHub posts describes virtual replicas over Azure Blob Storage and a replicated Ref-CAS log with per-reference quorum scope [GitHub 2026a, 2026b]. GitLab's Gitaly Cluster uses Praefect with a PostgreSQL metadata store and quorum voting on reference updates through Git's `reference-transaction` hook [GitLab docs, GitLab epic]. The Cursor article attributes to Azure DevOps a design with packfiles in blob storage and refs in SQL Server; we found no Microsoft source for the split. [Cursor, secondhand] JGit's DHT storage was dropped after poor performance. [jgit-dev 2012] Bitbucket Mesh, Sapling and Mononoke, EdenFS and Perforce commit-edge address replication or client scale with little or no stated commit protocol in the sources we read. Netlify describes Git on S3 with per-ref `If-Match` CAS, the closest mechanism to Halyard. [Netlify]

**Distributed-systems background.** S3 strong consistency and conditional writes are the enabling primitives [AWS]. Delta Lake, Iceberg, Hudi and DuckLake solve the multi-writer commit problem on object stores with put-if-absent, metadata pointer swap, lock providers and SQL catalogs respectively [Armbrust 2020, Iceberg, Hudi, DuckLake]. LSM trees, Lucene's tiered merge and Git's geometric repack motivate our compaction [O'Neil 1996, Lucene, Git]. Rendezvous hashing gives routing without a table [Thaler and Ravishankar 1998]. Our gossip plus polling is direct mail plus anti-entropy [Demers et al.]; SWIM is a candidate membership layer [Das et al.]. Three-phase commit [Skeen 1981] and Paxos and Raft [Lamport 2001, Ongaro and Ousterhout 2014] are the protocols Halyard avoids by delegating agreement to the store's single-key conditional write. Correctness is stated as linearizability of per-ref compare-and-swap registers [Herlihy and Wing 1990], and the freshness protocol is RFC 9110 conditional requests [RFC 9110].

**Differences that matter.** Halyard has no replica quorum, no consensus component of its own, and no routing database; it inherits its fault tolerance and its consistency from the object store; and its contention point is one object per repository.

## 9. Conclusion

A Git hosting engine can be built as a WAL on an object store with a single-key CAS as the only coordination primitive. Under the stated assumptions the protocol gives linearizable ref updates, durability before acknowledgement, and disposable nodes. The implementation passes its component, integration and 12 fault-injection scenarios; performance numbers and machine-checked proofs are pending and are marked as such.

## References

See `docs/paper/references.md`. Bracketed keys in the text refer to entries there.
