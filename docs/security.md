# Security

Halyard is a research system. This page says what the implementation protects, what it does not, and how to configure it. The code is `internal/auth` (policy and middleware), `internal/gateway` (limits), and the wiring in `cmd/*`. Tests: `internal/auth`, `internal/gateway`, `tests/security` (real git clients, directly and through the gateway).

## Threat model

Assumed attacker: anyone who can open a TCP connection to the gateway, a storage node or the coordinator, without credentials, or with a low-privilege token (read-only, or scoped to one repository prefix).

In scope:

- Unauthenticated or under-privileged reads and pushes.
- Unauthenticated use of the admin, fault-injection and rebuild endpoints (they can kill nodes and wipe disks by design).
- Resource exhaustion through request bodies (including gzip bombs), too many concurrent requests and slow clients, at the gateway and at nodes.
- Token leakage through logs and error messages.

Out of scope, not provided:

- **TLS.** Nothing here speaks TLS. Tokens travel in clear text unless you terminate TLS in front (reverse proxy, load balancer, service mesh) and keep the plain ports unreachable from outside. Never expose the ports without TLS on an untrusted network.
- **Object store and gossip.** The S3 credentials (`DGIT_S3_*`) are full access to all data. The UDP gossip channel is unauthenticated and unencrypted; it is only a hint (see `guarantees.md` G5) but a hostile peer on the network can send false hints, causing wasted work. Keep both on a private network.
- Per-user identity, audit logging, token revocation without restart, rate limiting of failed logins, protection of one tenant's repositories from a malicious admin, ref-level permissions (protected branches), and any defence against a malicious Git object (the nodes run the upstream `git` binary on untrusted packs).
- Confidentiality of repository names and cluster topology: with authentication on, the node, peer and placement lists need the admin role (or the service token) like `/api/overview`, but any admin can see everything. Only `/healthz` is open.

## Authentication and roles

Static tokens, configured per process through the environment. There is no login endpoint and no token database.

| Variable | Meaning |
|---|---|
| `DGIT_AUTH_TOKENS` | `token:role[:repo-prefix],...` Roles: `read`, `write`, `admin`. Tokens may not contain `:` or `,`. Startup fails (every binary exits) on an empty or `/` prefix field (`tok:write:`), an admin token with a prefix (admin is global), a duplicate token, or `DGIT_SERVICE_TOKEN` equal to a listed token. |
| `DGIT_SERVICE_TOKEN` | The credential this process presents to other Halyard services, and also accepted by it as an admin token. Setting it alone enables authentication. |
| `DGIT_ADMIN_ENABLED` | `1` serves the admin and fault endpoints when no tokens are configured. Ignored when tokens are configured (the admin role governs them then). |
| `DGIT_METRICS_TOKEN` | If set, `/metrics` requires this token (or any admin token). |

Roles imply the ones below them: `admin` > `write` > `read`.

| Request | Needs |
|---|---|
| `GET info/refs?service=git-upload-pack`, `POST git-upload-pack` (fetch, clone) | `read` |
| `GET info/refs?service=git-receive-pack`, `POST git-receive-pack` (push) | `write` |
| node `/admin/*`, coordinator `/api/fault/*`, `/api/rebuild/*`, `/api/heartbeat`, `/api/overview`, `/api/nodes`, `/api/peers`, `/api/placement`, gateway `/gateway/status`, and any unrecognised path | `admin` (the service token is an admin token) |
| `/healthz` | nothing |
| `/metrics` | nothing, unless `DGIT_METRICS_TOKEN` is set |

Reserved prefixes are matched before anything else: a path starting with `/admin/`, `/api/`, `/gateway/`, `/metrics/` or `/healthz/` is never a Git path, even if it contains `.git/` later (`/api/rebuild/n1/x.git/y` is an admin request, not a read of repository `x`). Paths are cleaned (`//`, `/./`, `/../`) before classification. `auth.ReservedRepo(name)` reports repository names that would collide (first segment `admin`, `api`, `gateway`, `metrics` or `healthz`, any case); nodes should refuse to create them (`node.ValidRepo`).

A repository prefix restricts a token to Git paths under it: `acme/` or `acme` both mean `acme/...` (a bare `acme` does not match `acmecorp/...`). Matching is case-insensitive, so `Acme/` also covers `acme/x` and two tenants whose names differ only by case cannot be separated (they would also alias on a case-insensitive filesystem). Prefixes do not apply to the admin APIs, so an admin token with a prefix is rejected at startup.

Responses: no or invalid credentials give 401, with `WWW-Authenticate: Basic` on Git paths (so git clients retry with credentials) and `Bearer` elsewhere; a valid token without the needed role or prefix gives 403.

### How git sends the token

Git clients present the token as the HTTP Basic password; the user name is ignored (a token sent as the user name with an empty password is also accepted):

```bash
git clone http://x:TOKEN@gateway:8000/acme/app.git     # URL form
git config credential.helper store                      # or any credential helper
git -c http.extraHeader="Authorization: Bearer TOKEN" push origin main
```

URL credentials end up in `.git/config` and shell history; prefer a credential helper.

### Service to service

- Nodes heartbeat to the coordinator and read its node and peer lists with `DGIT_SERVICE_TOKEN` as a Bearer token. The coordinator needs the same token to call node `/admin/status` for the overview and to proxy fault and rebuild calls (without it, and only when authentication is on, the admin caller's own `Authorization` header is forwarded, and only to nodes in the registry). The gateway polls the coordinator with it as well.
- With authentication on, only an admin or the service token can register a node (heartbeat), so every node in the registry is trusted with the credentials forwarded to it. Heartbeats also must carry a plain node name and an `http(s)` address.
- The gateway enforces the policy itself, then (authentication on) passes the client's `Authorization` header to the node unchanged; nodes enforce again. The gateway never substitutes its own credential for a client's, so it cannot be used to escalate. With authentication off the gateway and coordinator forward no `Authorization` header at all.
- Risk with authentication off: the heartbeat is open, so anyone who can reach the coordinator can register a node and receive routed Git traffic, including repository contents pushed through the gateway. Open mode is for trusted test networks only.
- Simplest deployment: give every process the same `DGIT_AUTH_TOKENS` and the same `DGIT_SERVICE_TOKEN` (an admin token).

### Website and dashboard

The dashboard reads `HALYARD_ADMIN_TOKEN` and sends it as `Authorization: Bearer <value>` on every request to the coordinator and to the node admin endpoints. It must be one of the admin tokens in `DGIT_AUTH_TOKENS` (in `docker-compose.yml` it is the same variable that sets `DGIT_SERVICE_TOKEN`). With authentication off and `DGIT_ADMIN_ENABLED` unset, the admin endpoints answer 403 and the failure simulator cannot work.

## Default behaviour and the startup warning

With no `DGIT_AUTH_TOKENS` and no `DGIT_SERVICE_TOKEN`, authentication is disabled: every Git request is served to anyone. The admin and fault endpoints are not served (403) unless `DGIT_ADMIN_ENABLED=1`. Every binary logs a `SECURITY WARNING` at startup saying which of the two states it is in. Use the open mode only for tests and local development; library users and tests that call `Node.Handler()` or `Coordinator.Handler()` get the open policy with the admin API enabled.

The demo (`docker-compose.yml`, `scripts/demo.sh`) enables authentication with **public example tokens** (`demo-read-token-CHANGE-ME` and so on) that appear in this repository. They exist so the demo works out of the box. Change them (`HALYARD_READ_TOKEN`, `HALYARD_WRITE_TOKEN`, `HALYARD_ADMIN_TOKEN`) for anything that is not a throwaway local run. The compose file also binds the coordinator and node admin ports to loopback only.

## Token handling

- Compared in constant time: the presented token and every configured token are hashed with SHA-256 and compared with `subtle.ConstantTimeCompare`, visiting all entries with no early exit. This hides which token matched and how long a prefix agreed.
- Never logged. Error messages and startup logs report counts only. Do not enable request logging in a proxy in front without stripping `Authorization`.
- Tokens are read once at startup. Rotating means changing the environment and restarting; running several tokens side by side during a rotation is supported. Use long random values (32 or more random characters); a startup warning fires for tokens shorter than 16.
- There is no brute-force throttling. Use long tokens and rate limit at the proxy.
- CORS: no service sends `Access-Control-Allow-Origin`. The dashboard calls the coordinator from server-side route handlers, so browsers never need cross-origin access. In open mode with `DGIT_ADMIN_ENABLED=1` a page in a browser on the same network can still send simple cross-origin POSTs to the unauthenticated fault API (the response is unreadable, the action happens), another reason that mode is for tests only.
- The coordinator builds node URLs with every path segment escaped and refuses empty, `.` and `..` segments, so a `?`, `#` or `%` in a repository or action value cannot alter the query or path of a proxied call.

## Limits and abuse controls

Gateway (flags on `cmd/gateway`, defaults in `gateway.DefaultLimits`):

| Flag | Default | Effect |
|---|---|---|
| `--max-body` | 1 GiB | Request body cap by wire bytes; larger gives 413 (checked from `Content-Length` before reading, or while reading when chunked). The default equals the node push limit (which counts decompressed bytes, so the node can still refuse a smaller compressed body). |
| `--spool-mem` | 1 MiB | Body bytes held in memory; beyond that the body spools to a temporary file in `--spool-dir`. |
| `--max-inflight` | 512 | Concurrent requests; beyond that 503 with `Retry-After: 1`. `/healthz` is exempt. |
| `--body-timeout` | 5m | Time a client may take to send its body (408). |
| `--upstream-timeout` | 2m | Wait for a node's response headers per attempt; on expiry the gateway fails over. |
| `--request-timeout` | 15m | Whole upstream phase including streaming a clone. |

The listener also uses a 10 s header read timeout and a 2 min idle timeout. Authentication runs before any body is read or any slot taken, so anonymous floods cost one header parse each.

**Buffering trade-off.** `GET` requests, ref advertisements and empty bodies are never buffered. A `POST` is read completely before the first node sees it, because failover must be able to replay the exact bytes to the next node and a stream cannot be rewound. Small bodies (fetch negotiation) stay in memory; large pushes spool to disk, so memory use is bounded by `--spool-mem` times concurrent requests, and disk use by `--max-body` times concurrent pushes. The cost is latency: a push is not forwarded until fully received, so a client with a slow uplink holds a slot for the transfer time. The alternative (stream the first attempt, no failover for that request) would be cheaper but a node dying mid-push would then fail the push instead of retrying elsewhere. Retried pushes stay safe because publication is idempotent (`guarantees.md` G3). Spool files are deleted when the request ends; a gateway killed with `SIGKILL` can leave files in `--spool-dir`. The gateway removes `halyard-spool-*` files older than one hour (or the request plus body timeouts, if longer) on its first request after start, so a running sibling gateway sharing the directory is not disturbed. Worst-case spool disk is `--max-body` times `--max-inflight`; lower `--max-body` if that is too much.

Nodes: pushes are capped by `Config.MaxPushBytes` (1 GiB default) and upload-pack requests by 64 MiB, in both cases measured after decompression as well, so a small gzip body cannot expand without bound (413). A node still buffers an accepted push in memory (see `guarantees.md`), so the node limit is also its per-push memory ceiling; lower it when memory is tight and keep the gateway `--max-body` at or below it.

Not limited: number of repositories, request rate per client, total clone bandwidth, work done by `git` on a hostile pack within the size limits.

## Reporting

This is a study project with no security support. Do not run it with data you cannot lose or expose.
