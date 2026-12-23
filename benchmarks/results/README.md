# Result files

Every file here was produced by `benchmarks/cmd/bench` on one machine (4 logical CPUs, 15 GiB RAM, ext4 on a non-rotational disk) while other processes were using the CPU. **All files are CONTENDED and EXPLORATORY**: the 1 minute load average was 10 to 13 on 4 cores, above the policy threshold of 4. The flag is stored in each JSON (`meta.exploratory_contended`, with the load at start and end) and printed in each chart caption.

| file | experiment | load 1m at start / end |
|---|---|---|
| `quick-20261223T063118Z.json` | workload matrix and scenarios, quick profile (3 reps + 1 warmup) | 9.9 / 12.4 |
| `scaling-quick-20261223T064327Z.json` | replica scaling study, quick profile (3 reps + 1 warmup) | 12.4 / 13.2 |

Not present: the group commit ablation. It was started but stopped when time ran out, and no partial result is committed. `charts/` holds SVGs generated from these JSON files only (`index.json` and `index-scaling.json` list them).
