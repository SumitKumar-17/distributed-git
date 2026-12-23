# Architecture

```
Git clients
    |  smart HTTP
    v
Gateway  (cmd/gateway)          stateless, routes by rendezvous hash, proxies to node
    |
    v
Storage node (cmd/storage-node)
    |-- Repository coordinator: per-repo lock, local bare repo
    |-- WAL manager             upload pack + entry
    |-- Ref transaction mgr     CAS publish on index
    |-- Replication manager     gossip + catch-up
    |-- Compaction manager      primary only
    v
Object store (S3 / MinIO / filesystem)
    index.json | wal/ | packs/ | snapshots/
    ^
    |  Coordinator (cmd/coordinator): node registry, health, placement view
```

## Components

- **Gateway**: speaks Git smart HTTP, picks a node by rendezvous hash over healthy nodes, falls over to the next rank. Holds no state.
- **Storage node**: owns disposable bare repos on local disk. Runs `git receive-pack`/`upload-pack`. Before serving a read it verifies freshness; after a push it publishes.
- **Object store**: the durable source of truth. Only `index.json` is mutable, via CAS.
- **Coordinator**: tracks node heartbeats and exposes the healthy set. Placement is a pure function of that set, so the coordinator is not on the correctness path.

## Data flows

Push: receive-pack into a quarantine, extract pack, upload pack and entry, CAS publish, update local refs, gossip, ack.
Fetch: conditional GET of index, catch up if needed, run upload-pack locally.
Recovery: read index, fetch snapshot, replay entries, verify refs equal `index.refs`, serve.
Compaction: materialize, repack to one pack, upload snapshot, CAS index to advance snapshot, GC old entries later.

See `design-decisions.md` for rationale and `protocol.md` for formats.

## Guarantees (target)

- Acknowledged pushes are durable in object storage and linearized per repo by the index CAS.
- Reads are served only after freshness verification against the index.
- Any node can be deleted and rebuilt from the object store alone.
- Gossip loss affects latency, never correctness.

Non-goals: multi-repo transactions, auth/ACLs beyond a bearer token, hosting UI.
