# Protocol and storage formats (independent design)

## Object store layout

```
repos/<repo>/index.json                 CAS-published index (the only mutable key)
repos/<repo>/wal/<id>.wal               immutable WAL entry (JSON header + pack reference)
repos/<repo>/packs/<sha256>.pack        immutable packfile data
repos/<repo>/snapshots/<seq:020d>-<sha256>.snap   compacted snapshot (pack + refs)
nodes/<node>.json                       optional node registration (advisory)
```

Every key except `index.json` is write-once. Keys derive from content or from a client supplied idempotency id, so retries are safe.

## WAL entry

```json
{
  "version": 1,
  "repo": "org/repo",
  "id": "push-uuid-or-idempotency-key",
  "seq": 42,
  "parent_seq": 41,
  "created_at": "RFC3339",
  "node": "node-a",
  "kind": "push | compaction-marker",
  "pack": {"key": "repos/.../packs/<sha>.pack", "sha256": "...", "size": 1234},
  "ref_updates": [{"ref": "refs/heads/main", "old": "<sha>|0000", "new": "<sha>|0000"}],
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
  "snapshot": {"seq": 30, "key": "repos/.../snapshots/...", "sha256": "..."},
  "entries": [{"seq": 31, "id": "...", "key": "repos/.../wal/...", "sha256": "..."}],
  "refs": {"refs/heads/main": "<sha>"},
  "recent_ids": ["last 256 published entry ids, for dedup after compaction"],
  "updated_at": "RFC3339",
  "updated_by": "node-a"
}
```

`refs` is the authoritative ref state at `last_seq`, stored in the index so CAS validation of `old` values needs no replay. Publication is `PutIf(index.json, new, etag)`.

## Publish algorithm

1. Upload pack (idempotent key).
2. Upload WAL entry (idempotent key).
3. Read index + ETag.
4. Check each `ref_update.old` against `index.refs`. Mismatch: reject push (stale old). Match: build new index with `seq = last_seq+1`.
5. `PutIf` with the ETag. On precondition failure go to 3 (bounded retries, jittered backoff).
6. Ack client only after step 5 succeeds. Then apply locally and gossip.

Recovery: crash before 5 leaves unpublished garbage. Crash after 5 and before ack: the client retries with the same `id`; step 4 detects the id already in the index and returns success without re-applying.

## Replica state

Local file `<repo>.state.json`: `{applied_seq, etag, snapshot_seq}`. Catch-up: conditional GET index with `etag`; on 200 apply entries with `seq > applied_seq` in order.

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
