# Design decisions

Everything here is **our independent design**, not a claim about Cursor's implementation. Each entry: decision, alternatives, tradeoff.

## D1. Object store contract: CAS on a single key

The only coordination primitive is a compare-and-swap on one object: `PutIf(key, data, expectedVersion)` where version is the ETag (S3 `If-Match`, or `If-None-Match: *` for create). There are no multi-object transactions.
- Alternative: external lock service (etcd). Rejected: adds a second source of truth the article avoids.
- Tradeoff: all linearization funnels through one index object per repo, so push rate per repo is bounded by CAS round trip time. Batching (D6) mitigates.

## D2. Two-step publication: persist, then publish

A push first uploads immutable objects (pack, WAL entry). These are invisible. Publication is a CAS on the repo index that appends a pointer to the WAL entry. Anything uploaded but unpublished is garbage that a sweeper may delete after a grace period. Idempotency is by entry id in the index; staged keys are unique per attempt (see D16), not deterministic.

## D3. Index format: JSON, one object per repo

The index lists the latest snapshot, the ordered WAL entry pointers after it, and the compaction frontier. JSON for debuggability in a research project. Size bounded by compaction. Alternative: protobuf (smaller, faster); revisit if index size shows up in benchmarks.

## D4. Reference state lives in the WAL, checked by the index CAS

Each WAL entry carries the ref updates as `(ref, old, new)` triples. The index CAS provides the linearization point. A writer that loses the CAS refetches the index, replays new entries onto its view of refs, re-validates its expected old values, and either retries (if refs still match) or fails the push with a non-fast-forward style rejection. This gives "only one of A->B and A->C wins".

## D5. Replicas apply entries by fetching the pack and running the ref update

Replica apply is: download pack, `git index-pack`/unpack into the bare repo, apply ref updates with `git update-ref` using the recorded old values as a check. Apply is idempotent by sequence number; replicas persist `applied_seq` and the last index ETag.

## D6. Batching (implemented: group commit, see internal/refs and index.PublishBatch)

A group-commit loop on each primary coalesces concurrent pushes to the same repo into a single WAL entry batch and one index CAS, when their ref updates do not conflict. Conflicting updates in a batch fail individually.

## D7. Gossip is a hint

UDP datagram: `{repo, seq, etag, node}` with a magic and version byte. Receivers dedupe by seq, ignore stale ones, and trigger an immediate catch-up. A periodic anti-entropy poll (conditional GET) runs regardless, so lost gossip only costs latency.

## D8. Freshness before reads

A replica serves a read only after a conditional GET against the index. 304 means serve. 200 means catch up first. If the object store is unreachable, reads fail closed by default, with an opt-in stale read mode that is reported in metrics and response headers.

## D9. Compaction (superseded by D15; kept for the record)

Primary only, triggered by WAL length or bytes. Steps: materialize at sequence N, produce a snapshot pack (`git repack -a -d` into one pack plus refs file), upload under a content hash key, then CAS the index to set `snapshot=N` and drop entries <= N from the pointer list. Raced pushes simply force a CAS retry that rebases onto the new index. Old WAL objects are deleted after a retention window, never before the index no longer references them.

## D10. Placement

Rendezvous (highest random weight) hashing of `repo_id` over healthy node ids gives a ranked list. Rank 0 is the preferred primary, ranks 1..R-1 are warm replicas. Placement is advisory. Correctness never depends on it.

## D11. Local storage and Git

Shell out to the upstream `git` binary (`receive-pack`, `upload-pack`, `index-pack`, `update-ref`, `repack`). No packfile parsing in Go.

## D12. S3 client

Minimal in-repo SigV4 client (about 200 lines) to avoid a heavy SDK dependency and to control conditional request headers precisely. MinIO for local runs.

## D13. Testing the store

A fault-injecting `Store` wrapper can fail, delay or crash at named points (before/after put, before/after CAS). Scenario tests use it deterministically.

## D14. Local reference transaction around the index CAS (implemented, article-faithful)

The article's push flow prepares a reference transaction on the local repo (locks the ref and verifies the old value), then conditionally updates the index, then commits (or aborts) the transaction. Git supports this directly with `git update-ref --stdin` (`start`, `prepare`, `commit`, `abort`). Our first implementation validates old values against `index.refs` and applies locally after publication, which is equivalent for correctness (the CAS is the linearization point) but does not serialize same-node pushes through git's ref locks. We will add prepare/commit/abort around the CAS so the local repo participates in the transaction as described, and test crash points between prepare and commit.

## D15. Geometric compaction recorded in the log (implemented, replaces D9 full snapshots)

A full snapshot costs O(repository size) every time. The article's compaction figure shows geometrically sized packs with a moving frontier and compacted packs occupying log positions. We will keep the index as a list of pointers where a pointer covers a range of sequence numbers `[from, to]` with a pack and the ref values after `to`. Merge rule (revised after the growth study): the suffix ratio rule. Find the rightmost pointer with at least `MinMerge` pointers from it to the end whose size is below `ratio` (1/3) times everything after it, and merge from there to the end. Sizes are floored at 1 byte so that ref-only pushes (pack size 0) are merged too; with raw sizes `0 < ratio * 0` never holds and the index grew without bound on them. The first version of D15 (merge while `size(prev) < 2 * size(next)`) bounds the pointers by log2 but merges about once per push; the size tier rule that shipped first (4 trailing pointers of one `bitlen(size/4096)/2` tier) merged rarely but left the index growing linearly when pack sizes straddled a tier boundary (15263 pointers after 20000 pushes at lognormal sigma 0.3, 65 of 80 with the real compactor at sigma 1.0). The suffix rule keeps `MinMerge` batching, gives the proven bound `MinMerge + log_{1+ratio}(total / smallest push)` for any size distribution, and measured write amplification about 6 (`internal/compaction/growth_test.go`). Replicas apply pointers with `to > applied` in order, which is idempotent because packs only add objects; a pointer starting beyond `applied + 1` is a gap and forces a rebuild. Restore replays at most that many packs. Deletion rules from D9 (retention window, only unreferenced objects) are unchanged except as strengthened by D16.

## D16. Write-once attempt keys, publish deadline, minimum retention (garbage collection fix)

Problem (reproduced, formal trace in `docs/formal-verification.md`): `Collect` judged an unreferenced entry expired, then deleted it by key; a client retrying the same push id had meanwhile rewritten the same deterministic key and published it. Packs keyed by content hash were shared between independent pushes and had the same race.

Decision: every staging attempt (client push, compaction merge) writes keys containing a stamp and a nonce and never rewrites one; `Publish` refuses entries older than `MaxStageAge`; `Collect` refuses retention below 3 times that and removes stamped orphan packs. Alternatives rejected: (1) revalidate before delete (leaves a window of one round trip between the re-read and the delete, no conditional delete in the store contract, so unsound); (2) existence check before the CAS as the only defense (a delete between the check and the CAS is possible, so it cannot give "never acknowledged"; but it does cover unbounded clock skew except for one round trip, so it is on by default in `refs.Manager` as `VerifyStaged`, opt out with `NoVerifyStaged`, costing 2 concurrent LISTs per push, and `Commit` restages once on `ErrStageExpired` or `ErrStagedMissing`); (3) tombstones in the index (sound but adds a protocol round and a failure mode when the collector dies). Tradeoffs: a retry after a lost acknowledgement leaves one extra garbage attempt (collected after retention), identical packs are no longer deduplicated across pushes, a push that stalls beyond the deadline fails and must be retried by the client, and safety depends on bounded clock skew relative to the retention margin.
