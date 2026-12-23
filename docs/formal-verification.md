# Formal verification of the core protocol

Status: partial. The specification and an independent checker exist and agree on small bounds. The full target bounds (3 clients, 2 refs, 4 pushes, 2 replicas, GC, retries together) were NOT exhausted: the combined state space exceeded 6 million states in the Go checker and TLC was too slow on a loaded 4 core machine. Nothing below claims more than what is listed under "Checked".

## Model

Files: `formal/Halyard.tla` and `formal/Halyard.cfg` (TLA+), `formal/model` (Go explicit-state BFS checker with 128 bit state hashing). Both encode the same variables and transitions.

- Object store: one mutable key (the index, versioned, single-key CAS), all other keys write-once and content-deterministic.
- Clients: stage (pack upload, entry upload), read index and validate old ref values, CAS publish, acknowledge. A crash or lost acknowledgement may occur after any step. A retry reuses the entry id or takes a new one (`MaxK`). The alreadyApplied path of `node.Push` is modelled (acks when the ref already holds the wanted value, never for deletes).
- Compactors: plan an adjacent run of at least 2 pointers (an over-approximation of the geometric size policy), stage pack and entry, then one CAS that replaces the run after checking adjacency and identity. May crash.
- Collector: scan (a nondeterministic subset of unprotected objects is past retention), then individual delete steps. `GcSnapshot=TRUE` deletes from the stale scan as `Collect` does, `FALSE` re-checks at delete time and cancels on re-upload.
- Replicas: read an index snapshot, apply pointers in order (a compaction pointer straddling the position is applied whole, refs absolute), drop the snapshot if an object is missing, rebuild from scratch at any time.
- Ghost `hist` is the published order, used only by invariants.

Assumptions: retention exceeds staged-to-publish time (`RetSafe`, GC never expires an object owned by an in-flight attempt); `recent_ids` window is a parameter `Win` (256 in code); one ref per push; values 0..NV; a git client retry with a fresh id is a different push; liveness and freshness are not checked.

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

## Weak spots

Not yet run as dedicated experiments; the switches exist (`RetSafe=false`, `Win=2`, `GcSnapshot=true`) but I did not get results in the time available. The following are expectations from reading the code and one early observation, not findings:

- (a) Retention shorter than push duration: expected to give NoDangling (`RetSafe=false`). Unverified.
- (b) `recent_ids` overflow: expected to give IdemPerId with `Win=2` if a ref returns to its old value (ABA). Unverified.
- (c) `Collect` is non-conditional: it loads an entry, decides it is expired, then deletes by key. A same-id re-upload (deterministic compaction ids, or a client resuming) between those steps is deleted. Packs are shared by content hash between retries and are deleted on the strength of an older expired entry's age. An early run of the checker with an earlier version of the collector model (before the scan/subset rewrite) produced a NoDangling trace of this shape (re-put of pack and entry between scan and delete). It was not re-run with `GcSnapshot=true` after the rewrite. Treat as a probable real race in `internal/compaction/compaction.go` `Collect`, unconfirmed.

## Limits

Bounded checking only: small values, one ref in most runs, at most 4 pushes, window and retention abstracted. Compaction size policy over-approximated. Git object contents are abstracted to refs.
