# Formal verification of the core protocol

Status: partial, with the garbage collection weak spots now run and fixed. The specification and an independent checker exist and agree on small bounds. The full target bounds (3 clients, 2 refs, 4 pushes, 2 replicas, GC, retries together) were NOT exhausted: the combined state space exceeded 6 million states in the Go checker and TLC was too slow on a loaded 4 core machine. Nothing below claims more than what is listed under "Checked".

## Model

Files: `formal/Halyard.tla` and `formal/Halyard.cfg` (TLA+), `formal/model` (Go explicit-state BFS checker with 128 bit state hashing). Both encode the same variables and transitions.

- Object store: one mutable key (the index, versioned, single-key CAS), all other keys write-once and content-deterministic.
- Clients: stage (pack upload, entry upload), read index and validate old ref values, CAS publish, acknowledge. A crash or lost acknowledgement may occur after any step. A retry reuses the entry id or takes a new one (`MaxK`). The alreadyApplied path of `node.Push` is modelled (acks when the ref already holds the wanted value, never for deletes).
- Compactors: plan an adjacent run of at least 2 pointers (an over-approximation of the geometric size policy), stage pack and entry, then one CAS that replaces the run after checking adjacency and identity. May crash.
- Collector: scan (a nondeterministic subset of unprotected objects is past retention), then individual delete steps. `GcSnapshot=TRUE` deletes from the stale scan as `Collect` does, `FALSE` re-checks at delete time and cancels on re-upload. `FreshKeys` and `Deadline` model the fix (below); a retry writes a new attempt key (`MaxA` bounds attempts, at most 1 extra) and an expired attempt may only crash.
- Replicas: read an index snapshot, apply pointers in order (a compaction pointer straddling the position is applied whole, refs absolute), drop the snapshot if an object is missing, rebuild from scratch at any time.
- Ghost `hist` is the published order, used only by invariants.

Assumptions: either retention exceeds staged-to-publish time (`RetSafe`, GC never expires an object owned by an in-flight attempt) or, in the fixed design, attempts past their deadline cannot publish (`Deadline`); `recent_ids` window is a parameter `Win` (256 in code); one ref per push; values 0..NV; a git client retry with a fresh id is a different push; liveness and freshness are not checked.

## Invariants

TypeOK (TLA only), RefsEqReplay (index refs equal replay of the log, and log length equals last_seq), Tiling, FrontierOK (TLA), NoLostUpdate (each published push's expected old equals the replayed state before it; this is the precise form of "one of two CAS with the same old wins"), AckedNotLost, ReplicasPrefix, NoDangling (index never points at a missing entry or pack), IdemPerId, and the action property GcNeverDeletesProtected. OncePerPush is defined but informational.

## Checked

- TLC ran (Java 17, tla2tools 1.8.0 downloaded to `formal/tools`, git-ignored). On small configs TLC and the Go checker report identical distinct state counts: 12769 (2 pushes, retries), 2511 (compaction), 5375 (GC), 3981 (replica), 47391 (3 pushes), all with 1 ref, NV=1, no violation. This cross-validates the two implementations. The full `Halyard.cfg` (NP=3, NC=2, NR=2) was not completed by TLC (over 1.3M distinct states at the time it was stopped, still growing).
- Go `TestFaithfulHolds`: 2 pushes, 1 ref, NV=1, 1 compactor, 1 replica, 1 GC scan, no new-id retries, Win=4: 121847 states, 729339 transitions, depth 36, all invariants hold.
- Larger Go runs (4 pushes with retries; 3 pushes with 2 compactors and 2 replicas; 3 pushes with GC) hit a 6M state limit incomplete, with no violation found before the limit. That is not a proof.

## Mutants (all caught, `go test ./formal/model -v` prints the traces)

| Mutant | Violation | States | Steps |
|---|---|---|---|
| no CAS version check | RefsEqReplay (lost update) | 1957 | 10 |
| no old-ref validation | NoLostUpdate | 173 | 5 |
| no adjacency check in compaction | Tiling (2 compactors, 3 pushes) | 363449 | 23 |
| GC deletes referenced object | GcNeverDeletesProtected | 309 | 6 |
| compaction clears index refs | RefsEqReplay | 23132 | 14 |
| compaction entry drops refs_after | ReplicasPrefix | 37309 | 16 |

## Weak spots (run, with traces)

All five runs below are in `formal/model/model_test.go` (`TestWeakSpotsViolate`, `go test ./formal/model -run Weak -v` prints the traces). Bounds: 2 pushes, 1 ref, NV=1, 1 compactor, no replicas, 1 compaction, 1 GC scan, Win=4, same-id retries unless noted.

| Weak spot | Switches | Result |
|---|---|---|
| (a) retention shorter than a push | `RetSafe=false` | NoDangling, 7 steps, 827 states |
| (b) `recent_ids` overflow | `Win=2`, 3 pushes, NV=2, 1 compactor | IdemPerId, 25 steps, 1849779 states |
| (c) Collect deletes from a stale scan, retry rewrites the key | `GcSnapshot=true` | GcNeverDeletesProtected, 11 steps, 6372 states |
| (c') as (c) with only a publish deadline | `RetSafe=false, GcSnapshot, Deadline` | GcNeverDeletesProtected, 11 steps |
| (c'') attempt keys but no deadline | `RetSafe=false, GcSnapshot, FreshKeys` | GcNeverDeletesProtected, 7 steps |

(a) trace: P1 stages pack and entry, reads the index, the collector scans and deletes the entry (retention elapsed while P1 was slow), P1's CAS publishes a pointer to the missing entry. This is why a publish deadline is needed.

(b) trace: P1 publishes (0 to 1) and loses the acknowledgement; P2 (1 to 2) and P3 (2 to 0) publish; a compaction merges pointers 1..2, so P1's id lives only in `recent_ids`, which with Win=2 has dropped it; P1 retries with the same id, the ref is back at 0, the CAS publishes P1 a second time (ref 1 again). It needs more than `Win` publications between the first attempt and the retry plus a ref returning to its old value, and a retry with the same id, which `node.Push` never does (fresh id per request). With Win=3 the same bounds hold (2909701 states). Not fixed; `maxRecentID` is 256 and the exposure is only documented here.

(c) was a real race, confirmed against the real code by `TestCollectRacesSameIDRetry` and `TestCollectRacesSharedPack` (`internal/compaction/collect_race_test.go`, both failed before the fix). Trace: P1 stages (pack, entry) and crashes; P1 retries with the same id; the collector scans and judges the old entry expired; P1 re-puts the entry (same key), reads the index and publishes; the collector deletes the entry by key. A second variant uses packs, keyed by content hash and shared by byte-identical pushes, which the abstract model (one pack key per push) does not even express.

### The fix and what the model says about it

`FreshKeys` (every attempt writes keys no other attempt writes: client retry, compaction plan) and `Deadline` (an attempt past its deadline can only crash; with `RetSafe=false` the collector may treat every object of a non-live or expired attempt as past retention) are the model of `wal.Attempt`, `index.Options.MaxStageAge` and `Compactor.MinRetention`. The `Fixed` configuration (`RetSafe=false, GcSnapshot=true, FreshKeys, Deadline`: the collector deletes from a stale scan, nothing is assumed about in-flight attempts) holds at the bounds where (c), (c') and (c'') fail:

- `TestFixedHolds`: 2 pushes, same-id retries, 1 compactor, 1 GC scan: 268101 states, complete, all invariants and GcNeverDeletesProtected hold.
- `TestFixedHoldsWithNewIdRetries`: also retries with a new id: 1042838 states, complete, holds.
- TLC on `formal/Halyard.cfg` (the same bounds): 268101 distinct states, 1482671 generated, depth 37, no error, in 1 min 55 s on 2 workers. The distinct state count equals the Go checker's exactly. `formal/Legacy.cfg` (fix off, `RetSafe=FALSE`) gives NoDangling with a 7 state trace in TLC (same shape as the Go trace).
- Running the full 3 client, 2 compactor bounds remains out of reach; the Fixed runs with replicas (`NR=1`) were stopped unfinished.

The deadline is modelled as an atomic check at the CAS. In the implementation the check happens when the CAS request is built, so the real requirement is retention at least `MaxStageAge` plus CAS latency plus clock skew; `MinRetention` is 3 times `MaxStageAge` for that reason (`docs/protocol.md`, "Garbage collection"). The model proves the protocol logic given that timing assumption, not the assumption itself.

## Limits

Bounded checking only: small values, one ref in most runs, at most 4 pushes, window and retention abstracted. Compaction size policy over-approximated. Git object contents are abstracted to refs.
