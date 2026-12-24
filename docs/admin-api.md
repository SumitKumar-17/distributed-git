# Process contracts: flags, env and admin API

Frozen interface so docker, benchmarks and the dashboard can be built in parallel with the Go services.

## Environment (all binaries)

| Var | Meaning |
|---|---|
| `DGIT_STORE` | `fs:/path`, `mem` (tests only) or `s3` |
| `DGIT_S3_ENDPOINT` | e.g. `http://minio:9000` |
| `DGIT_S3_BUCKET`, `DGIT_S3_REGION`, `DGIT_S3_ACCESS_KEY`, `DGIT_S3_SECRET_KEY` | S3 settings (path style addressing) |
| `DGIT_COORDINATOR` | base URL of the coordinator, e.g. `http://coordinator:7000` |
| `DGIT_AUTH_TOKENS` | `token:role[:repo-prefix],...` with roles `read`, `write`, `admin`. Enables authentication. See `security.md`. |
| `DGIT_SERVICE_TOKEN` | credential for service to service calls (heartbeat, coordinator to node, gateway to coordinator); also accepted as an admin token |
| `DGIT_ADMIN_ENABLED` | `1` serves admin and fault endpoints when no tokens are configured (tests and demos only) |
| `DGIT_METRICS_TOKEN` | if set, `/metrics` requires it (or an admin token) |

## Binaries

- `storage-node --name n1 --listen :8080 --advertise http://n1:8080 --gossip :9090 --gossip-advertise n1:9090 --data /data` : HTTP serves git smart protocol, `/healthz`, `/metrics`, `/admin/*`. Registers with the coordinator by heartbeat every 1s.
- `coordinator --listen :7000 --ttl 3s` : node registry and aggregated API.
- `gateway --listen :8000` : stateless; routes `/{org}/{repo}.git/...` to healthy nodes by rendezvous rank with failover.

## Authentication

Every admin endpoint below needs `Authorization: Bearer <admin token>` (HTTP Basic with the token as password also works). Without configured tokens the endpoints answer 403 unless `DGIT_ADMIN_ENABLED=1`; with tokens, a missing or bad token is 401 and a non-admin token is 403. The dashboard reads `HALYARD_ADMIN_TOKEN` and sends it as that Bearer header to the coordinator and node endpoints. Git requests need `read` (fetch) or `write` (push). Details, role matrix and limits are in `security.md`.

## Node admin API (JSON, admin role)

- `GET /admin/status` -> `{"name","disabled","repos":[{"repo","applied_seq","etag"}],"stats":{pushes,push_conflicts,push_errors,fetches,syncs,sync_fresh,rebuilds,hints_acted,anti_entropy_runs,lag_last_ns,lag_max_ns,lag_avg_ns},"gossip":{sent,received,dropped,duplicates,stale,malformed,drop_rate,delay_ms}}`
- `GET /admin/repos/{repo}/index` -> the repository's `index.json` exactly as stored (see `protocol.md`), plus `"etag"`.
- `POST /admin/fault/kill` disable the node (all git traffic returns 503, heartbeats stop).
- `POST /admin/fault/restart` re-enable it.
- `POST /admin/fault/wipe` delete all local repos (disk loss).
- `POST /admin/fault/gossip?drop=0.5&delay_ms=100` set UDP fault parameters.
- `POST /admin/rebuild/{repo}` delete the local copy and rematerialize from object storage; returns `{"entries","millis"}`.

## Coordinator API

`/api/heartbeat`, `/api/overview`, `/api/fault/*` and `/api/rebuild/*` need the admin role when tokens are configured; `/healthz`, `/api/nodes`, `/api/peers` and `/api/placement` are open.

- `GET /api/nodes` -> `[{"name","http_addr","gossip","last_seen","healthy"}]`
- `GET /api/overview` -> `{"nodes":[...node status each, plus "reachable":bool],"repos":[{"repo","last_seq","frontier_seq","entries","refs","replicas":[{"node","held","applied_seq","lag_seq","reachable","healthy"}]}],"store":{"objects","bytes","bytes_truncated"}}`
  - `replicas` lists every registered node (healthy or not) for every repo. `held` is false when the node has no local copy; then `applied_seq` is 0 and `lag_seq` is `null`. `reachable` is whether the node answered `/admin/status`; `healthy` is the registry heartbeat state.
  - Node status (including `lag_last_ns` and `lag_avg_ns` under `stats`) is passed through unchanged.
  - `store.bytes` is the total size of objects under `repos/`, computed in the background (HEAD or stat when the store supports `storage.Sizer`, else a read), cached for 30 s, and capped at 5000 objects. `bytes_truncated` is true when the cap, a timeout, or a still-running first computation made it a lower bound. The request never waits more than about 1.5 s for it.
- `GET /api/placement?repo=org/repo&n=3` -> ranked healthy nodes.
- `POST /api/fault/{node}/{action}` proxies to that node's admin fault API (same actions and query string). The coordinator authenticates to the node with `DGIT_SERVICE_TOKEN`, or forwards the caller's `Authorization` header when that is unset.

## Gateway

- Same git smart HTTP surface as a node, with the same authentication; the client's `Authorization` header is passed to the node. `GET /gateway/status` (admin) -> recent routing decisions and failovers, plus `inflight` and `rejected_overload`. Limits: `--max-body` (413), `--max-inflight` (503 with `Retry-After`), `--body-timeout`, `--upstream-timeout`, `--request-timeout`, `--spool-mem`, `--spool-dir`; see `security.md`.
- `POST /api/repos/{repo}/seed?commits=N` (coordinator) creates a demo repo with N commits through the gateway for the demo UI.

## Benchmark results

JSON files in `benchmarks/results/*.json`, schema in `benchmarks/README.md`. Dashboard reads them from disk (build time) or from a path set in `HALYARD_RESULTS_DIR`.
