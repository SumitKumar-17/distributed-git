# Benchmarks

Status: **exploratory, contended**. Every number below comes from a real run of `benchmarks/cmd/bench` (see `benchmarks/README.md` for commands and the JSON schema), but the host was shared with other agents running tests: the 1 minute load average was 9.9 to 13.2 on a 4 CPU machine during the runs (policy: above 4 is exploratory). Treat all of this as rough, not as clean measurements. Re-run `make bench` on an idle machine before drawing conclusions.

What exists and what does not:

| run | file | status |
|---|---|---|
| workload matrix and scenarios (quick) | `benchmarks/results/quick-20261223T063118Z.json` | done, contended (load 9.9 at start, 12.4 at end) |
| replica scaling study (quick) | `benchmarks/results/scaling-quick-20261223T064327Z.json` | done, contended (load 12.4 / 13.2), no usable scaling signal |
| group commit ablation | none | **missing**: the first attempt did not finish. The harness is now bounded (time budget, kill deadline, incremental partial results) and smoke tested for seconds only; no result is reported. Run it with `make bench-clean`. |
| full profile (`make bench`) | none | not run (`make bench-clean-full`) |
| clean run (`make bench-clean`) | none | **pending**: to be run on an idle machine (load below 2). The two result files above stay exploratory and are kept for reference only. |
| MinIO (real S3 compatible) | none | not run, `DGIT_S3_ENDPOINT` was not set |

Run environment (from the JSON): Intel Core i5-6300U, 4 logical CPUs, 15.5 GiB RAM (5.9 GiB available at start), Linux 7.3.4, ext4 on a non-rotational disk, Go 1.27.4, git 2.56.1, commit `af764351e5` (working tree dirty because other agents were editing other paths), seed 1, warm page cache, 3 measured repetitions after 1 discarded warmup. `bench-quick` took 597 s here, not the under 2 minutes it should take on an idle machine; contention stretched every git subprocess.

Charts are in `benchmarks/results/charts/` (generated from the JSON only, with hardware, load and config in each caption).

## What was compared

- `baseline`: one bare repo behind `git upload-pack` and `git receive-pack`.
- `sync-replica`: our own 3 replica synchronous design (acknowledge when all applied). Not GitHub's Spokes.
- `halyard`: `internal/node` with WAL, index CAS and local materialized repo, on the filesystem object store.
- `sim5ms` variants: SIMULATED latency (5 ms one-way per remote replica hop for sync-replica, 5 ms injected per object store call for halyard). These model latency, they do not measure a network or S3.

All clients are real `git` processes, protocol v0 over loopback HTTP. Numbers are median over repetitions, with min to max in brackets. With 3 repetitions the spread is the honest uncertainty; no confidence interval is computed below 5 repetitions.

## Push latency

Median push latency in ms, `git push` wall time seen by the client (median over reps, [min-max]):

| workload | baseline | sync-replica | halyard |
|---|---|---|---|
| small repo (50 files) | 104 [89-251] | 151 [83-270] | 187 [123-193] |
| medium repo | 331 [288-647] | 357 [331-505] | 497 [274-910] |
| large repo | 1155 [1081-1790] | 1591 [1112-1668] | 1553 [1379-1786] |
| large binary (2 x 4 MiB random) | 2756 [2271-3374] | 4014 [1400-6155] | 2306 [2038-3508] |
| many small commits, p50 | 274 [244-291] | 345 [180-475] | 400 [235-447] |
| many small commits, p99 | 496 [491-615] | 418 [296-880] | 581 [573-647] |
| concurrent branches, p50 | 344 [273-354] | 288 [202-315] | 316 [235-492] |

Where Halyard is slower, and why (reasoning, not profiled): for small and medium pushes Halyard is about 80 to 165 ms slower than the baseline at the median. A Halyard push does a freshness check, runs `git index-pack` and a connectivity check locally, uploads the pack and a WAL entry, publishes through the index CAS, and then applies the entry to the local repo, so it spawns more git subprocesses and does more filesystem work than a bare `receive-pack`. The storage-layer part is small on the filesystem backend (see WAL persistence below), so most of the gap is subprocess and local I/O work, which contention inflates. For large pushes the fixed overhead is dwarfed by pack transfer and the three systems overlap within their spreads. Halyard looks fastest on the large binary push, but its spread overlaps the baseline, and the sync-replica number mostly reflects writing three copies on a contended disk. Do not read a ranking into the large rows.

The p99 columns come from 10 pushes per repetition, so they are close to the maximum of each repetition.

Simulated latency (small repo push p50): sync-replica 151 ms became 289 ms [112-340] with simulated 5 ms hops, halyard 187 ms became 227 ms [150-286] with 5 ms per object store call. For many small commits the simulated sync-replica median (230 ms) came out lower than the unsimulated one (345 ms). That inversion is pure noise from contention and shows the 5 ms effect is below this machine's noise floor in several rows. The simulated results here are not usable for claims about latency scaling.

## Fetch, clone and concurrency

Incremental fetch p50 in ms (one new small commit into an existing bare clone): small 60 / 94 / 57, medium 147 / 50 / 114, large 112 / 34 / 59, binary 172 / 119 / 119 for baseline / sync-replica / halyard. The spreads are wide (for example medium baseline 96 to 182) and overlap, so no system is reliably faster. Halyard's read path adds a conditional GET against the index on every fetch, which costs microseconds on the filesystem backend.

Single bare clone throughput in MB/s of cloned repository: medium 3.5 / 3.0 / 3.3, large 6.4 / 6.9 / 5.8, binary 3.0 / 3.5 / 8.3 (baseline / sync-replica / halyard). Clone time is dominated by the client and the single git subprocess; differences are within noise except the binary row, whose spread was small but which I do not trust given the contention.

Concurrent clone (6 simultaneous bare clones of the medium repo): 6.0 [4-10] clones/s baseline, 11.5 [6-14] sync-replica, 8.2 [8-8] halyard. Sync-replica can serve reads from any of three replicas only in the scaling study; here all reads hit replica 0, so its higher number is run to run variation, not a replication benefit.

Concurrent branch updates (4 clients, own branch each): 9.3 [8-10], 11.0 [10-15], 9.3 [7-14] pushes/s for baseline, sync-replica, halyard. No failed pushes in any run. Halyard's index CAS serializes publication per repository; at this concurrency the CPU and git subprocess cost dominates, so the CAS is not visible. The group commit ablation, which would show it, did not complete.

## WAL persistence, object store traffic, memory, disk

WAL persistence latency at the storage layer (`wal.Stage` then `index.Publish`, filesystem backend, random payloads, 20 commits per rep): total p50 9.3 ms for 4 KiB, 22 ms for 256 KiB, 45 ms for 1 MiB. Staging dominates and grows with payload (6.3, 18.1, 41.2 ms); index publication is about 3 ms. With 5 ms SIMULATED per store call the 4 KiB total p50 is 33 ms [32-35] (stage 18, publish 15): a push costs several store round trips (pack PUT, entry PUT, index GET, index CAS), so store latency multiplies. Total p99 was 18 ms to 105 ms depending on payload without injected latency.

Object storage traffic (halyard, per repetition): the upload equals the pushed pack plus entries (medium 0.4 MB, large 2.1 MB, binary 8.0 MB, matching the pack size) and downloads are near zero for single-node workloads because the pushing node already holds the data. Stored bytes on disk after the workload: large repo 2.1 MB baseline, 6.3 MB sync-replica (three copies), 4.2 MB halyard (object store plus local repo). Large binary: 8.5, 25.4, 16.0 MB.

Estimated local disk writes (self `write_bytes` plus child block writes, whole process tree including clients), binary workload: 34 MB baseline, 68 MB sync-replica, 42 MB halyard. Peak RSS of the benchmark process (which hosts all servers but not their git children) stayed between 17 and 35 MiB for every workload; it does not capture git subprocess memory.

## Replication lag (3 Halyard nodes, shared store)

Time from push acknowledgement at n1 until n2 and n3 applied it: with gossip p50 2.6 ms [1.8-7.9], p99 14.3 ms [13.4-23.9]. With gossip disabled and a 100 ms anti-entropy interval p50 was 74 ms [31-86] and p99 106 ms [100-123]. This is the expected effect of gossip (a hint triggers an immediate catch-up) and it is large compared with the noise. Resolution is about 0.25 ms; all nodes share one process and one store, so no network latency is involved. (The `node_reported_lag_mean_ms` field, 78 ms with gossip, measures from index publication to apply on n2 including the push's own tail and should not be read as the lag above.)

## Recovery

Deleting a node's local repo and rebuilding from object storage by replaying the WAL (`Replica.Rebuild`, no compaction), rebuild time: 100 ms [58-141] for a repo with 1 push in its history, 416 ms [222-486] with 6 pushes, 680 ms [387-1214] with 16 pushes. Re-cloning one deleted replica from a surviving replica in the sync-replica design: 77 ms, 251 ms, 267 ms for the same history sizes. Halyard's rebuild time grows with the number of WAL entries because each entry is applied with git plumbing subprocesses; that growth is what compaction is for.

## Compaction

`compaction.Compactor.Compact` over a repo of single-push entries (merging recorded in the WAL). **Note:** the numbers below were measured before the compaction policy changed from size tiers to the suffix ratio rule (`MinMerge` 4, `Ratio` 1/3; `BaseBytes` is ignored now). The benchmark code is updated, the numbers are not, and they must be re-measured by the clean run before they are used:

| WAL entries | compaction time | merges | pointers merged | entries after | restore before | restore after |
|---|---|---|---|---|---|---|
| 16 | 26.5 ms [26-32] | 1 | 15 | 2 | 882 ms [446-1092] | 184 ms [150-321] |
| 32 | 62.0 ms [41-75] | 1 | 31 | 2 | 1666 ms [1501-4159] | 212 ms [201-270] |

Restore time after compaction is several times lower and no longer grows with push count in this range. Merged pack bytes were below 0.05 MB (the pushes are 1 KiB commits). The restore before-compaction spread is wide because of contention. Only two history sizes were measured.

## Replica scaling study (quick)

Replica counts 1, 2 and 4 on one 4 CPU host. Series: `halyard-sim-put5ms` and `halyard-sim-put40ms` (SIMULATED PUT latency on `put` and `putif`), `sync-replica`, `sync-replica-sim5ms`. The result file contains clones per minute, pushes per minute, CAS conflicts per push and host CPU utilisation per window. **Host CPU utilisation was 91 to 100 percent in every window**, so the throughput is set by the machine being saturated by other work plus the git clients, not by the architecture. Per point medians ranged from 280 to 1680 clones per minute and 220 to 1060 pushes per minute with spreads that overlap between systems and replica counts, and the curves are not monotonic. No scaling conclusion can be drawn from this run, and none is claimed. It must not be compared numerically with any published multi-machine figure. The measured CAS conflicts per push were between 0 and 0.5 (halyard series, median of per rep values), which is the only part with some signal: conflicts appear once more than one node accepts pushes.

## Group commit ablation

Not measured (see status). The harness is in `benchmarks/cmd/bench/groupcommit.go`. The earlier attempt did not finish because the grid (4 series, up to 64 concurrent git clients per point, 1 warmup plus 3 measured repetitions each) has no bound and, under load above 10, a 64 writer point without group commit plausibly ran far past its window (inferred from the code, not profiled: every push contends for one index CAS, up to 64 attempts each, and in flight pushes were awaited without a limit; the exact stall was not captured), while results were written only at the very end, so interrupting it lost everything. It now has a time budget, kills pushes that outlive the window, and rewrites a valid partial file after every repetition. Smoke runs (1 to 4 writers, 2 s windows) complete in under 10 s per point even at load 20; they are not reported.

## Threats to validity

- **Contention.** Load 10 to 13 on 4 CPUs during all runs, mostly other agents' test suites. Latencies are inflated and noisy, rankings between close systems are unreliable, and the scaling study was saturated.
- **Single machine, loopback network.** Servers, object store, git children and clients share CPU, memory and disk. No real network or S3 was crossed.
- **Simulated latency.** `sim` series use injected sleeps (one distribution: constant delay). They model, not measure.
- **Git subprocess overhead.** Every operation spawns `git` processes on both sides; fixed process start up cost dilutes protocol differences, especially for small repos.
- **Small samples.** 3 repetitions (+1 warmup), 10 pushes for the many-commit workload, 6 to 8 clones, 2 fetch rounds per repetition. p95 and p99 are near the maximum and spreads are wide. Quick profile sizes are small (medium is 200 files, large is 600 files of 8 KiB, binary is 2 files of 4 MiB), so large-object and large-repo behavior is not represented.
- **Cache policy.** Warm OS page cache; each repetition builds fresh server state but client sources are cached. A cold-cache run (`-drop-caches`, needs root) was not done.
- **Resource accounting.** I/O and CPU cover the whole process tree including clients; RSS excludes git subprocesses. Server only attribution is not possible.
- **Implementation scope.** `sync-replica` is our own simple model (serializes pushes per repo, reads from one replica), not Spokes. Halyard is a research implementation with filesystem object store here.
- **Dirty tree.** The benchmarked commit had uncommitted edits by other agents in other paths.

## Reproduce

For results to be presented as clean use `make bench-clean` (add `WAIT=1` to wait up to 20 minutes for load below 2). It runs the quick matrix, scaling study and group commit ablation in order, records load at start and end, validates every result file (`bench -validate`) and prints the paths; `make bench-clean-full` adds the full profiles. Procedure and validator rules are in `benchmarks/README.md`. Results with load above 4 at start or end are labelled `exploratory_contended` and must stay labelled exploratory.

```sh
make bench-quick            # about 10 minutes under contention, intended under 2 on an idle machine
make bench-scaling-quick
make bench-groupcommit-quick
make bench                  # full profile
```

Check `cat /proc/loadavg` first; the result JSON records the load at start and end and flags runs above 4 as exploratory.
