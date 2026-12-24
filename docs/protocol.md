# Protocol and storage formats (independent design)

## Object store layout

```
repos/<repo>/index.json                 CAS-published index (the only mutable key)
repos/<repo>/wal/<id>.<ms>-<nonce>.wal  immutable WAL entry (JSON header + pack reference), one key per staging attempt
repos/<repo>/packs/<sha256>.<ms>-<nonce>.pack   immutable packfile data, one key per staging attempt
nodes/<node>.json                       optional node registration (advisory)
```

Every key except `index.json` is write-once, and since the garbage collection fix no key is ever written twice: `<ms>-<nonce>` is the attempt stamp (Unix milliseconds of the start of staging plus 4 random bytes, `wal.Attempt`), so a retry of the same push id, an identical pack from another push, or a second compactor merging the same range all write fresh keys. Idempotency is by entry `id`, resolved in the index at publication. Objects written by earlier versions have the legacy keys `wal/<id>.wal` and `packs/<sha256>.pack`; pointers carry the key, so both kinds are read and collected.

## WAL entry

```json
{
  "version": 1,
  "repo": "org/repo",
  "id": "push-uuid-or-idempotency-key",
  "created_at": "RFC3339",
  "node": "node-a",
  "kind": "push | compaction",
  "pack": {"key": "repos/.../packs/<sha>.pack", "sha256": "...", "size": 1234},
  "ref_updates": [{"ref": "refs/heads/main", "old": "<sha>|0000", "new": "<sha>|0000"}],
  "range": {"from": 1, "to": 12},          // compaction entries only
  "refs_after": {"refs/heads/main": "<sha>"},  // compaction entries only: absolute ref state at range.to
  "checksum": "sha256 of canonical header without this field"
}
```

Ordering: entries carry no sequence number. The sequence is assigned by the index at publication (`last_seq + 1`), so an entry object can be staged before its position is known. Entries are applied in index order only. The `checksum` is the sha256 of the canonical JSON with the checksum field blanked.

## Index

```json
{
  "version": 1,
  "repo": "org/repo",
  "last_seq": 42,
  "frontier": 30,
  "entries": [
    {"seq": 30, "from": 1, "id": "cmp-1-30-ab12cd34ef56", "key": "repos/.../wal/cmp-1-30-....wal", "size": 48213, "kind": "compaction"},
    {"seq": 41, "from": 31, "id": "cmp-31-41-...", "key": "...", "size": 6100, "kind": "compaction"},
    {"seq": 42, "id": "push-9f4d...", "key": "repos/.../wal/push-9f4d....wal", "size": 812}
  ],
  "refs": {"refs/heads/main": "<sha>"},
  "recent_ids": ["last 256 published entry ids, for dedup after compaction"],
  "updated_at": "RFC3339",
  "updated_by": "node-a"
}
```

Each pointer covers `[from, seq]` (`from` omitted for a single push). Pointers tile `[1, last_seq]` without gaps. `frontier` is the highest `seq` covered by a compaction pointer. `size` is the pack size in bytes and drives the geometric merge policy.

### Compaction (geometric, recorded in the log)

The merge rule is the suffix ratio rule (D15). Scanning from the newest pointer, find the rightmost pointer `i` that has at least `MinMerge` (default 4) pointers starting at it and whose pack size is below `ratio` (default 1/3) times the sum of the sizes after it; merge `[i, n)`. Sizes are floored at `MinWeight` (1 byte) when planning: a push that adds no objects (ref move to an existing commit, branch or tag delete) has pack size 0, and `0 < ratio * 0` is false, so without the floor a run of such pointers was never merged and the index grew by one pointer per push (5000 ref-only pushes left 5000 pointers; with the floor they settle at 4). A compaction WAL entry is written whose pack holds `reachable(refs at to) minus reachable(refs at from-1)` and whose `refs_after` is the absolute ref state at `to`. One CAS on the index replaces the merged pointers by one pointer, after checking they are still adjacent and unchanged, and compaction repeats until the rule finds nothing. When it stops, every pointer with `MinMerge` or more pointers behind it holds at least `ratio` times its tail, so the tail grows by `1 + ratio` per pointer going left and the index holds at most `MinMerge + log_{1+ratio}(total bytes / smallest push)` pointers (smallest push read as at least `MinWeight`) for any push size distribution. Measured: 8 to 57 pointers over 20000 pushes for identical, lognormal (sigma 0.3 to 2), bimodal, alternating, growing and shrinking sizes (bound 39 to 98), write amplification 6.0 at lognormal sigma 0.6 (rewritten bytes per pushed byte, `growth_test.go`; 4.8 to 6.7 across the workloads in the exploration run). A full restore replays that many packs. The earlier size tier rule (pointers bucketed by `bitlen(size/4096)/2`, trailing same-tier run of 4) left the index growing linearly with varied sizes: 15263 pointers after 20000 pushes at lognormal sigma 0.3, and 65 of 80 with the real compactor at sigma 1.0 (now 8).

Replica catch-up applies every pointer with `seq > applied_seq`. A compaction pointer that straddles the replica's position is applied in full: its pack only adds objects and its ref state is absolute. If the first needed pointer starts beyond `applied_seq + 1`, the replica rebuilds from scratch.

### Garbage collection

`Collect` deletes entries and packs the index does not reference. Soundness rests on four rules, all enforced in code:

1. Attempt keys are write-once, so a key's content and stamp never change. "Older than retention" is a stable verdict and no delete can race a rewrite (the race fixed here: a stale expired verdict deleted a key that a retry had just rewritten, leaving the index pointing at nothing).
2. Publish deadline: `index.Publish*` rejects an entry whose `created_at` (set at the start of staging) is older than `MaxStageAge` (default 5 minutes) with `ErrStageExpired`; the caller stages it again as a new attempt. The check runs on every CAS attempt, right before the CAS is sent.
3. `Collect` rejects a retention below `MinRetention` (default 15 minutes, 3 times the deadline) with `ErrRetentionTooShort`. `Compactor.Unsafe` bypasses this for tests only.
4. A pack is deleted only with the entry that names it, or when no entry names it and its own key stamp is past retention (a client that died between pack and entry upload; these used to leak forever). Legacy keys keep the old content hash sharing, so an entry's pack is kept while any retained entry names it, and legacy entries are re-read right before deletion (narrowing, not closing, the old race).

A conforming publisher stops `MaxStageAge` after staging, `Collect` deletes only objects older than at least three times that, so an object `Collect` may delete can no longer be published. The residual assumptions are bounded clock skew between clients and collectors and a CAS round trip bounded by the margin (`MinRetention - MaxStageAge`). Clock skew is the one assumption the deadline cannot cover alone: the publisher measures its deadline on its own clock, `Collect` measures retention on the collector's, so a publisher more than `MinRetention - MaxStageAge` (10 minutes with the defaults) behind a collector can pass its own age check after its staged entry and pack were deleted, and would publish a pointer to missing objects. The defense is `index.Options.VerifyStaged`, which `refs.Manager` now enables by default (opt out with `Manager.NoVerifyStaged`): right before the CAS the publisher confirms that the entry and its pack still exist (one LIST per distinct key, all keys of a batch issued concurrently so a batch adds one round trip of latency, cached across CAS retries of one call) and otherwise returns `ErrStagedMissing`. Compaction merges run the same check on their entry and pack before their CAS. Measured per push (`TestVerifyStagedPerPushCost`): a push with a pack costs 1 GET + 2 PUT + 1 PUTIF per push either way, and verification adds 2 LIST calls (1 for a ref-only push, whose entry has no pack); opt-out adds none. A group committed batch of N entries adds 2N LISTs at the latency of one. The check is not atomic with the CAS, so the skew hole is narrowed to the LIST-to-CAS window (one round trip) rather than closed; a server-side time source for `Collect` (S3 `LastModified`, filesystem mtime) would remove the assumption and is not implemented because it needs an optional interface on `internal/storage`. `refs.Manager.Commit` stages again once, under a fresh attempt key, when it sees `ErrStageExpired` (a batch stalled past the deadline) or `ErrStagedMissing`; the pack is still in memory, and a second failure is returned to the caller. The opt-out is meant for stores where LIST is expensive and clocks are disciplined; verification also protects against deletion by a bucket lifecycle rule or an operator. The model (`docs/formal-verification.md`) checks the rules 1, 2 and 4 together.

`refs` is the authoritative ref state at `last_seq`, stored in the index so CAS validation of `old` values needs no replay. Publication is `PutIf(index.json, new, etag)`.

## Publish algorithm

1. Upload pack (attempt key).
2. Upload WAL entry (attempt key; its `created_at` starts the publish deadline).
3. Read index + ETag.
4. Reject entries older than `MaxStageAge` (restage). Check each `ref_update.old` against `index.refs`. Mismatch: reject push (stale old). Match: build new index with `seq = last_seq+1`.
5. `PutIf` with the ETag. On precondition failure go to 3 (bounded retries, jittered backoff).
6. Ack client only after step 5 succeeds. Then apply locally and gossip.

Recovery: crash before 5 leaves unpublished garbage. Crash after 5 and before ack: a caller that retries with the same entry `id` (as `refs.Manager` and `index.Publish` callers can) gets a `Duplicate` result, because step 3 finds the id in the index (or in `recent_ids` after compaction, with sequence 0) and returns success without re-applying. A Git client cannot supply an id: `node.Push` generates a fresh `push-<random>` id per request, so a client retry after a lost acknowledgement is recognized only by `alreadyApplied` in `node.Push`, which accepts the retry when the conflicting ref already holds the value the push wanted. That path is not covered by a dedicated test yet.

## Replica state

Local file `<repo>.state.json`: `{applied_seq, etag}`. Catch-up: conditional GET index with `etag`; on 200 apply entries with `seq > applied_seq` in order.

## Gossip datagram (UDP, big endian)

```
0   2  magic "DG"
2   1  version (1)
3   1  type (1 = update)
4   8  seq
12  2  repo_len, 2 node_len, 2 etag_len
... repo, node, etag bytes
```

Receivers must treat it as an untrusted hint: dedupe by `(repo, seq)`, then verify against the object store.
