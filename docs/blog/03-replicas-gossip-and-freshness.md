# Replicas, gossip and freshness

*Halyard research notes, part 3 of 7*

**Abstract.** In Halyard a replica is a local bare Git repository plus a small state file recording how much of the log it has applied. It is a cache of the object store, never a peer with unique data. This post explains how a replica stays correct without trusting anyone: reads are gated by a conditional GET of the index, UDP gossip is only a hint that triggers the same verified path, a periodic anti-entropy poll covers lost hints, and any replica that disagrees with the index is rebuilt by replaying the index's pointers. For each mechanism we name the invariant and the test that demonstrates it.

**Thesis.** If the freshness check is mandatory and verification compares local state to the index, then gossip can lose, duplicate and reorder messages arbitrarily without affecting correctness, and replicas can be deleted or corrupted without affecting durability.

## 1. The replica model

A node keeps, per repository, a bare repo directory and a `state.json` (`internal/materializer/materializer.go`):

```go
// State is the replica's durable bookkeeping for one repository.
type State struct {
	AppliedSeq uint64          `json:"applied_seq"`
	ETag       storage.Version `json:"etag"`
	// Refs: number of refs at the last verification (added after the chaos
	// findings in post 7; zero means unknown).
	Refs int `json:"refs,omitempty"`
}
```

`AppliedSeq` is how many log entries have been replayed. `ETag` is the version of the index the replica last fully verified against. Invariant **R1** below is the one the whole post leans on.

**R1 (state means verified).** `ETag` is saved only after the local refs have been verified equal to `index.refs` for that version and all tips are connected.

The code is explicit about it. During catch-up it records progress without the ETag (so a crash resumes from `AppliedSeq`), and writes the ETag only after `verify` passes:

```go
		// ETag is deliberately not advanced until the whole catch-up verifies.
		if err := r.saveState(repo, State{AppliedSeq: st.AppliedSeq}); err != nil {
```

A replica with an empty ETag cannot get a 304, so a crash mid catch-up always leads to a full check on the next read.

## 2. Freshness by conditional GET

![Fetch flow](../diagrams/fetch-flow.svg)

*Figure 1. Every read begins with a conditional GET of the index.*

Before serving any read, `node.Fresh` calls `Replica.Sync`. The relevant branch:

```go
idx, ver, nm, err := index.LoadIfChanged(ctx, r.Store, repo, st.ETag)
if err != nil {
	return nil, res, err
}
if nm {
	res.Fresh, res.Seq, res.Duration = true, st.AppliedSeq, time.Since(start)
	return lr, res, nil
}
```

`LoadIfChanged` maps to `Store.GetIfChanged`, which reports `notModified` when the stored version equals the one we hold. This is the Halyard analogue of an HTTP `If-None-Match`. The article describes the same idea (an ETag of the last seen index, with 304 meaning fresh and 200 meaning catch up first); the details here, including `state.json`, are ours.

Both the smart HTTP advertisement (`advertise`) and `upload-pack` call `Fresh` before touching the repository. That is where the read guarantee is enforced:

**R2 (read freshness).** A read served by a node reflects every push whose publication completed before the read's conditional GET.

*Sketch.* The GET observes the current index version. If it equals the replica's saved version, then by R1 the replica was verified at exactly that index state, which includes all prior publications (the version identifies one state, as in post 2). If it differs, `Sync` replays the difference and verifies before returning. If the GET fails, `Sync` returns an error and the read fails: no stale fallback exists. ∎

R2 is relative to completion of publication, not to the moment the client's `git push` printed its result, but because the node acknowledges only after the CAS, the two coincide for any observer that sees the acknowledgement.

**Tests.**
- `TestReplicaCatchesUpAndIsFresh` (`internal/materializer`): the second sync of an unchanged repository reports `Fresh` (the 304 path), and a replica that was "offline" through three pushes catches up incrementally (`Applied == 3`, no rebuild), ending with a clean `git fsck`.
- `TestReadsAreFreshEvenWithoutGossip` (`tests/integration`): a cluster with gossip entirely disabled; a clone through a node that never heard of the push still sees it.
- `TestCloneFetchPushAcrossNodes`: push through `n1`, clone through `n2`, push through `n2`, pull through `n1`, with real `git` clients.

## 3. Gossip is a hint

![Replica catch-up](../diagrams/replica-catchup.svg)

*Figure 2. Three triggers, one verified path. Gossip only decides when to run the check, never what the state is.*

After a successful publication the node broadcasts a UDP datagram. The wire format (`internal/replication/gossip.go`) is an 18 byte header followed by three strings:

```go
// Hint says "repo reached seq, with index version etag, according to node".
type Hint struct {
	Repo string
	Node string
	ETag string
	Seq  uint64
}
```

Receiving a hint does not change replica state. `HandleHint` only decides whether to start a catch-up, and the catch-up reads the index itself:

```go
func (n *Node) HandleHint(h replication.Hint) {
	if n.Disabled() {
		return
	}
	if _, ok := n.known.Load(h.Repo); !ok {
		return // not replicating this repo here; it will be materialized on first read
	}
	if n.Replica.LoadState(h.Repo).AppliedSeq >= h.Seq {
		return
	}
	if _, busy := n.pending.LoadOrStore(h.Repo, struct{}{}); busy {
		return // a catch-up is already in flight and will observe the latest index
	}
	...
		if _, err := n.Fresh(ctx, h.Repo); err != nil {
```

The hint's `Seq` and `ETag` are never written into replica state. A forged or garbled hint can cost a wasted conditional GET and nothing else.

**G1 (hints cannot affect state).** For any sequence of hints, the replica's state after the next `Fresh` equals the state it would have had with no hints at all, up to timing.

*Sketch.* `Fresh` takes its target from `index.LoadIfChanged`, not from the hint. The hint participates only in the guard that decides whether to call `Fresh`, and calling `Fresh` an extra time is idempotent (a 304 does no work). Skipping it is repaired by the next read or anti-entropy tick. ∎

### 3.1 Loss, duplication, reordering

The `Gossiper` filters on `(repo, highest seq acted on)`:

```go
switch {
case h.Seq == hi && hi != 0:
	g.mu.Unlock()
	g.Duplicates.Add(1)
	return
case h.Seq < hi:
	g.mu.Unlock()
	g.Stale.Add(1) // out of order: a newer hint was already acted on
	return
}
```

- **Out of order.** `TestDeliveryDedupeAndStale` sends sequences 5, 5, 3, 6 and asserts the handler sees exactly `[5 6]`, with one duplicate and one stale counted.
- **Malformed.** `TestHintRoundTripAndMalformed` checks the codec round trip and rejects nil, short, truncated and oversized datagrams (`ErrBadDatagram`).
- **Lost.** `TestDropAll` sets a drop rate of 1 on the receiver, sends ten hints, and asserts none reach the handler.

Faults are injected at the receiver (`SetFaults`), which makes loss and delay reproducible per node. (Code and doc differ slightly here: the doc comment on `SetFaults` says "outgoing datagram loss" while its own second sentence and the implementation apply faults on receive. Behaviour is receive-side.)

### 3.2 Acceleration, and convergence without it

Two integration tests show that gossip helps but is not required.

- `TestGossipAcceleratesReplication`: three nodes with a full UDP mesh; after one push both other nodes reach `seq 2`, and the test asserts `HintsActed > 0`, proving the convergence was caused by the hint and not by a read.
- `TestAllGossipLostAntiEntropyStillConverges`: node `n2` drops every datagram (`SetFaults(1, 0, 0)`) and runs `RunAntiEntropy` every 50 ms. After a push it converges anyway, and the test asserts `Dropped > 0` so that it cannot pass without exercising loss.

The anti-entropy loop is as simple as it sounds:

```go
n.known.Range(func(k, _ any) bool {
	n.Stats.AntiEntropyRuns.Add(1)
	if _, err := n.Fresh(ctx, k.(string)); err != nil && ctx.Err() == nil {
		n.log.Warn("anti-entropy failed", "repo", k, "err", err)
	}
	return ctx.Err() == nil
})
```

One conditional GET per held repository per tick. The cost of a lost hint is the tick interval, which is why we describe the system as "gossip loss affects latency, never correctness". We have a lag metric (`LagLastNanos`, max, sum, count) recorded when a catch-up applies entries, but no benchmark data from it is published here.

## 4. Rebuild by replaying the log

A replica can always be reconstructed from the object store alone. `rebuild` removes the local directory and state file, runs `git init`, then replays every pointer in index order, refusing gaps (a pointer may not start beyond `applied + 1`), and finally verifies against the index. After compaction the pointer list is short, because merged pointers each carry one range pack and the absolute ref state at the end of the range (post 5). Each pack is checked against the sha256 recorded in its WAL entry before it is indexed:

```go
if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != p.SHA256 {
	return fmt.Errorf("pack %s checksum mismatch", p.Key)
}
```

**R3 (rebuild equivalence).** If `rebuild` returns success, the local refs equal `index.refs` and all ref tips are connected (every needed object is present). This is exactly what `verify` checks before `rebuild` saves state, and a failed verify returns `ErrCorrupt` rather than a repository.

Rebuild triggers in `Sync` are: no local repository, state claiming a sequence beyond the index (`idx.LastSeq < st.AppliedSeq`), a gap (the first needed pointer starts beyond `applied_seq + 1`, because the entries were merged away), an entry that fails to apply, and a failed verification. Applying an entry is idempotent: re-applying an entry whose refs already hold the new value is a no-op, which makes a crash between "ingest pack" and "update ref" safe to resume.

**Tests.**
- `TestRebuildFromScratchAfterDeletingLocalRepo`: sync, evict, sync again. The second sync is `Rebuilt` with `Applied == 3` and the right head.
- `TestKillNodeContinueOnOtherAndRebuild` (`tests/integration`): disable node `n1` and delete its repository directory, keep pushing through `n2`, bring `n1` back with an empty disk, and clone through `n1`. The clone equals the latest commit and `git fsck` passes on the rebuilt repository.
- `TestStaleReplicaRecoversAfterCompactionAndGC` (`internal/compaction`): a replica falls behind, the entries it needs are merged and the old objects deleted, and its next sync still converges to the correct head. Either the merged pointer straddles its position and applies in full, or it rebuilds.
- `TestStaleReplicaStateAheadOfIndexRebuilds`: write a state file claiming `AppliedSeq: 99`; the next sync notices the index is behind it and rebuilds to seq 1.

Note what the "kill" in the third test is: the node is flagged disabled (`SetDisabled`) and its directory deleted. It is not a process crash. The chaos harness of post 7 adds in-process kill and restart (cancelling the node context, then starting a new node over the same disk, optionally wiped), which is closer but still not a `SIGKILL` of a subprocess.

## 5. Corruption detection

Two layers of integrity checking exist, and they differ in what they catch.

**Object integrity (store to replica).** Every WAL entry carries a checksum over its canonical encoding, verified by `wal.Decode` (`ErrCorrupt`). Every pack is checked against its recorded sha256. `TestEncodeDecodeDetectsCorruption` flips a byte in an entry and expects `ErrCorrupt`. `TestTamperedPackInStoreIsRejected` overwrites a stored pack with garbage and asserts that a fresh replica refuses to materialize rather than serving a broken repository.

**Local state integrity (disk to index).** `verify` compares `lr.Refs` to `idx.Refs` and runs a connectivity check on every tip. `TestCorruptedLocalRepoIsDetectedAndRebuilt` deletes every pack file in the local repository, publishes another push, and asserts that the next sync ends in `Rebuilt` with a clean `fsck`.

Be careful about the scope of that last test. The corruption is noticed because a new publication forces the replica to do work: the entry cannot be applied to a repository missing its objects, so the replica falls back to a rebuild. A replica that is corrupted while sitting at the current index version gets a 304, and when this post was first written it **served without re-verifying its files**.

The randomized harness of post 7 showed this was a real bug and not only a theoretical gap: after a disk wipe, an eviction or a scrub, a node could answer a read with every ref absent although pushes had been acknowledged. Two changes followed (commit c0f690a). First, `State` now records the ref count, and on the 304 path `sync` checks `Repo.Intact`, `HasAnyRef` and `HasAnyObjects` (a few `stat` calls and one directory listing, no git process) and rebuilds before serving when the state claims refs but the disk has none or lost its objects or HEAD. The measured cost, on a busy 4 core machine at load about 20, was about 45 microseconds per read against about 2.2 ms for one `git for-each-ref` (`TestFastPathCheckCost`). Second, rebuilds are atomic: the new repository is built in a sibling directory and swapped in with a rename, and eviction and wipe rename into a trash directory that is deleted after a 3 second grace period, so a reader that already holds a handle sees an intact old copy and never an emptied or half-replayed one. `Node.Acquire` returns the repository plus a shared lease that blocks swap, eviction and wipe while a request uses it.

What is still not covered: the check detects vanished refs, objects and HEAD, not arbitrary bit rot or a partly damaged pack at the current version (the periodic scrub and a failed apply find those), and the HTTP fetch handlers in `internal/node/http.go` still call `Fresh` rather than `Acquire`, so they have the atomic swap but not the lease. An external non-atomic `rm -rf` racing a read can still be listed as ref-less for that one read. This is also a spot where the article is silent (item [N] in our notes), so nothing in this section should be read as a description of what anyone else does.

## 6. Where the two failure modes meet

An entry uploaded but not yet indexed is invisible to replicas (I2 from post 1): the conditional GET reports the old index and replicas do not look at `wal/`. An index published but whose gossip never arrives is found by the next read or tick. An index version that the store reports differently than what the node last saw (a rollback of the store itself) is outside the model; the one defensive check we have is the "state is ahead of index" rebuild above.

## 7. Related work

*General background, not a claim about the article.* Epidemic dissemination protocols (the family gossip belongs to) pair a fast, lossy push of updates with a slower reconciling pull, called anti-entropy, to guarantee eventual convergence. Halyard uses the same two-part shape but with a crucial simplification: reconciliation is against a single authoritative object whose version is a total order, so there is no vector clock, no merge, and no divergence to resolve. The pull side is a conditional GET, comparable to HTTP cache validation. Raft-style systems get read freshness from leader leases or read-index rounds with a quorum; Halyard buys it with one object store round trip per read. Synchronous replication systems avoid the question by keeping all replicas current at write time and pay on the write path.

## 8. Limitations

- **No fail-open read mode.** Store outages fail reads closed (decision D8's opt-in stale mode is unimplemented).
- **Corruption at the current version is detected only partly**: vanished refs, objects and HEAD are caught on the 304 path, other damage by the periodic scrub or the next failed apply (section 5).
- **One conditional GET per read** adds a store round trip to every fetch. We have no measurements of its cost in this repository, so we make no latency claim.
- **Gossip has no authentication or membership protocol** (`docs/security.md` lists it as out of scope). Peers are set statically with `SetPeers`. Because hints are not trusted this affects load, not correctness, but a hostile sender can induce conditional GETs.
- **Rebuild cost is proportional to the number of pointers in the index.** Compaction keeps that small, but we publish no measurements of rebuild time.
- **Tests use in-process nodes** sharing a memory store, and UDP over loopback. Real network behaviour is not exercised.

Previous: [post 2](02-atomic-publication-with-cas.md). Next: [post 4](04-testing-distributed-git-with-fault-injection.md). Post 5 covers the compaction that keeps rebuild short, post 6 the garbage collection race, and post 7 what randomized testing found in the replica code described here.
