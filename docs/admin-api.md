# Process contracts: flags, env and admin API

Frozen interface so docker, benchmarks and the dashboard can be built in parallel with the Go services.

## Environment (all binaries)

| Var | Meaning |
|---|---|
| `DGIT_STORE` | `fs:/path`, `mem` (tests only) or `s3` |
| `DGIT_S3_ENDPOINT` | e.g. `http://minio:9000` |
| `DGIT_S3_BUCKET`, `DGIT_S3_REGION`, `DGIT_S3_ACCESS_KEY`, `DGIT_S3_SECRET_KEY` | S3 settings (path style addressing) |
| `DGIT_COORDINATOR` | base URL of the coordinator, e.g. `http://coordinator:7000` |

## Binaries

- `storage-node --name n1 --listen :8080 --advertise http://n1:8080 --gossip :9090 --gossip-advertise n1:9090 --data /data` : HTTP serves git smart protocol, `/healthz`, `/metrics`, `/admin/*`. Registers with the coordinator by heartbeat every 1s.
- `coordinator --listen :7000 --ttl 3s` : node registry and aggregated API.
- `gateway --listen :8000` : stateless; routes `/{org}/{repo}.git/...` to healthy nodes by rendezvous rank with failover.

## Node admin API (JSON, unauthenticated, test environments only)

- `GET /admin/status` -> `{"name","disabled","repos":[{"repo","applied_seq","etag"}],"stats":{pushes,push_conflicts,push_errors,fetches,syncs,sync_fresh,rebuilds,hints_acted,anti_entropy_runs,lag_last_ns,lag_max_ns,lag_avg_ns},"gossip":{sent,received,dropped,duplicates,stale,malformed,drop_rate,delay_ms}}`
- `GET /admin/repos/{repo}/index` -> the repository's `index.json` exactly as stored (see `protocol.md`), plus `"etag"`.
- `POST /admin/fault/kill` disable the node (all git traffic returns 503, heartbeats stop).
- `POST /admin/fault/restart` re-enable it.
- `POST /admin/fault/wipe` delete all local repos (disk loss).
- `POST /admin/fault/gossip?drop=0.5&delay_ms=100` set UDP fault parameters.
- `POST /admin/rebuild/{repo}` delete the local copy and rematerialize from object storage; returns `{"entries","millis"}`.

## Coordinator API

- `GET /api/nodes` -> `[{"name","http_addr","gossip","last_seen","healthy"}]`
- `GET /api/overview` -> `{"nodes":[...node status each, plus "reachable":bool],"repos":[{"repo","last_seq","frontier_seq","entries","refs","replicas":[{"node","applied_seq","lag_seq"}]}],"store":{"objects","bytes"}}`
- `GET /api/placement?repo=org/repo&n=3` -> ranked healthy nodes.
- `POST /api/fault/{node}/{action}` proxies to that node's admin fault API (same actions and query string).

## Gateway

- Same git smart HTTP surface as a node. `GET /gateway/status` -> recent routing decisions and failovers.
- `POST /api/repos/{repo}/seed?commits=N` (coordinator) creates a demo repo with N commits through the gateway for the demo UI.

## Benchmark results

JSON files in `benchmarks/results/*.json`, schema in `benchmarks/README.md`. Dashboard reads them from disk (build time) or from a path set in `HALYARD_RESULTS_DIR`.
