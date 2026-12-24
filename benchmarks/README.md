# Halyard benchmarks

A reproducible benchmark suite that runs real `git` clients against three systems and writes machine readable JSON plus SVG charts. Every number in `results/` and in the charts comes from a run of this program on the machine recorded inside the result file. Nothing is typed in by hand.

Interpretation, headline numbers and limitations are in [`docs/benchmarks.md`](../docs/benchmarks.md). This file is the reference for running the suite and reading the JSON.

## Systems under test

All three speak Git smart HTTP and are driven by the same `git` binary with the same client configuration (protocol v0, no auto gc, no user or system config, `http.postBuffer` raised so large pushes are not chunked).

| id | What it is |
|---|---|
| `baseline` | One bare repo served straight by `git upload-pack` and `git receive-pack --stateless-rpc` behind a small HTTP server. No WAL, no replication. |
| `sync-replica` | Our own minimal Spokes style design: 3 local bare repos. A push is applied to all replicas in parallel and acknowledged only when all (`-quorum all`, default) or a majority (`-quorum majority`) applied it. Pushes to one repository are serialized so replicas apply them in the same order. Reads are served by replica 0 (or `/r<i>/` in the scaling study). This is a model of the design, not GitHub's Spokes. |
| `halyard` | `internal/node` with the WAL, index CAS and materializer on `storage.NewFS` in a temp directory. Wrapped by a counting `Store` (bytes and calls) and `storage.Faulty` (latency injection). |

Variants whose id contains `sim` include **simulated latency**:

- `sync-replica-sim<N>ms`: `N` ms one-way sleep before and after the operation on each remote replica (replica 0 is local).
- `halyard-sim<N>ms`: `N` ms injected on every object store operation via `storage.Faulty` `Rule.Delay`.
- `halyard-minio`: only when `DGIT_S3_ENDPOINT` is set and reachable. This is a real S3 compatible store, not simulated.

Simulated numbers model a network or an object store. They are never measurements of one.

## Workloads

Defined in `cmd/bench/workloads.go`; sizes depend on `-profile quick|full` and are recorded in the result under `workloads[].params`. All content is generated from `-seed` (PCG streams derived per workload and repetition) and commits use fixed timestamps, so the source repositories are byte identical between runs.

| name | What is measured |
|---|---|
| `small-repo` | 1 commit, 50 files of 1 KiB |
| `medium-repo` | 1 commit of many 4 KiB text files |
| `large-repo` | 1 commit of many 8 KiB text files |
| `large-binary` | few large incompressible files |
| `many-small-commits` | N one-file commits pushed one by one (per push latency) |
| `concurrent-branches` | K clients push to K different branches of one repo at once |
| `concurrent-clone` | K simultaneous bare clones of the medium repo |

Per repetition every workload does: initial push (timed), single bare clone (timed, bytes of the clone give throughput), then F rounds of "push one small commit (timed), fetch it into the clone (timed)".

## Scenarios (halyard focused)

| key in JSON | What |
|---|---|
| `scenarios.wal_persistence` | `wal.Stage` (pack and entry upload) and `index.Publish` (index read plus CAS) timed separately at the storage layer, random payloads of three sizes, with and without simulated store latency |
| `scenarios.replication_lag` | 3 gossip enabled nodes on one store: time from push ack at n1 to n2 and n3 having applied it. Also an anti-entropy only variant (no gossip) |
| `scenarios.recovery` | delete the node's local repo, rebuild from object storage alone (`Replica.Rebuild`), for several history lengths. Sync-replica comparison: re-clone from a surviving replica |
| `scenarios.compaction` | `compaction.Compactor.Compact` duration (suffix ratio merge rule, defaults `MinMerge` 4, `Ratio` 1/3), merges, merged pack bytes, `compact_skipped`, and restore time before and after compaction |
| `scaling` (separate run) | the replica scaling study, see below |

Object storage bandwidth is `runs[].reps[].object_store` (bytes up and down, call counts, CAS conflicts). Local disk I/O is in `resources`. Memory is `resources.peak_rss_mb` and `peak_heap_mb`.

## Replica scaling study

`make bench-scaling-quick` / `make bench-scaling` run `-experiment scaling` and write `scaling-<profile>-<timestamp>.json` and `charts/scaling-replicas.svg` (two panels: clones per minute and pushes per minute versus replicas).

- Replica counts default to 1,2,4 (quick) and 1,2,3,4,6,8 (full), far below fleet sizes, because everything shares one 4 core host. The result records host CPU utilisation during each window (`cpu_util_clone_pct`, `cpu_util_push_pct`). Expect saturation, which flattens or reverses curves for reasons unrelated to the architecture.
- Series: `halyard-sim-put<low>ms` and `halyard-sim-put<high>ms` (Faulty delay on `put` and `putif` only, SIMULATED), `halyard-minio` (real, only if `DGIT_S3_ENDPOINT`), `sync-replica`, optional `sync-replica-sim<N>ms`.
- Each point builds a fresh cluster, seeds a small repo, makes every node hold it, then runs a clone phase and a push phase, each with a discarded warmup period followed by a measured window. Throughput counts operations that completed inside the window. Clone clients are spread round robin over the replicas; push clients push pre-built commit chains (built with `git fast-import`) to their own branches through round robin nodes, so the window contains only pushes.
- A push is acknowledged after the index CAS, i.e. durable and linearizable. `cas_conflicts_per_push` is the number of rejected CAS attempts per push, each of which forces a retry in `index.Publish`.

## Group commit ablation (D6)

`make bench-groupcommit-quick` / `make bench-groupcommit` run `-experiment groupcommit` and write `groupcommit-<profile>-<timestamp>.json` plus `charts/groupcommit-*.svg`. N real git clients push pre-built commits to N different branches of one repo through one halyard node, with `refs.Manager.NoBatch` false (group commit on) versus true (off), under SIMULATED low and high latency on `put` and `putif` (`-scale-put-low`, `-scale-put-high`). Writer counts default to 1,4,16 (quick) and 1,4,16,64 (full). Reported per point: `pushes_per_s`, `push_p50_ms`/`p95`/`p99`, `putif_calls` and `putif_per_push` (CAS calls counted at the Store wrapper), `cas_conflicts` and `cas_conflicts_per_push` (rejected CAS, each is a retry), `index_batches`, `batched_entries`, `avg_batch_size`, `cpu_util_pct`, `push_failures`, `pushes_killed_at_deadline`. Result field `group_commit.series[].points[]` (`writers`, `summary`, `reps`, `skipped`).

Why it needs bounds: a full grid is 4 series x writer counts x (1 warmup + reps) points, and every point builds a node, copies one client repo per writer and pre-builds a commit chain per writer. With 64 clients on a 4 core host, and without group commit every push contending for one index CAS (up to 64 attempts each, with backoff), a push can plausibly take seconds (inferred from the code, not profiled), so a point can outlast its window by a lot. Under load the whole grid takes hours, and the earlier version wrote its JSON only at the very end, so an interrupted run left nothing. Now:

- Every point is created up front marked `skipped: "not reached"` and filled in after each repetition; the file is rewritten atomically (temp file plus rename) after every repetition, with `partial: true` until the run completes. An interrupted run (SIGINT, SIGTERM) or one that hits `-gc-budget` (default quick 20m, full 90m) stops cleanly, keeps what is finished, sets `partial_reason`, and exits with status 3.
- Pushes still running `-gc-grace` (default 20s) after the measured window are killed and counted in `push_failures` and `pushes_killed_at_deadline`.
- Each client pre-builds only as many commits as it can push in warmup plus window (about 12 per second, at most 200), which keeps setup cheap at 64 writers.
- A point interrupted mid window is discarded, not reported.

## Running

```sh
make bench-quick            # small sizes, 3 repetitions + 1 warmup, writes benchmarks/results/quick-<ts>.json
make bench                  # full sizes, 7 repetitions + 1 warmup (long)
make bench-scaling-quick    # replica scaling study, small
make bench-scaling
make bench-clean            # idle machine runner: load gate, quick matrix, scaling, group commit, validation
make bench-charts RESULT=benchmarks/results/quick-<ts>.json   # re-render charts
```

Exact commands behind the targets are in the Makefile (`go run ./benchmarks/cmd/bench ...`). Useful flags: `-seed`, `-reps`, `-warmup`, `-only a,b`, `-quorum majority`, `-replicas N`, `-sim-replica-latency 5ms,20ms`, `-sim-s3-latency 10ms,30ms`, `-drop-caches` (needs root), `-workdir DIR`, `-name`, `-skip-scenarios`.

Optional MinIO run:

```sh
docker compose up -d minio
export DGIT_S3_ENDPOINT=...   # plus the DGIT_S3_* variables read by storage.S3ConfigFromEnv
make bench-quick
```

Requirements: `git`, Go, Linux (`/proc`, `/sys` are read for system info and I/O accounting). The default scratch directory is `benchmarks/.work` (git ignored). Use a real disk: on tmpfs the disk I/O numbers are meaningless, and the result records `workdir_filesystem` so this is visible.

Before running, close other heavy processes. Policy: if the 1 minute load average at start or end exceeds 4 the run is flagged `exploratory_contended` in `meta`, the chart captions say EXPLORATORY, and the numbers must not be presented as clean. Every repetition also records `metrics.loadavg_1m`. The result stores `loadavg_1m_at_start` and `loadavg_1m_at_end`; a load average above the core count means the numbers are contaminated by other work.

## Clean run procedure

For results that may be presented as clean, use the runner on an idle machine (nothing else running, ideally nothing but this):

```sh
make bench-clean                 # refuses to start unless the 1 minute load average is below 2
make bench-clean WAIT=1          # polls up to 20 minutes for the load to drop, then starts or gives up
make bench-clean-full WAIT=1     # also the full profiles (hours)
benchmarks/run_clean.sh --help   # --out DIR, --max-load N, --only STEPS, --bench-args FLAGS (smoke tests)
```

`run_clean.sh` builds the bench binary once, then runs in order the quick matrix with scenarios (`make bench-quick` flags), the quick scaling study and the quick group commit ablation, and with `--full` the full matrix, full scaling and full group commit ablation. After each run it calls `bench -validate` on the file it wrote. At the end it prints the load at start and end, every result path, and a manifest `clean-run-<ts>.manifest.json` (script level load at start and end plus the files). The log is `benchmarks/.work/run_clean-<ts>.log`. Each result file also carries its own `loadavg_1m_at_start` and `_at_end`. Exit status: 0 all valid and clean, 1 refused or a run or validation failed, 3 valid but exploratory (load went above 4 during the run, so rerun when idle).

### Validator

`bench -validate FILE` (also `make bench-validate RESULT=FILE`; add `-allow-partial` before `-validate` to accept an interrupted group commit file) exits non-zero and prints `INVALID: ...` lines when: the JSON does not match the schema or `schema_version` is not 1; `meta` lacks `git_commit`, `go_version`, `git_version`, `cpu_model`, `kernel`, `cpu_cores`, `ram_total_mb`, `loadavg_1m_at_start`, `loadavg_1m_at_end` or `exploratory_contended` (keys must be present, not just zero); `exploratory_contended` disagrees with the rule (true if and only if start or end load is above 4); timestamps are missing; the result is `partial`; a group commit or scaling point is skipped or has no repetitions; a workload run has no repetitions; the compaction scenario failed. Warnings (not failures): exploratory, dirty working tree (our own `benchmarks/results` and `benchmarks/.work` are ignored for that), failed pushes, workload failures.

## Methodology

- **Real clients.** Load is generated by exec'ing `git` (push, clone, fetch). Client process start up is part of every latency and identical across systems.
- **Fresh instance per repetition.** Each repetition builds a new server (empty object store, empty local repos). The client source repo is copied byte for byte.
- **Interleaving.** Within a workload, repetitions are interleaved across systems and the order rotates every repetition, so slow drift of the shared machine does not systematically favour one system.
- **Warmup.** `-warmup` (default 1) full repetitions are run first and discarded.
- **Cache policy.** Default is warm OS page cache (documented in `config.cache_policy`). `-drop-caches` drops the page cache before every repetition when run as root; the result records whether it worked. Application level state is always cold (new server directories).
- **Statistics.** Percentiles (p50/p95/p99) are computed over the samples within one repetition, then the per repetition values are summarised across repetitions: median, min, max, mean, sample stddev and, when at least 5 repetitions exist, a bootstrap 95% confidence interval of the median (1000 resamples, fixed seed). Charts draw the median as the bar and min to max as whiskers. With few samples per repetition p95 and p99 are close to the maximum.
- **Seeds.** `-seed` (default 1) fixes all generated content and the bootstrap.
- **Resources.** `resources` are deltas for the whole process tree of one repetition (in-process servers, git children, git clients): `/proc/self/io` for the Go process, `getrusage(RUSAGE_CHILDREN)` block counts and CPU for waited-for children, RSS and heap sampled every 20 ms. They cannot be attributed to server versus client.

## Result JSON schema (`schema_version` 1)

One file per run: `results/<name>-<UTC timestamp>.json`. Charts are written to `results/charts/` together with `index.json` (or `index-scaling.json`) listing them.

```
{
  schema_version: 1,
  name, started_at, finished_at,            // RFC 3339
  meta: {
    git_commit, git_dirty, git_dirty_paths[],
    go_version, git_version,
    cpu_model, cpu_cores, ram_total_mb, ram_available_mb_at_start,
    loadavg_1m_at_start, loadavg_1m_at_end,
    exploratory_contended, exploratory_reason,   // true when either load value is above 4 (policy threshold)
    kernel, os, arch,
    workdir_filesystem, workdir_device, disk_type, disk_model
  },
  config: {
    profile, flags{name: value}, seed, repetitions, warmup_repetitions,
    cache_policy, page_cache_dropped_between_reps,
    sync_replica_quorum, sync_replica_count, client_git_protocol, minio_status,
    systems[]: { id, kind, description, simulated, sim_latency_ms, backend }
  },
  workloads[]: { name, description, params{}, concurrency },
  runs[]: {                                  // one per (workload, system)
    workload, system, repetitions, failures, skipped?,
    summary{ <metric>: Stat },
    reps[]: {
      index, wall_ms, initial_push_ms, push_ms[], incremental_push_ms[], fetch_ms[],
      clone_ms[], clone_bytes, concurrent_clone_wall_ms, failures, stored_bytes_on_disk,
      object_store?: { bytes_up, bytes_down, cas_conflicts, ops{} },
      resources: { self_read_bytes, self_write_bytes, self_rchar, self_wchar,
                   children_block_reads, children_block_writes, children_cpu_ms, self_cpu_ms,
                   peak_rss_mb, peak_heap_mb, start_rss_mb, total_alloc_mb,
                   disk_write_mb_est, disk_read_mb_est },
      metrics{ <metric>: number }            // the per repetition scalars summarised above
    }
  },
  scenarios: {
    wal_persistence[], replication_lag[], recovery[]: ScenarioRun,
    compaction: { status: "measured"|"skipped"|"failed", reason?, runs[]: ScenarioRun }
  },
  group_commit?: { writer_counts[], window_seconds, window_warmup_seconds, description, caveat,   // only in -experiment groupcommit files
                   series[]: { label, group_commit, sim_put_latency_ms, points[]: { writers, summary, reps[], skipped? } } },
  partial?, partial_reason?,               // group commit files only, see above
  scaling?: {                                // only in -experiment scaling files
    replica_counts[], window_warmup_seconds, window_seconds, push_clients,
    clone_clients_per_replica, repo, caveat,
    series[]: { system: SystemSpec,
                points[]: { replicas, summary{metric: Stat}, reps[]{metric: number}, skipped? } }
  },
  notes[]
}

Stat        = { n, median, min, max, mean, stddev, ci95_lo?, ci95_hi? }
ScenarioRun = { label, system, params{}, simulated, summary{metric: Stat}, reps[]{metric: number}, note }
```

### Metric keys

Units are in the key: `_ms` milliseconds, `_mb` MiB (1048576 bytes), `_per_s`, `_per_min`, `_pct`.

Workload `runs[].summary`: `push_p50_ms`, `push_p95_ms`, `push_p99_ms` (over the primary pushes of the workload: the single initial push, the N pushes of `many-small-commits`, all pushes of `concurrent-branches`), `initial_push_ms`, `inc_push_p50_ms`, `fetch_p50_ms`, `fetch_p95_ms`, `clone_ms`, `clone_mb_per_s`, `clone_size_mb`, `conc_clone_wall_ms`, `conc_clones_per_s`, `conc_clone_mb_per_s`, `conc_clone_p50_ms`, `conc_clone_p95_ms`, `push_throughput_per_s`, `concurrent_push_wall_ms`, `wall_ms`, `stored_mb`, `objstore_up_mb`, `objstore_down_mb`, `peak_rss_mb`, `peak_heap_mb`, `rss_growth_mb`, `disk_write_mb_est`, `disk_read_mb_est`, `children_cpu_ms`, `self_cpu_ms`.

WAL persistence: `stage_*`, `publish_*`, `total_*` each with `_p50_ms`, `_p95_ms`, `_p99_ms`; `bytes_up_per_commit`, `bytes_down_per_commit`.

Replication lag: `lag_p50_ms`, `lag_p95_ms`, `lag_p99_ms`, `lag_max_ms`, `timeouts`, `node_reported_lag_mean_ms`.

Recovery: `rebuild_ms`, `first_clone_after_loss_ms`, `rebuild_objstore_down_mb`.

Compaction: `compact_ms`, `compact_skipped`, `merges`, `pointers_merged`, `merged_pack_mb`, `frontier_seq`, `entries_before`, `entries_after`, `restore_before_ms`, `restore_after_ms`, `restore_*_down_mb`, `compact_objstore_up_mb`, `compact_objstore_down_mb`.

Scaling: `clones_per_min`, `pushes_per_min`, `clone_failures`, `push_failures`, `push_p50_ms`, `push_p95_ms`, `cas_conflicts`, `cas_conflicts_per_push`, `putif_calls`, `putif_attempts_per_push`, `cpu_util_clone_pct`, `cpu_util_push_pct`, `push_clients_exhausted_chain` (nonzero means a client ran out of pre-built commits and the push window is under-filled).

## Layout

```
benchmarks/
  run_clean.sh      clean run driver (load gate, ordered runs, validation)
  cmd/bench/        the program (main.go flags, execute.go orchestration, systems.go the three systems,
                    workloads.go, scenarios.go, scaling.go, groupcommit.go, validate.go, charts.go, scalingchart.go,
                    stats.go, sysinfo.go, gitx.go)
  results/          result JSON (committed) and charts/ (generated from the JSON only)
  .work/            scratch (ignored)
```
