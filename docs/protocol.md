# Protocol and storage formats (independent design)

## Object store layout

```
repos/<repo>/index.json                 CAS-published index (the only mutable key)
repos/<repo>/wal/<id>.wal               immutable WAL entry (JSON header + pack reference)
repos/<repo>/packs/<sha256>.pack        immutable packfile data
nodes/<node>.json                       optional node registration (advisory)
```

Every key except `index.json` is write-once. Keys derive from content or from a client supplied idempotency id, so retries are safe.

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

Pointers are bucketed into tiers by pack size (`tier = bitlen(size / base) / 2`, so each tier is 4x larger). When the trailing run of adjacent pointers in the same tier reaches `MinMerge` (default 4), they are merged: a compaction WAL entry is written whose pack holds `reachable(refs at to) minus reachable(refs at from-1)` and whose `refs_after` is the absolute ref state at `to`. One CAS on the index replaces the merged pointers by one pointer, after checking they are still adjacent and unchanged. The merged pointer may itself fill a tier and trigger a cascade. A full restore replays O(log n) pointers.

Replica catch-up applies every pointer with `seq > applied_seq`. A compaction pointer that straddles the replica's position is applied in full: its pack only adds objects and its ref state is absolute. If the first needed pointer starts beyond `applied_seq + 1`, the replica rebuilds from scratch.

Garbage collection deletes entries and packs not referenced by the index only after a retention window (`Collect`).

`refs` is the authoritative ref state at `last_seq`, stored in the index so CAS validation of `old` values needs no replay. Publication is `PutIf(index.json, new, etag)`.

## Publish algorithm

1. Upload pack (idempotent key).
2. Upload WAL entry (idempotent key).
3. Read index + ETag.
4. Check each `ref_update.old` against `index.refs`. Mismatch: reject push (stale old). Match: build new index with `seq = last_seq+1`.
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
