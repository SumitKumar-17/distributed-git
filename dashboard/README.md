# Halyard research site and dashboard

A Next.js (App Router), TypeScript and Tailwind CSS site for the Halyard research project. It is both a publication (architecture explainers, documentation) and a live console for the demo stack.

Pinned versions: Next 16.5.3, React 19.3.1, TypeScript 5.9.3, Tailwind CSS 4.3.5, react-markdown 10.1.0, remark-gfm 4.0.1, rehype-highlight 7.0.2. Fonts (Newsreader, IBM Plex Sans, IBM Plex Mono) are bundled through `@fontsource` packages, so the site makes no external requests.

## Run

```
cd dashboard
npm install
npm run dev          # http://localhost:3000
npm run build && npm run start
npm run typecheck
```

Node 24 was used for development.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `HALYARD_COORDINATOR` | `http://localhost:7000` | Coordinator base URL. All `/api/*` routes proxy to it. |
| `HALYARD_GATEWAY` | `http://localhost:8000` | Gateway, only for the recent routing decisions on the dashboard. |
| `HALYARD_NODE_ADDRS` | demo stack ports | Optional `n1=http://localhost:18081,n2=...`. Nodes register container addresses such as `http://n1:8080`, which a host process cannot reach. For names `n1`, `n2`, ... the server tries `localhost:18081`, `18082`, ... (the ports in `docker-compose.yml`) before the registered address. |
| `HALYARD_RESULTS_DIR` | `../benchmarks/results` | Directory of benchmark result JSON. |
| `HALYARD_REPO_URL` | origin remote of the checkout | Base URL used to link repository paths in the docs. |
| `HALYARD_ADMIN_TOKEN` | unset | Optional. Sent as `Authorization: Bearer` by the server-side proxy routes to coordinator, node and gateway admin endpoints. Never exposed to the browser. |

## Pages

| Route | What it is | Data |
|---|---|---|
| `/` | Summary of the idea and guarantees, with the push flow embedded | static |
| `/architecture` | Thirteen step-through figures: DAG walk and pack layout, three-phase commit, Spokes latency model, complete system, push, WAL publication, CAS conflict, replication (with a gossip drop toggle), fetch freshness, fleet cache, geometric compaction, recovery | static, tied to `docs/` |
| `/dashboard` | Nodes, repositories, replica lag, compaction, store counts, gateway log | live: `/api/overview`, `/api/nodes`, gateway `/gateway/status` |
| `/wal` | One repository's index as a staircase of pointers, the compaction frontier and per-replica progress | live: node `GET /admin/repos/{repo}/index` |
| `/failures` | Kill, restart, wipe, gossip drop and delay, rebuild, with the system response re-polled every second | live, acts on the demo stack |
| `/benchmarks` | Run card, workload and scenario charts, comparison tables, scaling panel | `benchmarks/results/*.json` |
| `/docs`, `/docs/...` | `docs/*.md` and `docs/blog/*.md` rendered with tables, highlighted code, callouts, footnotes and repository links | `../docs`, read per request |

## No fabricated numbers

- Live pages show data returned by the coordinator or an offline state with the command to start the stack. There is no sample data and no fallback.
- The Spokes latency figure is an explicit analytic model and says so beside the chart.
- Benchmark charts draw exactly what a result file contains. Simulated systems are marked. If hardware metadata is missing the run card says so.
- The optional reference overlay on the scaling chart draws the article's published curves as approximate readings recorded in `docs/research-notes.md` section 9.2. It is labelled as the article's, not ours.

## Backend contract notes

The site is built against `docs/admin-api.md`. Where the running services differ slightly, the code accepts both shapes and documents it:

- `/api/overview` nodes may carry status fields at top level (contract) or nested under `status` (current coordinator).
- A node's `GET /admin/repos/{repo}/index` may answer `{"etag", "index": {...}}` or a flat index.
- Repositories with a slash in the name are requested raw first, then percent-encoded.
- Index entries are pointers: a pointer with `from` covers `[from, seq]`. Pointers must tile `[1, last_seq]`; the WAL page reports a violation.

## Layout

```
app/            routes, route handlers (api/*, docs-asset)
components/     DiagramPlayer, StepFigure and the custom figures, explorers, markdown renderer
lib/            scenes (diagram data), docs and benchmark readers, coordinator proxy helpers
```

Diagram scenes live in `lib/scenes.ts` and `lib/scenes-article.ts`. Each step carries a `ref` naming the document section it illustrates, so changing the protocol means updating the scene in the same commit as the doc.

## Safety

The fault routes proxy an unauthenticated test API. Run this site only against a local demo stack.
