# Handoff: where we stopped and what to do next

Written at the end of the first build session (2026-12-23) so the project can be resumed cold after a long gap.

## State

Everything is committed and pushed to `main` at https://github.com/SumitKumar-17/distributed-git. The checkout is about 8 MB; regenerable artifacts were deleted (`dashboard/node_modules`, `dashboard/.next`, `benchmarks/.work`, `formal/tools`, temp files, the `halyard:dev` Docker image).

Core suites that passed on a quiet machine at the end: `go test ./internal/... ./tests/integration ./tests/fault-injection ./formal/... ./simulation/...`. Also passing when last run: `./tests/compat` (about 200 s under load) and the chaos smoke profile (`go test -p 2 ./tests/concurrency ./internal/chaos`).

## Restore the working environment

```bash
cd dashboard && npm install            # site; then npm run dev
docker compose up -d --build           # needs the cgr.dev/chainguard/minio image (docker.io minio/minio was not pullable)
scripts/demo.sh                        # kill a node, keep pushing, wipe, rebuild from the store
mkdir -p formal/tools && curl -L -o formal/tools/tla2tools.jar https://github.com/tlaplus/tlaplus/releases/latest/download/tla2tools.jar   # optional, for TLC; needs Java
```

## Next steps, in priority order

1. **Chaos finding 1 (real bug).** After a local disk wipe, evict or scrub, a node can answer a read with all refs absent although pushes were acknowledged. `node.Fresh` trusts a 304 and `git.Repo.Refs` returns nothing without an error on a half-removed repo. Reproduce: `DGIT_CHAOS_SEED=100 go test -p 2 ./tests/concurrency -run TestChaosNemesis -count=1 -v` with only wipe or evict faults enabled (see `docs/chaos-testing.md`). Direction: if the applied state claims seq > 0 but the repo has no refs or fails a cheap sanity check, rebuild before serving.
2. **Chaos finding 2.** Pushes rejected with "ref changed or is locked" while the index held the pusher's exact old value. Cause unknown, probably tied to 1 (rebuild or wipe racing the ref transaction). Add a failing test first.
3. **Collect race (formal model, unconfirmed).** Deleting an entry judged expired by key without re-checking can race a client re-uploading the same deterministic entry id. Run the weak-spot configurations in `formal/model` (`RetSafe=false`, `Win=2`) and enforce a minimum retention in `Collect`.
4. **Compaction tier rule vs D15 rule.** The simulator suggests the tier rule leaves the index growing about linearly when pack sizes vary. Confirm with a test that pushes variable-size packs and counts pointers.
5. **Clean benchmarks.** Rerun on a quiet machine: `make bench-quick`, `make bench-scaling-quick`, `make bench-groupcommit-quick`, then the full profiles. Fill the TODO tables in `docs/paper/halyard.md` only from the result JSON. Existing results are exploratory (load 10 to 14 on 4 cores).
6. **Website against live nodes.** Run the failure simulator's kill, wipe and rebuild against the compose stack and fix what breaks.
7. **Smaller gaps:** push memory proportional to size, gateway has no push limit, HEAD fixed to main, no authentication, opt-in stale reads (D8), retention minimum for `Collect`, link `docs/formal-verification.md` and `docs/chaos-testing.md` from the paper.

## Where the evidence lives

- Fault scenarios and recovery times: `tests/fault-injection/results/latest.json`.
- What the article says versus what we designed: `docs/research-notes.md` (section 9 has figure and chart readings), `docs/design-decisions.md`.
- Guarantees and limitations: `docs/guarantees.md`. Open findings: `docs/implementation-roadmap.md`.

## Update (2026-12-25, end of second session)

The next steps list above is partly done: items 1 to 4 and most of 7 landed (see `docs/implementation-roadmap.md`, "Status after the second session"). What remains, in order:

1. Triage the failing long chaos seeds (1009 and 1013).
2. Re-verify the adversarial review items listed in the roadmap (several were being fixed when the session was cut short).
3. Clean benchmark run (`make bench-clean WAIT=1`), then fill the TODO tables in `docs/paper/halyard.md` from the result JSON only.
4. Rerun fault injection with `DGIT_FAULT_REPORT=1` and `tests/compat`.
5. Website: verify the denied screen and reduced motion; filter on the coordinator's new `held` flag (already patched, type-checked).
