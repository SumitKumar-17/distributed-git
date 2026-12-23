# Observability

Every storage node serves Prometheus text format on `/metrics` and a JSON view on `/admin/status` (contract in `admin-api.md`). All labels carry `node="<name>"`.

| Metric | Type | Meaning |
|---|---|---|
| `dgit_push_duration_seconds` | histogram | End to end push handling: sync, ingest, ref transaction, durable persistence, publication, local apply |
| `dgit_wal_persist_duration_seconds` | histogram | Durable upload of the push's pack and WAL entry (the object store write latency the client waits for) |
| `dgit_index_publish_duration_seconds` | histogram | Publication through the index CAS, including group commit queueing and CAS retries |
| `dgit_sync_duration_seconds` | histogram | Freshness check and catch-up before serving a request; the 304 case is the fast path |
| `dgit_pushes_total`, `dgit_push_conflicts_total`, `dgit_push_errors_total` | counter | Push outcomes |
| `dgit_fetches_total`, `dgit_syncs_total`, `dgit_sync_fresh_total`, `dgit_rebuilds_total` | counter | Read path and recoveries |
| `dgit_index_batches_total`, `dgit_index_batched_entries_total` | counter | Group commit: entries per CAS is the ratio |
| `dgit_hints_acted_total`, `dgit_anti_entropy_runs_total` | counter | Replication paths: gossip accelerated versus periodic repair |
| `dgit_replication_lag_*_nanoseconds` | gauge | Time from index publication to local application, last, max, sum and count |

Structured logs use `log/slog` (JSON from the binaries) with `node`, `repo`, `seq` fields. Interesting log messages: `repository materialized` (rebuild with entry count and duration), `apply failed, rebuilding`, `scrub found corruption, rebuilding`, `removed stale ref locks`, `compacted`.
