# Halyard: A Write-Ahead Log on Object Storage for Distributed Git Hosting

An independent research implementation and study. Not affiliated with, endorsed by, or derived from the source code of any company named in this document.

Status: working draft, December 2026. Everything in this paper is traceable to files in this repository. `docs/paper/references.md` lists sources; `docs/related-work.md` is the long form of Section 8.

## Abstract

Hosting Git repositories at scale has historically meant replicating repositories across servers and coordinating the replicas with a commit protocol. In August 2026 Cursor published "Git at any scale", which describes a different design: record each push as an entry in a write-ahead log (WAL) stored in S3-compatible object storage, publish it by a compare-and-swap (CAS) on a small index object, keep ordinary Git repositories as disposable caches on node-local disks, and use gossip only as a hint. The article gives the shape of this design but leaves most mechanism unspecified. We built Halyard, a from-scratch study implementation in Go that reproduces the architecture, and we state, for every mechanism, whether it comes from the article or is our independent design. Halyard linearizes pushes with one conditional write per repository index, makes freshness checks with HTTP conditional GET, replicates by catch-up from the log, places repositories by rendezvous hashing, and keeps the log short with geometric compaction that is itself recorded in the log. We describe the protocol and its invariants, give correctness arguments, and report what is tested. Twelve scripted fault-injection scenarios all pass with zero acknowledged commits lost and zero duplicated operations in the most recent recorded run (which predates the later fixes and must be re-run). A TLA+ specification and an independent Go explicit-state checker agree on state counts at small bounds, catch six planted protocol mutants, and found a real garbage collection race that we reproduced against the code and fixed with write-once attempt keys, a publish deadline and a minimum retention (D16); a Jepsen-style randomized harness with a linearizability checker found two further real bugs in local replica handling, also fixed. The model checking is bounded and partial, the randomized runs are smoke-sized, and the performance evaluation is a set of explicit TODO placeholders because the clean benchmark runs are still pending. The study is limited to a single host and a MinIO object store, one index object per repository, static bearer-token authentication without TLS, and no comparison against production systems.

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
| Suffix ratio merge rule (`MinMerge` 4, ratio 1/3) | ours | D15, replaces D9 and the size tier rule that shipped first |
| Write-once attempt keys, publish deadline, minimum retention | ours | D16 |
| Local reference transaction around the index CAS | article [E] (figure), mechanics ours | D14 |
| Static bearer-token authentication, gateway limits | ours | `docs/security.md` |

### 3.2 Architecture

Clients speak Git smart HTTP to a stateless gateway, which routes by rendezvous hashing to a storage node. A storage node owns disposable bare repositories on local disk and runs the upstream `git` binary (`receive-pack`, `upload-pack`, `index-pack`, `update-ref`, `repack`) (D11). The object store holds all durable state. A coordinator tracks node heartbeats and exposes the healthy set; placement is a pure function of the repository id and that set, so the coordinator is not on the correctness path (D10). See `docs/architecture.md` and `docs/diagrams/`.

### 3.3 Storage layout and formats

```
repos/<repo>/index.json                          CAS-published index (the only mutable key)
repos/<repo>/wal/<id>.<ms>-<nonce>.wal           immutable WAL entry, one key per staging attempt
repos/<repo>/packs/<sha256>.<ms>-<nonce>.pack    immutable pack data, one key per staging attempt
```

Every key except `index.json` is write-once, and since D16 no key is ever written twice: `<ms>-<nonce>` is the attempt stamp (Unix milliseconds at the start of staging plus 4 random bytes, `wal.Attempt`), so a retry of the same push id, an identical pack from another push, or a second compactor merging the same range all write fresh keys. Objects written by earlier versions have legacy keys without a stamp and are still read and collected. A WAL entry carries `id`, `kind` (`push` or `compaction`), the pack key and checksum, the ref updates `(ref, old, new)`, `created_at` (which starts the publish deadline), and for compaction entries the covered range and the absolute ref state after the range, plus a checksum of the canonical header. The index carries `last_seq`, the compaction `frontier`, an ordered list of pointers, the authoritative `refs` at `last_seq`, and `recent_ids`, the last 256 published entry ids for deduplication after pointers are merged away. Each pointer covers a range `[from, seq]` and records the pack size that drives compaction. The sequence number is assigned by the index at publication, so an entry can be staged before its position is known. Full formats: `docs/protocol.md`.

![Key layout](../diagrams/key-layout.svg)

### 3.4 Push protocol

1. Receive the pack on the node (buffered in memory up to `MaxPushBytes`, 1 GiB by default, enforced after decompression). The node generates a fresh push id per request, because a Git client cannot supply one.
2. Take a lease on the node's local bare repository and run `index-pack` and the connectivity check. Prepare a local reference transaction (`git update-ref --stdin` with `start` and `prepare`), which locks the refs and verifies old values (D14). If prepare fails, the node re-reads the index. If the index disagrees with the client's old value the push is a genuine conflict. If it agrees, stale locks are cleared and the local preparation is retried up to 4 times, after which the push fails with `ErrRetryable` (nothing was published, the client may re-send).
3. Stage: upload the pack and the WAL entry under attempt keys. Nothing is visible yet (D2, D16).
4. Publish: read the index and its ETag; refuse an entry older than `MaxStageAge` (default 5 minutes, `ErrStageExpired`); check each `old` against `index.refs`, rejecting the push on mismatch; otherwise construct the next index with `seq = last_seq + 1` and issue `PutIf(index.json, new, etag)`. On precondition failure, re-read and retry with bounded attempts and jittered backoff. A group-commit loop coalesces concurrent publications for one repository into one CAS when their ref updates do not conflict; conflicting updates in the batch fail individually (D6).
5. On success, send a gossip hint, commit the local transaction, acknowledge the client, and apply locally through `Fresh`. If the local commit fails the acknowledged push is still durable and the next `Fresh` repairs the replica from the log. If publication fails, abort the local transaction and report failure. A retry whose first attempt was published but not acknowledged is recognized by `alreadyApplied` when the conflicting ref already holds the value the push wanted.

Steps 2 and 3 correspond to the article's LOCK and UPLOAD, 4 to GET and PUT, 5 to REF TXN (article figure 5, `docs/research-notes.md` 9.1), with the ordering of our own validation against `index.refs` being our design (D4) rather than a documented detail.

![Push flow](../diagrams/push-flow.svg)

### 3.5 Read protocol and replication

A node serves a fetch only after a conditional GET of `index.json` with the ETag of the last index it applied. 304 means serve; 200 returns a new index and the node catches up first by applying every pointer with `seq > applied_seq` in order (download pack, `index-pack`, `update-ref` with old-value check), persisting `applied_seq` and the ETag; if a needed pointer begins beyond `applied_seq + 1` (a gap) the node rebuilds the repository from scratch. If the store is unreachable the read fails closed. After a publish the primary sends a UDP datagram `{repo, seq, etag, node}`; receivers dedupe by `(repo, seq)`, treat it as an untrusted hint, and catch up immediately. A periodic anti-entropy poll runs regardless, so lost gossip costs latency only (D5, D7, D8). Periodically, a node also scrubs a repository (verifies refs and connectivity against the index) and rebuilds on mismatch, because a 304 proves currency but not disk integrity. The randomized harness (Section 6.3) showed that this was not enough on the read path, so two mechanisms were added. First, the 304 path now cross-checks the recorded ref count against the disk with stat calls and one directory listing (`Repo.Intact`, `HasAnyRef`, `HasAnyObjects`, no git process) and rebuilds before serving when the state claims refs but the disk has none; `docs/chaos-testing.md` measures about 45 microseconds for this check against about 2.2 ms for one `git for-each-ref` on a busy 4 core machine (`TestFastPathCheckCost`). It still does not detect arbitrary corruption at the current version. Second, rebuilds happen in a sibling directory and are swapped in by rename, eviction and wipe rename into a trash directory that is deleted after a grace period, and `Node.Acquire` (`Fresh` plus a shared lease) pins a repository while a request uses it, so a reader never sees an emptied or half-replayed repository.

### 3.6 Placement

Rendezvous (highest random weight) hashing of the repository id over healthy node ids yields a ranked list; rank 0 is the preferred primary. Placement is advisory: any node may act as primary because the index CAS arbitrates (D10).

### 3.7 Compaction

Compaction runs on the primary only (article [E]); the policy is ours (D15). The rule is a suffix ratio rule. Scanning from the newest pointer, find the rightmost pointer `i` such that at least `MinMerge` (default 4) pointers start at `i` and `size(i) < ratio * (sum of sizes after i)` with `ratio = 1/3`, and merge `[i, n)`. The compactor writes a compaction WAL entry whose pack holds `reachable(refs at to) minus reachable(refs at from-1)` and whose `refs_after` is the absolute ref state at `to`, then replaces the merged pointers with one pointer in a single index CAS that first re-checks the pointers are still adjacent and unchanged, and repeats until the rule finds nothing. When it stops, every pointer with `MinMerge` or more pointers behind it holds at least `ratio` times its tail, so the tail sum grows by `1 + ratio` per pointer going left and the index holds at most `MinMerge + log_{1+ratio}(total bytes / smallest push)` pointers for any push size distribution. A restore replays that many packs. Replicas apply a compaction pointer that straddles their position in full, which is safe because packs only add objects and ref state is absolute; a pointer that starts beyond `applied_seq + 1` is a gap and forces a rebuild.

The rule is the latest in a history that is part of the result. D9 rewrote a full snapshot each time and cost O(repository size) per compaction. The first D15 rule (merge while `size(prev) < 2 * size(next)`) bounds the pointers by log2 but merges about once per push. The size tier rule that shipped first (`tier = bitlen(size/BaseBytes)/2`, merge a trailing same-tier run of 4) merged rarely but, when pack sizes straddled a tier boundary, left the index growing linearly: 15263 pointers after 20000 pushes at lognormal sigma 0.3 in the planning simulation, and 65 of 80 pointers with the real compactor at sigma 1.0. The suffix rule keeps `MinMerge` batching and has the bound above for any distribution (Section 5.4 quotes the measured pointer counts and write amplification).

![Suffix ratio compaction](../diagrams/compaction-staircase.svg)

### 3.8 Invariants

These are the properties the code is written to preserve; the argument for each is in Section 6.

- **I1 Visibility.** Pushed state is visible if and only if the current index references it. Staged but unpublished objects are invisible.
- **I2 No dangling references.** Every pack and entry referenced by the current index exists in the store. Keys other than `index.json` are never written twice, garbage collection never deletes an object the index references, and (D16) an object that garbage collection is allowed to delete can no longer be published.
- **I3 Dense order.** Pointers tile `[1, last_seq]` without gaps or overlaps; `last_seq` increases by one per published entry.
- **I4 Ref state.** `index.refs` equals the ref state obtained by applying every published entry in order (compaction entries carry absolute state).
- **I5 Acknowledgement implies durability.** A push is acknowledged only after the index CAS that references its pack and entry succeeded.
- **I6 At most once.** An entry id is published at most once; a retry with the same id returns the original result.
- **I7 Replica monotonicity.** A replica's `applied_seq` never decreases, and it serves a read only at a state at least as new as the index version it validated.

### 3.9 Garbage collection (D16)

`Collect` deletes entries and packs the index does not reference. Our first version judged an unreferenced entry expired, then deleted it by key; a client retrying the same push id could rewrite the same deterministic key and publish it in between, leaving an index pointer to a missing object. The formal model found the weak spot and `TestCollectRacesSameIDRetry` and `TestCollectRacesSharedPack` reproduced it against the code (both failed before the fix; the second variant involves packs keyed by content hash and shared by byte-identical pushes, which the abstract model does not even express). Four rules, all enforced in code, close it:

1. Attempt keys are write-once (Section 3.3), so a key's content and stamp never change and "older than retention" is a stable verdict.
2. Publish deadline: every CAS attempt, right before the request is sent, rejects an entry whose `created_at` is older than `MaxStageAge` (5 minutes) with `ErrStageExpired`; the caller stages again as a new attempt.
3. `Collect` rejects a retention below `MinRetention` (15 minutes, three times `MaxStageAge`) with `ErrRetentionTooShort`. `Compactor.Unsafe` bypasses this for tests only.
4. A pack is deleted only with the entry that names it, or when no entry names it and its own key stamp is past retention (a client that died between pack and entry upload; these previously leaked forever).

A conforming publisher stops `MaxStageAge` after staging and `Collect` deletes only objects at least three times older, so an object that `Collect` may delete can no longer be published. The residual assumptions are bounded clock skew between clients and collectors and a CAS round trip within the margin `MinRetention - MaxStageAge`. The optional `VerifyStaged` check (one LIST per distinct key before the CAS, default off) adds defense in depth against deletion by something other than `Collect` such as a bucket lifecycle rule; it closes no window that the argument leaves open. Costs: a retry after a lost acknowledgement leaves one extra garbage attempt, identical packs are no longer deduplicated across pushes, and a push that stalls past the deadline fails and must be retried by the client.

![Write-once keys, deadline and retention](../diagrams/gc-timeline.svg)

### 3.10 Security model

Full text: `docs/security.md`; code in `internal/auth`, `internal/gateway`, `cmd/*`. Assumed attacker: anyone who can reach the gateway, a node or the coordinator, without credentials or with a low-privilege token. Authentication is static bearer tokens configured in the environment with roles `read` < `write` < `admin` and an optional repository prefix; Git clients present the token as the HTTP Basic password. Fetch needs `read`, push needs `write`, and the node admin endpoints, the coordinator's fault and rebuild endpoints and every unrecognized path need `admin`. The gateway enforces the policy and passes the client's `Authorization` header to the node unchanged, and nodes enforce again, so the gateway cannot be used to escalate. Tokens are compared in constant time (SHA-256 of each side, `subtle.ConstantTimeCompare`, no early exit) and are never logged. The gateway bounds request bodies (256 MiB, 413), spools bodies above 1 MiB to disk so failover can replay them, caps in-flight requests (512, 503 with `Retry-After`), and applies header, body, upstream and whole-request timeouts; nodes cap pushes at 1 GiB and fetch requests at 64 MiB, measured after decompression so a gzip bomb is rejected. With no tokens configured the system is open and the admin and fault endpoints answer 403 unless `DGIT_ADMIN_ENABLED=1`; every binary logs a `SECURITY WARNING`. Evidence: `internal/auth` (8 tests), `internal/gateway` (7 tests) and `tests/security` (9 tests with real git clients, directly and through the gateway, including gzip bomb and body limit).

Explicitly out of scope: TLS (terminate it in front; tokens travel in clear text otherwise), authentication or encryption of the UDP gossip channel (hints are verified against the store, so a hostile peer can only waste work) and of the object store credentials, per-user identity, audit logging, revocation without restart, brute-force throttling, ref-level permissions, and any defense against a malicious Git object (nodes run upstream `git` on untrusted packs within the size limits). The demo ships public example tokens that must be changed. The authentication and limit code has unit and integration tests but no external security review and no fuzzing.

## 4. Implementation

Halyard is about 8,500 lines of non-test Go in `internal/` (plus `cmd/` binaries), using a minimal in-repo SigV4 S3 client (D12) so conditional headers are controlled exactly, and the upstream `git` binary for all Git semantics. Packages (from `AGENTS.md`): `storage` (memory, filesystem, S3, and a fault-injecting `Faulty` wrapper, D13), `wal`, `index` (CAS publish, batch publish), `refs` (reference transaction manager with group commit), `git` (wrapper, pkt-line parsing, prepared reference transactions), `materializer` (rebuild and catch-up), `replication` (gossip), `compaction`, `scheduler` (rendezvous, registry), `node`, `gateway`, `coordinator`, `auth`, `chaos` (randomized harness and checkers), `testkit`. Standard library `log/slog` for logging, context cancellation throughout, bounded retries with backoff. `PutIf` is deliberately never retried at the S3 layer: a write that landed and then a lost response would turn a retry into a spurious precondition failure, so the caller re-reads and relies on idempotent entry ids (`docs/s3-notes.md`). S3 behaviour was observed on a real MinIO server (conditional headers honoured, `If-Match` on a missing key returns 404); no real AWS S3 was used.

### 4.1 Status of design decisions D1 to D16

"Implemented" means code exists and is on the push or read path. "Tested" lists the evidence we can point to; it does not mean exhaustively verified. "Planned" means not implemented. Status is derived from the code and test files, not from the roadmap prose (the roadmap's "Known gaps" list is stale on several items at the time of writing: it still lists the chaos findings, the tier rule and the `Collect` race as open).

| ID | Decision | Status | Evidence |
|---|---|---|---|
| D1 | CAS on a single key is the only coordination primitive | implemented, tested | storage conformance for memory and fs; `TestS3CASRace` (16 concurrent creates give one winner), `TestS3Conformance` against MinIO (gated by `DGIT_S3_ENDPOINT`) |
| D2 | Persist then publish | implemented, tested | `TestStageWritesFreshKeysPerAttempt`; fault scenario S2. The "idempotent keys" wording is superseded by D16: staged keys are unique per attempt, idempotency is by entry id |
| D3 | JSON index, one object per repository | implemented | `internal/index`; protocol doc; no index size benchmark yet |
| D4 | Ref state in index, old values validated at CAS | implemented, tested | `TestSameBranchRaceExactlyOneWins`, `TestDisjointRefsAllSucceedWithDenseSeq`; S4, S12; formal invariant NoLostUpdate |
| D5 | Replica apply by index-pack and update-ref, idempotent by seq | implemented, tested | materializer tests (catch-up, rebuild, tampered pack rejected, stale state ahead of index); S7, S8 |
| D6 | Group commit | implemented, tested | `TestGroupCommitReducesCASCalls`, `TestGroupCommitSameRefStillSingleWinner`, `TestPublishBatchSemantics`; the benefit ablation has no result yet (Section 5.2) |
| D7 | Gossip is a hint | implemented, tested | `internal/replication` tests; `TestAllGossipLostAntiEntropyStillConverges`; S5, S6 |
| D8 | Freshness before reads, fail closed | partly implemented | conditional GET and fail-closed implemented and tested (`TestReadsAreFreshEvenWithoutGossip`, S11); 304 path repairs a replica that lost its refs or objects (`internal/node/damage_test.go`); the opt-in stale-read mode is **planned, not implemented** |
| D9 | Full snapshot compaction | superseded by D15 | kept in the decisions file for the record |
| D10 | Rendezvous placement, advisory | implemented, tested | `TestRankDeterministicAndOrderIndependent`, `TestBalance`, `TestMinimalDisruptionOnNodeLoss`, gateway failover test |
| D11 | Shell out to upstream `git` | implemented | `internal/git`; compatibility suite in `tests/compat` |
| D12 | Minimal in-repo SigV4 S3 client | implemented, tested on MinIO only | `internal/storage/s3.go`, `s3_test.go`; `docs/s3-notes.md` |
| D13 | Fault-injecting store wrapper | implemented, tested | `TestFaulty`; used by all fault scenarios and by the chaos harness |
| D14 | Local reference transaction around the index CAS | implemented, tested | `node.Push` prepares under a lease, publishes, then commits or aborts: `TestRefTxnPrepareCommitAbort`, `TestPushSurvivesRebuildBetweenFreshAndPrepare`, `TestPrepareFailureWithMatchingIndexIsRetryable`; S1 covers stale ref lock cleanup. Crashes at every point between prepare and commit are not individually tested |
| D15 | Geometric compaction recorded in the log, suffix ratio rule | implemented, tested | `internal/compaction` tests (merge shortens log, race with pushes, crash before CAS, stale replica after GC, ref create/delete), `TestPolicyBoundsPointersForAnyPackSizeDistribution` (20000 pushes, 8 workloads), `TestPolicyWriteAmplification`, `TestRealCompactorPointerCountWithVariedPackSizes`; S8, S10. The planning tests model a merged pack as the sum of its parts; the primary-only scheduling and two concurrent compactors are not tested together |
| D16 | Write-once attempt keys, publish deadline, minimum retention | implemented, tested, model checked within bounds | `TestCollectRacesSameIDRetry` and `TestCollectRacesSharedPack` (failed before the fix), `TestCollectRejectsRetentionBelowMinimum`, `TestCollectRemovesOrphanPackAfterRetention`, `TestExpiredAttemptIsRefusedAndRestagedSurvivesCollect`, `TestVerifyStagedRefusesMissingObjects`; `TestFixedHolds` (268101 states, complete). Safety depends on bounded clock skew relative to the retention margin, which is not tested |

## 5. Evaluation plan and results

Principle: no number appears in this paper unless it was produced by a run recorded under `benchmarks/results/` (hardware, configuration and git commit metadata are written into each result file), by a named test, or in `tests/fault-injection/results/latest.json`. `docs/benchmarks.md` now exists and `benchmarks/results/` holds two exploratory runs (a quick matrix and a quick replica scaling study) taken on a shared 4 core host at 1 minute load average 9.9 to 13.2, with no group commit ablation, no full profile and no MinIO run. Those runs are not clean measurements and are deliberately not quoted here. The clean runs (`make bench-quick`, `make bench-scaling-quick`, `make bench-groupcommit-quick`, then the full profiles on a quiet machine) are pending, so every measured-result table below stays a TODO placeholder.

### 5.1 Systems and workloads

The harness (`benchmarks/cmd/bench`, described in `benchmarks/README.md`) drives real `git` clients over smart HTTP against three systems: `baseline` (one bare repository behind `git upload-pack` and `receive-pack`), `sync-replica` (our own Spokes-style model with three local replicas and all-ack or majority-ack writes; a model, not GitHub's system), and `halyard` (the WAL, index CAS and materializer on a filesystem object store, optionally MinIO). Variants named `sim` inject latency and are labelled simulated. Workloads: `small-repo`, `medium-repo`, `large-repo`, `large-binary`, `many-small-commits`, `concurrent-branches`, `concurrent-clone`. Scenarios: WAL persistence (stage and publish timed separately), replication lag with and without gossip, recovery by rebuilding from the object store, compaction duration and restore time before and after. A replica scaling study varies the number of replicas (limited to one four-core host) and records host CPU saturation. A group commit ablation compares batching on and off. Statistics are per-repetition percentiles summarized across repetitions with a bootstrap confidence interval of the median when at least five repetitions exist.

### 5.2 Measured results

| Question | Metric (key in result JSON) | Result |
|---|---|---|
| Push latency of Halyard versus baseline and sync-replica | `push_p50_ms`, `push_p95_ms`, `push_p99_ms` | TODO: pending clean benchmark run, fill only from benchmarks/results |
| WAL persistence cost split | `stage_*`, `publish_*`, `total_*` | TODO: pending clean benchmark run, fill only from benchmarks/results |
| Clone and fetch throughput | `clone_mb_per_s`, `conc_clones_per_s`, `fetch_p50_ms` | TODO: pending clean benchmark run, fill only from benchmarks/results |
| Replication lag with and without gossip | `lag_p50_ms`, `lag_p99_ms` | TODO: pending clean benchmark run, fill only from benchmarks/results |
| Recovery from object storage alone | `rebuild_ms`, `rebuild_objstore_down_mb` | TODO: pending clean benchmark run, fill only from benchmarks/results |
| Compaction effect on restore time | `compact_ms`, `restore_before_ms`, `restore_after_ms` | TODO: pending clean benchmark run, fill only from benchmarks/results |
| Scaling of reads and pushes with replicas | `clones_per_min`, `pushes_per_min`, `cas_conflicts_per_push` | TODO: pending clean benchmark run, fill only from benchmarks/results |
| Group commit benefit at high concurrency | CAS calls per push with batching on and off | TODO: pending clean benchmark run, fill only from benchmarks/results |
| Object store bandwidth per push | `bytes_up_per_commit`, `bytes_down_per_commit` | TODO: pending clean benchmark run, fill only from benchmarks/results |

Caveats that must accompany any numbers: a single shared host; simulated latency is not measurement of a real network or store; MinIO is not AWS S3; client process start-up is part of every latency; with few samples p95 and p99 approach the maximum. We make no attempt to compare against the article's reported figures (about 120 pushes per second on S3 Standard and above 300 on S3 Express One Zone, from its own unpublished hardware and workload).

### 5.3 Fault injection (recorded results)

`tests/fault-injection` contains 12 scenarios using the fault-injecting store, process kills and dropped responses. In the most recent recorded run (`tests/fault-injection/results/latest.json`, `generated_at` 2026-12-23T06:14:06Z) every scenario has `passed: true`, `lost_acked_commits: 0` and `duplicated_operations: 0`.

| # | Scenario | passed | acked commits | lost acked commits | duplicated operations | recovery ms | final index seq |
|---|---|---|---|---|---|---|---|
| 1 | node crash during push | true | 3 | 0 | 0 | 1058.867 | 3 |
| 2 | upload succeeds, index publication fails | true | 2 | 0 | 0 | 99.546 | 2 |
| 3 | index published, gateway crashes before responding | true | 2 | 0 | 0 | 30.703 | 1 |
| 4 | two concurrent pushes to the same branch | true | 25 | 0 | 0 | 0 | 25 |
| 5 | gossip packets lost | true | 6 | 0 | 0 | 0.132 | 6 |
| 6 | gossip packets out of order | true | 11 | 0 | 0 | 40.804 | 11 |
| 7 | replica offline during multiple pushes | true | 7 | 0 | 0 | 124.415 | 7 |
| 8 | replica returns with stale local state | true | 14 | 0 | 0 | 88.796 | 14 |
| 9 | local repository corrupted | true | 4 | 0 | 0 | 78.983 | 4 |
| 10 | compaction crashes halfway | true | 11 | 0 | 0 | 12.381 | 11 |
| 11 | object storage temporarily unavailable | true | 3 | 0 | 0 | 111.502 | 3 |
| 12 | two gateways publish concurrently | true | 3 | 0 | 0 | 0 | 10 |

Caveats. This file was generated before the commits that introduced write-once attempt keys (8f12d1d), the node repair and lease changes (c0f690a) and the suffix ratio rule (790a4bc); the first of those commits also edited the scenario tests, but the JSON was not regenerated, so it describes the earlier code. TODO: re-run `tests/fault-injection` and replace this table. The recovery times are wall clock on a shared host and the scenarios are fixed scripts on in-process or local components, so they show that specified failures are handled, not that all interleavings are. Scenario 12 records `final_index_seq` 10 with 3 acknowledged commits; we report the fields as recorded and do not explain the difference here.

### 5.4 Compaction policy (deterministic tests, no I/O)

These numbers come from `internal/compaction/growth_test.go` and are quoted from `docs/protocol.md`; they exercise the planning rule on synthetic push sizes (a merged pack is the sum of its parts) and are not benchmark results: 8 to 57 pointers over 20000 pushes for identical, lognormal (sigma 0.3 to 2), bimodal, alternating, growing and shrinking sizes (bound 39 to 98), write amplification 6.0 at lognormal sigma 0.6 (rewritten bytes per pushed byte; 4.8 to 6.7 across the workloads in the exploration run). The replaced tier rule left 15263 pointers after 20000 pushes at lognormal sigma 0.3, and 65 of 80 with the real compactor at sigma 1.0 (now 8). Restore time before and after compaction on a real repository is a pending benchmark (Section 5.2).

## 6. Correctness arguments

Informal arguments follow. They are sketches against the invariants of Section 3.8 and assume the object store behaves as specified in Section 2 (single-key strong consistency and atomic conditional writes). Where a stronger or machine-checked statement exists it is linked in Section 6.3.

### 6.1 Safety

**Linearizable ref updates (I4, I5).** Define the linearization point of a push as the instant its `PutIf` on the index succeeds. Conditional writes to one key are serialized by the store, so successful CASes are totally ordered, each from the version it read. A publisher validates its expected old values against `index.refs` of exactly the version it is replacing; the CAS succeeds only if that version is still current. Hence for two pushes expecting the same old value of a ref at most one succeeds, and a successful push moved the ref from the value it expected. This gives "no lost update". Because a ref can legitimately return to an earlier value (A to B to A), the claim is that each publication was valid against the version it replaced, not that old values are never reused. A rejected push is linearized at a version where the ref differed from its expectation.

**No visibility of unpublished state (I1).** All data written before the CAS is under write-once keys not referenced by any index version. Replicas and clones discover data only through the index, so a crash before the CAS leaves invisible garbage that the sweeper may delete after the retention window.

**No dangling references (I2).** The pack and entry are persisted before the CAS that references them (D2). Strong read-after-write consistency implies a reader that sees the new index can read what it points to. Garbage collection deletes only keys absent from the current index, and the weak point is the race between a delete and a late publish of the same object. The first implementation had this race (Section 3.9); D16 closes it with three rules (attempt keys that are never rewritten, a publish deadline `MaxStageAge`, and `Collect` refusing a retention below `3 * MaxStageAge`), so that an object `Collect` may delete is older than the deadline and cannot be published. The argument is conditional on two timing assumptions that the model does not prove: the CAS request is sent within the margin of the deadline check (in the implementation the check runs when the request is built, the model checks it atomically with the CAS), and clock skew between clients and the collector is small against the margin of 10 minutes. A store lifecycle rule or another actor deleting live objects is outside the argument (`VerifyStaged` narrows that).

**Density and ordering (I3).** Each published index is the previous index plus one entry or a compaction that replaces a run of adjacent pointers by one covering the same range, after re-checking the run is unchanged. Both preserve tiling.

**Compaction correctness.** A merged pointer's pack contains the objects introduced in its range and its absolute ref state is the state at the end of the range, so replaying the merged pointer is equivalent to replaying the range. Applying a straddling pointer is idempotent because packs only add objects. A racing push forces the compactor's CAS to fail and be retried or abandoned; it cannot corrupt the index. Crash before CAS leaves orphans only (scenario S10).

**Idempotency (I6).** A retry with the same entry id finds the id in the index (or in `recent_ids` after merging, with sequence 0) and returns success without publishing again. Git clients cannot supply an id, so a client retry after a lost acknowledgement is recognized by `alreadyApplied` in `node.Push`, which accepts the retry if the conflicting ref already holds the value the push wanted. That path is exercised end to end by scenario S3 (`docs/guarantees.md` G3; no dedicated unit test of `alreadyApplied`). The model found one violation of this invariant (weak spot (b) in Section 6.3): if more than `Win` publications (256 in code) happen between a push and a retry with the same id, and the ref has returned to its old value, the retry could be published a second time. It needs a retry with the same id, which `node.Push` never does (fresh id per request), and it is documented, not fixed. The `alreadyApplied` check is value-based, so a retry after the ref moved on is rejected rather than acknowledged (safe, but the client sees a failure).

**Replica safety (I7).** Each apply step checks old ref values, advances `applied_seq` only after success, and rebuilds on any gap or inconsistency. A tampered pack in the store is rejected by checksum (`TestTamperedPackInStoreIsRejected`). Reads are gated on a conditional GET, so a node serving a read has validated that its state equals the index at some instant during the read.

### 6.2 Liveness and failure behaviour

Writes make progress when the object store is available: CAS failures are caused only by successful concurrent publications, so some writer always succeeds (lock-free in the progress sense), though an individual writer can starve under sustained contention up to its bounded retry limit. When the object store is unavailable, writes fail cleanly and reads fail closed (S11). A crashed node loses only local state, which is rebuilt from the store. Gossip failure affects latency only because the anti-entropy poll and the per-read conditional GET are independent of it (S5, S6).

### 6.3 Machine-checked and randomized evidence

**Formal model.** Full text: `docs/formal-verification.md`. Status there: partial. The specification (`formal/Halyard.tla`, `formal/Halyard.cfg`) and an independent Go explicit-state checker (`formal/model`) encode the same variables and transitions (one mutable CAS key, write-once other keys, clients that stage, publish and retry, compactors, a collector, replicas, ghost history). Invariants: TypeOK, RefsEqReplay, Tiling, FrontierOK, NoLostUpdate, AckedNotLost, ReplicasPrefix, NoDangling, IdemPerId and the action property GcNeverDeletesProtected. Quoted from that document:

- TLC (Java 17, tla2tools 1.8.0) and the Go checker report identical distinct state counts on small configurations: 12769 (2 pushes, retries), 2511 (compaction), 5375 (GC), 3981 (replica), 47391 (3 pushes), all with 1 ref, NV=1, no violation. The full `Halyard.cfg` bounds of the target (NP=3, NC=2, NR=2) were not completed by TLC (over 1.3M distinct states when stopped, still growing).
- Go `TestFaithfulHolds`: 2 pushes, 1 ref, NV=1, 1 compactor, 1 replica, 1 GC scan, no new-id retries, Win=4: 121847 states, 729339 transitions, depth 36, all invariants hold. Larger Go runs (4 pushes with retries; 3 pushes with 2 compactors and 2 replicas; 3 pushes with GC) hit a 6M state limit incomplete with no violation found before the limit. That is not a proof.
- Six planted mutants are all caught: no CAS version check (RefsEqReplay, 1957 states, 10 steps), no old-ref validation (NoLostUpdate, 173, 5), no adjacency check in compaction (Tiling, 363449, 23), GC deletes a referenced object (GcNeverDeletesProtected, 309, 6), compaction clears index refs (RefsEqReplay, 23132, 14), compaction entry drops `refs_after` (ReplicasPrefix, 37309, 16).
- Weak spots, each run and each violating: (a) retention shorter than a push, `RetSafe=false`, NoDangling, 7 steps, 827 states; (b) `recent_ids` overflow, `Win=2`, IdemPerId, 25 steps, 1849779 states (not fixed, see Section 6.1); (c) `Collect` deletes from a stale scan and a retry rewrites the key, GcNeverDeletesProtected, 11 steps, 6372 states; (c') as (c) with only a publish deadline, 11 steps; (c'') attempt keys but no deadline, 7 steps.
- The fix is checked: the `Fixed` configuration (`RetSafe=false, GcSnapshot=true, FreshKeys, Deadline`, so the collector deletes from a stale scan and nothing is assumed about in-flight attempts) holds at the bounds where (c), (c') and (c'') fail. `TestFixedHolds` is complete at 268101 states; with new-id retries (`TestFixedHoldsWithNewIdRetries`) at 1042838 states; TLC on the same bounds gives 268101 distinct states, 1482671 generated, depth 37, no error, in 1 min 55 s on 2 workers, equal to the Go checker's count. `formal/Legacy.cfg` (fix off) gives NoDangling with a 7 state trace in TLC.

The model proves the protocol logic given the timing assumption, not the assumption. It is bounded (small values, one ref in most runs, at most 4 pushes), the compaction size policy is over-approximated, Git object contents are abstracted to refs, and liveness and freshness are not checked. The full 3 client, 2 compactor bounds remain out of reach, and the `Fixed` runs with replicas were stopped unfinished.

**Randomized chaos testing.** Full text: `docs/chaos-testing.md`. `internal/chaos` is an in-process multi-node cluster over one memory store behind the faulty wrapper with real UDP gossip, anti-entropy and scrub loops, a seeded workload (pushes through random nodes, deliberately stale pushes, client retries of unknown-outcome pushes, reads) and a seeded nemesis (store faults before and after write, delays, outage, compaction, `Collect`, idle eviction, scrub, kill, restart, disk wipe, gossip faults). Every operation is recorded with logical invoke and complete ticks and checked by a Wing and Gong style linearizability search per ref (a CAS register, with unknown-outcome pushes optional), read-your-writes and monotonic reads, index invariants (tiling, duplicate ids, entry and pack presence, valid CAS chain, refs equal replay), durability (every acknowledged commit reachable from a brand new node, plus fsck) and convergence after healing. Three planted bugs (`DropCAS`, `StaleReplica`, `LostWALWrites`) are all flagged by the checker. The harness found two real bugs, both fixed in c0f690a with deterministic tests that failed before the fix: (1) empty reads after local disk faults (a rebuild or eviction exposed an emptied or half-replayed directory to a reader, and the 304 path trusted recorded state over a repository that had lost its refs), and (2) pushes rejected with "ref changed or is locked" while the index held the pusher's exact old value (a rebuild, eviction or wipe between the local ingest and the ref transaction prepare). It also found one bug in the checker itself (pruning unknown-outcome writes too eagerly produced false rejections). Blog post 7 tells the story.

What ran, as recorded: the smoke profile (full fault mix, 4 workers, 25 operations) run one seed at a time over 14 seeds (11, 12 and 100 to 111) was green, per the working-tree version of `docs/chaos-testing.md` at the time of writing (that edit was not yet committed, and its section for the long profile still holds a placeholder). TODO: quote the long profile (`DGIT_CHAOS_LONG=1`, 6 workers, 200 operations, 4 nodes) once `docs/chaos-testing.md` records it. Limits stated there: the generator calls `node.Push` directly with in-process packs rather than a real Git client over HTTP, ref deletion is not generated, `Collect` with retention 0 is unsafe by design (the harness uses 300 ms), interleavings are real concurrency and a seed usually but not always reproduces a failure, and an external non-atomic `rm -rf` racing a read can still be listed as ref-less for that one read.

### 6.4 Threats to validity

- The object store is assumed correct. A store that ignores `If-Match` (some S3-compatible gateways, older MinIO) would break the design silently; the conformance and race tests detect this on the backends we run them against, and only MinIO was run.
- The ETag of a single-part upload is a content hash, so ABA through identical bytes is possible; the index contains a monotonic `last_seq` so consecutive versions always differ.
- Garbage collection safety rests on timing: bounded clock skew and a CAS round trip within the margin between `MaxStageAge` and `MinRetention`. This is stated, not tested.
- The model is bounded and partial (Section 6.3); the full target bounds were not exhausted, and the model abstracts Git objects and the compaction size policy.
- Fault scenarios are scripted and few, the chaos runs are smoke-sized and drive `node.Push` rather than a Git client, and absence of failures is not a proof. The recorded fault-injection results predate the latest code.
- The authentication and limits code has not had an external review.
- Local disk corruption is detected by periodic scrub and by the 304-path cross-check of refs and objects, not by a full verification on every read.

## 7. Limitations and future work

Recorded limitations (`docs/guarantees.md`, `docs/implementation-roadmap.md`, `docs/security.md`; both of the first two partly lag the code on the items marked as fixed below):

1. One index object per repository bounds the push rate of a single repository to the conditional-write rate of one key; group commit amortizes but does not remove this. GitHub's 2026 Ref-CAS and per-reference quorum scope point at the alternative of finer-grained agreement. [GitHub 2026a, 2026b]
2. Authentication is static bearer tokens with three roles and prefix scoping: no TLS, no per-user identity, no audit log, no revocation without restart, no brute-force throttling, no ref-level permissions. Gossip and object store credentials are outside the scheme, and the demo tokens are public.
3. The opt-in stale-read mode (D8) is not implemented.
4. `Collect` retention is now enforced (D16, fixed); safety depends on bounded clock skew.
5. Idempotency by entry id covers 256 publications after merging; the model reproduces a double publication beyond that window with a same-id retry, which `node.Push` never issues (not fixed).
6. Repair rebuilds no longer expose partial repositories to leased readers (fixed), but `http.go` still calls `Fresh` instead of `Acquire` for fetches, per `docs/chaos-testing.md`, so the lease protection is not yet on the HTTP read path. An external non-atomic deletion of a repository can still be read as ref-less once.
7. `HEAD` is fixed to `refs/heads/main`; Git protocol v2 and partial clone support are in progress per `docs/git-compatibility.md`.
8. Pushes are buffered in memory on a node up to `MaxPushBytes` (1 GiB default), and the gateway buffers or spools a whole push before forwarding it so failover can replay it.
9. Evaluation is single-host with MinIO at best; no real S3 or S3 Express One Zone; no multi-region behaviour; no cost model. The clean benchmark runs are pending.
10. Compaction parameters (`MinMerge`, `ratio`) are untuned beyond the growth tests.
11. Verification is bounded: the formal model did not exhaust the full bounds and the chaos harness does not yet use a real Git client over HTTP.

Future work:

- Shard the index (per-ref or per-ref-prefix pointers) and measure contention against the per-repository index, preserving atomic multi-ref pushes.
- Replace the heartbeat registry with SWIM-style membership and authenticate gossip.
- Lease-based compaction ownership, as GitHub describes for its compaction nodes, to avoid duplicated compaction work between nodes that disagree about rank.
- Extend the machine-checked protocol to the full target bounds (3 clients, 2 refs, 4 pushes, 2 replicas) and model the timing assumption of D16 (CAS latency and clock skew) explicitly.
- Run the long chaos profile at scale, drive it with a real Git client over HTTP, and generate ref deletion and external non-atomic disk faults.
- Real S3 and S3 Express One Zone runs with request-cost accounting.
- Use Git's multi-pack-index or reftable for the materialized local repository to reduce pack count effects.
- Partial replicas (a node holds only recent history) and read-your-writes sessions across nodes.

## 8. Related work (summary)

The long form with evidence labels is `docs/related-work.md`; claims below inherit its labels.

**Git hosting.** GitHub DGit and Spokes replicate each repository on at least three file servers and require a majority to apply each update [GitHub 2016a, 2016b]; a pair of 2026 GitHub posts describes virtual replicas over Azure Blob Storage and a replicated Ref-CAS log with per-reference quorum scope [GitHub 2026a, 2026b]. GitLab's Gitaly Cluster uses Praefect with a PostgreSQL metadata store and quorum voting on reference updates through Git's `reference-transaction` hook [GitLab docs, GitLab epic]. The Cursor article attributes to Azure DevOps a design with packfiles in blob storage and refs in SQL Server; we found no Microsoft source for the split. [Cursor, secondhand] JGit's DHT storage was dropped after poor performance. [jgit-dev 2012] Bitbucket Mesh, Sapling and Mononoke, EdenFS and Perforce commit-edge address replication or client scale with little or no stated commit protocol in the sources we read. Netlify describes Git on S3 with per-ref `If-Match` CAS, the closest mechanism to Halyard. [Netlify]

**Distributed-systems background.** S3 strong consistency and conditional writes are the enabling primitives [AWS]. Delta Lake, Iceberg, Hudi and DuckLake solve the multi-writer commit problem on object stores with put-if-absent, metadata pointer swap, lock providers and SQL catalogs respectively [Armbrust 2020, Iceberg, Hudi, DuckLake]. LSM trees, Lucene's tiered merge and Git's geometric repack motivate our compaction [O'Neil 1996, Lucene, Git]. Rendezvous hashing gives routing without a table [Thaler and Ravishankar 1998]. Our gossip plus polling is direct mail plus anti-entropy [Demers et al.]; SWIM is a candidate membership layer [Das et al.]. Three-phase commit [Skeen 1981] and Paxos and Raft [Lamport 2001, Ongaro and Ousterhout 2014] are the protocols Halyard avoids by delegating agreement to the store's single-key conditional write. Correctness is stated as linearizability of per-ref compare-and-swap registers [Herlihy and Wing 1990], and the freshness protocol is RFC 9110 conditional requests [RFC 9110].

**Differences that matter.** Halyard has no replica quorum, no consensus component of its own, and no routing database; it inherits its fault tolerance and its consistency from the object store; and its contention point is one object per repository.

## 9. Conclusion

A Git hosting engine can be built as a WAL on an object store with a single-key CAS as the only coordination primitive. Under the stated assumptions the protocol gives linearizable ref updates, durability before acknowledgement, and disposable nodes. The implementation passes its component, integration and 12 fault-injection scenarios; a bounded model check and randomized fault injection found and fixed one protocol-level race (garbage collection) and two implementation bugs (local replica handling) that the scripted tests had not. What remains pending is stated in Section 5 (clean performance numbers, a regenerated fault-injection result file) and Section 6.3 (the full model bounds and the long chaos profile).

## References

See `docs/paper/references.md`. Bracketed keys in the text refer to entries there.
