# Simulation study (SIMULATION, not measurement)

Everything in this document and in `simulation/results/` comes from a discrete-event simulator (`simulation/`, command `hsim`). No number here is a measurement of a real system, of S3, or of the article's system. We do not reproduce the article's numbers (see `research-notes.md` section 9); we only compare qualitative shapes.

Run: `go run ./simulation/cmd/hsim run -calibrate -calibration simulation/calibration/quick-20261223T061527Z.json` (add `-only name`, `-quick`). `hsim validate`, `hsim calibrate`, `hsim config` also exist. Runs are deterministic for a seed (PCG streams). Outputs: CSV per sweep and SVG charts in `simulation/results/`.

## Status and what is unfinished

- Written and tested: engine, all models, sweeps, charts, calibration, validation.
- `reads_vs_replicas` and `wal_vs_replicas` results in `simulation/results/` were generated with `-quick` (10x fewer samples, noisier); all other sweeps are full runs. Re-run without `-quick` for final numbers.
- `results.json` holds only the tables of the last run (currently the compaction experiment, regenerated alone); the CSV files are the record.
- The compaction results were regenerated in full (not `-quick`; the experiment takes 0.3 s) with `-only compaction` and the calibration above.
- The replica scaling study (R = 1..8) did not exist in `benchmarks/results` when this was written, so validation against R from 1 to 8 was NOT done. The code path exists (`validateScaling`, tested on a synthetic fixture only). Run `hsim validate` when `scaling-*.json` exists.
- Calibration uses a quick benchmark run on a host with load average about 14. Treat it as rough.

## Models and assumptions

All latency and service parameters are free parameters in `simulation/sim/config.go` (printed by `hsim config`). Store classes "standard" and "express" are assumptions with no claim to equal real S3 numbers: standard PUT median 25 ms, conditional PUT 28 ms, GET 15 ms; express PUT 6 ms, conditional PUT 7 ms, GET 4 ms (lognormal body, 1 percent slow mode of 4x).

1. **Spokes style 3PC** (`sim/tpc.go`). Per push: pack fan-out over a shared coordinator egress link (10 Gbps, 64 KiB pack, 5 ms replica CPU to index it), then a per-repository FIFO lock, then 3 round trips, each completing when the slowest online replica (all-ack) or the quorum-th replica replies. One-way latency distributions: fixed, lognormal (sigma 0.3), bimodal (2 percent slow mode, 8x). Replica CPU 1 ms per phase, FIFO per replica, shared with pack indexing. Offline replica: quorum ignores it; all-ack mode waits a 1 s timeout per phase (simplification). 64 closed-loop pushers, one hot repository.
2. **WAL on object store** (`sim/wal.go`, `wal_flow.go`). Local receive CPU on the node (median 8 ms, 16 cores), PUT pack and PUT entry in parallel, then index read-modify-write: GET, index CPU (0.3 ms + 6 us per pointer), conditional PUT evaluated at the server halfway through its latency. Failure leads to jittered exponential backoff (2 to 100 ms, 64 attempts) and a full retry. Each node serializes its own publishes (local ref lock); optional group commit (max batch, wait window); routing "primary" (all index writes on node 0, 0.3 ms hop) or "any". Gossip send costs 3 us CPU per replica per batch. Compaction: the suffix ratio rule of `internal/compaction` re-implemented on plain sizes (scan from the newest pointer, find the rightmost pointer with at least 4 pointers from it to the end whose size is below 1/3 of everything after it, merge it with that tail; D15/D16), job = GETs, merge CPU (20 ms + bytes at 100 MB/s on one primary core), PUT, CAS with retry. One compactor at a time. Pack size: identical 64 KiB in the main sweeps.
3. **Replica reads** (`sim/reads.go`). Closed-loop clone clients per replica; each does a conditional GET of the index (304 latency plus 0.2 ms CPU), a catch-up if the index moved (3 ms CPU per missed entry), then a clone of 60 ms median CPU on 4 cores. Replicas are independent, so linear scaling is built into the model, not found by it. Optional per-key GET cap (assumed 5.5k/s).
4. **Replication lag** (`sim/lag.go`). Monte Carlo composition per (push, replica): gossip hint (lost with probability p, else lognormal 1 ms) racing a periodic anti-entropy poll at a random phase (default 1000 ms); winner pays two GETs plus 3 ms apply. No queueing, so the tail is optimistic.

## Calibration

From `benchmarks/results/quick-20261223T061527Z.json` (snapshot in `simulation/calibration/`; commit 6f26840 dirty, load average 14.7): baseline push p50 63.2 ms, sync-replica push 71.2 ms (79.7 with 5 ms injected), baseline clone p50 60.6 ms, WAL persistence totals 6.9/9.5/16.9 ms (4 KiB/256 KiB/1 MiB, no injected latency) and 27.5/32.6/46.1 ms (5 ms injected per op), gossip lag p50 8.4 ms, anti-entropy-only lag p50 58.8 ms (100 ms interval). A second run (`quick-20261223T063118Z.json`) is much noisier (baseline push 272 ms, sync with latency faster than without) and is kept only to show sensitivity.

Used in sweeps: replica clone median 60.6 ms (`-calibrate`). The measured push cost (63 ms) includes the git client on a loaded host, so it is only an upper bound for server CPU and is applied only with `-calibrate-local`; the published sweeps use an assumed 8 ms.

## Validation (first snapshot; error = predicted minus measured, relative)

| Case | Measured | Predicted | Error |
|---|---|---|---|
| WAL persistence 4 KiB, 5 ms per op | 27.5 ms | 26.9 | -2.4% |
| WAL persistence 256 KiB | 32.6 | 29.5 | -9.4% |
| WAL persistence 1 MiB | 46.1 | 36.9 | -20.0% |
| sync-replica R=3, no latency | 71.2 | 63.2 | -11.2% (no variance modelled) |
| sync-replica R=3, 5 ms one-way | 79.7 | 78.2 | -1.9% |
| anti-entropy lag p50 (100 ms) | 58.8 | 58.1 | -1.2% |
| anti-entropy lag max | 104.3 | 108.1 | +3.6% |

Gossip lag p50 was a calibration input, not a test. Against the noisy second run errors reach +101% (sync-replica with latency), -29% (lag p50), -12 to -16% (WAL), because the measurements themselves are inconsistent. Only R=3 and R=1 scale points exist; this is thin validation. The prediction for 1 MiB underestimates, so transfer under injected delay is not captured.

## Results (simulated)

- **3PC throughput versus R** (`tpc_throughput_vs_replicas`): with lognormal latency, median 5 ms: 27.6 pushes/s at R=1, 17.4 at R=100, 15.0 at R=1000. 1 ms: 77 / 56 / 19. 20 ms: 7.7 / 4.7 / 4.0. The fall comes from the maximum over R replicas; with fixed latency the curve is flat until the egress link binds (R=1000 hits the 10 Gbps cap, about 19 pushes/s, which is an assumption about direct fan-out). Throughput falls with latency roughly as 1/latency (`tpc_throughput_vs_latency`). Offline replica: quorum mode is barely affected; all-ack with a 1 s timeout collapses to about 1 push per 3 s (`tpc_offline_replica`).
- **WAL pushes per second** (assumed store classes, 8 ms local CPU): one pusher 10.6/s (standard) and 33/s (express). Serialized publishing saturates at about 17 to 20/s (standard) and 61 to 70/s (express) without batching; group commit of 16 reaches about 300/s (standard) and 858/s (express) at 128 pushers (`wal_pushes_vs_writers`, `_vs_batch`, `_vs_put_latency`). Latency grows with queueing in closed loops. Flatness against R is by construction (replicas are off the commit path); only the gossip send cost depends on R (`push_throughput_shape_vs_replicas`, quick run).
- **CAS conflicts** (any-node writers, no batching): saturating writers give 0.56 (2 nodes), 2.6 (8), 12.6 (64) conflicts per push on standard, with 23 pushes giving up after 64 attempts at 64 nodes; at a fixed offered 10 pushes/s conflicts level off near 0.4 per push. Primary-only has no cross-node conflicts, but pushes still collide with compaction CAS (about 0.16 to 0.19 per push). See `wal_conflicts_vs_writers`, `wal_primary_vs_any_node`.
- **Compaction** (`compaction_*`, SIMULATION, full run). The model implements the suffix ratio rule that `internal/compaction` now uses (ratio 1/3, at least 4 pointers per merge). An earlier version of this study modelled the first shipped size tier rule and reported that it left the index growing linearly on noisy pack sizes, flagged as unverified. The real compactor confirmed it (15263 pointers after 20000 pushes at lognormal sigma 0.3 in the real planner's growth test, 65 of 80 with real packs at sigma 1.0), and the fix is the suffix rule (D15, D16 in `design-decisions.md`), which bounds the index by `MinMerge + log_{4/3}(total bytes / smallest push)` for any size distribution. Parity with the real planner is tested in `simulation/sim/compaction_parity_test.go`: the real planner is unexported, so the test replays the 8 workloads of `internal/compaction/growth_test.go` (20000 pushes, same generators and seed) and requires the same max pointers, final pointers and merge count as the real code logged (for example identical sizes 21/16/4996, lognormal sigma 0.3 22/8/5835, shrinking 57/45/4849).
  - Index length, no time dimension (`compaction_policy_vs_pushes`, `compaction_index_pointers`): at 65536 pushes the suffix rule leaves 4 pointers (max 24) for identical 64 KiB packs, 14 (max 22) at lognormal sigma 0.3, 9 (max 24) at sigma 0.8 and 10 (max 25) at sigma 2.0. The superseded tier rule with identical packs also stays short (1 pointer, max 24) but at sigma 0.8 leaves 53260 pointers (81 percent of the pushes, max 53260).
  - Write amplification (`compaction_write_amplification`): suffix rule 6.9 (identical), 7.2 (sigma 0.3), 7.6 (sigma 0.8), 7.0 (sigma 2.0) at 65536 pushes, growing about 1 per factor of 4 in pushes (log). The tier rule at sigma 0.8 shows 0.25 only because it barely merges.
  - Restore cost (`restore_packs`, `restore_mib` columns): a full restore replays one pack per pointer, so it is the final pointer count: 4 to 14 packs under the suffix rule at 65536 pushes versus 53260 packs under the tier rule at sigma 0.8, for the same bytes (about 4.1 GiB at 48 KiB median).
  - Time dynamics (`compaction_cpu_vs_push_rate`, express store, batches of 16, one sequential compactor): up to 50 pushes/s the index stays short (mean 10 to 77 pointers, merge CPU 0.08 to 0.55 cores on the primary). At 100 pushes/s and above the single compactor falls behind: mean pointers 645 to 1147 and 1651 to 2699 at the peak for identical 64 KiB packs, because each suffix merge removes about 3 pointers net while a job takes tens of milliseconds, and merge cost grows with the tail it rewrites. Merge CPU then drops (0.15 to 0.27 cores) only because jobs are slower and fewer. The suffix rule bounds the index only when compaction keeps up; sustained high push rates need a faster or concurrent compactor, or larger merges. This is a model result (assumed 20 ms plus 100 MB/s merge cost, assumed store latencies); the real compactor has not been timed under this load.
- **Reads** (quick run): about 4.25k clones/min per replica, 3.7M/min at R=1000, linear by construction; 100 index updates/s costs about 18 percent (apply cost); an assumed 5.5k GET/s cap on the index key limits R=1000 to about 330k/min. The 304 check barely changes capacity, it adds latency (`reads_freshness_check_cost`).
- **Lag** (R=10, 1 s anti-entropy): per-replica p99 is 61 ms with no loss, 81 ms at 1 percent loss, 932 ms at 10 percent; at total loss p50 is about 530 ms, p99 about 1.03 s (`lag_cdf`, `lag_summary`).

## Comparison with the article's shapes (qualitative only)

Article: WAL push throughput flat in replicas, 3PC falling, clone throughput close to linear. The simulator shows the same shapes, but flat and linear are assumptions of the model (replicas independent, off the commit path), and the 3PC decline depends on the assumed latency variance and fan-out. Our absolute numbers (assumed parameters) differ and are not meant to match.

## Threats to validity

- Parameters are assumptions; conclusions about absolute rates follow them directly.
- Closed-loop pushers on one hot repository; real traffic mixes repositories and refs.
- CAS conflicts assume different branches (no ref-level conflicts) and a server-side check halfway through the request.
- Calibration is a single noisy quick run; only R=3 validation; no R scaling data.
- Simplified failure handling (timeout model), no network contention beyond one egress link, no GC pauses, no index size effects beyond a linear CPU term.
- The compaction model is a re-implementation checked against the real planner only through logged outputs of its growth workloads, not by calling it. Merged pack size is the sum of inputs (no deduplication) and compaction jobs are strictly sequential.
