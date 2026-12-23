# Geometric compaction recorded in the log

*Halyard research notes, part 5 of 5*

**Abstract.** A write-ahead log that only grows makes restore cost grow with history, and a Git repository with thousands of tiny packs is slow to read. Halyard bounds both by merging runs of adjacent, similarly sized log pointers into one pointer whose WAL entry carries a single range pack and the absolute ref state at the end of the range. The merge is itself a log record, published with one CAS on the index, so it needs no new coordination mechanism. We state the invariants, give the safety argument that is also written in the header of `internal/compaction/compaction.go`, and map each claim to the tests that back it. We also say where the tests fall short: they exercise the merge mechanics at a single size tier, not the multi-tier staircase the diagrams draw.

**Thesis.** If a compaction changes only the pointer list, replaces a group of adjacent pointers by one pointer covering exactly their union, and leaves `refs` and `last_seq` untouched, then it commutes with pushes under the index CAS and cannot remove any acknowledged state.

## 1. Problem and provenance

Replaying every push on restore costs time proportional to the number of pushes, and each push adds a pack that Git must consult. The article names both reasons for compacting (full restore replays all entries, and Git lookups slow as pack count grows), says only the primary compacts, and shows the result in a figure of geometrically decreasing local packs next to a frontier and an index listing in which compacted entries stand in for the range they cover. In our notes that figure is tagged [V] (`docs/research-notes.md`, section 9): the shape is visible, the policy is not. The article does not specify triggers, size parameters, how the frontier is stored, or how races with in-flight pushes are handled.

Everything below those lines is Halyard's own design (decision D15): the tier function, the merge threshold, the entry format, the CAS protocol and the deletion rules. An earlier Halyard design (D9) rewrote a full snapshot of the repository each time. We replaced it because a full rewrite costs the size of the repository on every compaction.

## 2. Model

The index holds an ordered list of pointers (post 2, section 1). After this change a pointer carries a range and a size:

```go
type Pointer struct {
	Seq    uint64 `json:"seq"`
	From   uint64 `json:"from,omitempty"`
	ID     string `json:"id"`
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	Kind   string `json:"kind,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}
```

A push pointer covers exactly `Seq`. A compaction pointer covers `[From, Seq]`. The index also records `Frontier`, the highest `Seq` covered by any compaction pointer. A compaction WAL entry (`wal.KindCompaction`) carries `Range{From, To}`, `RefsAfter` (the absolute ref map at `To`) and one pack. Entry ids are deterministic, `cmp-<from>-<to>-<first 12 hex of pack sha>`, so re-running the same merge writes the same keys.

![Key layout and pointer staircase](../diagrams/key-layout.svg)

*Figure 1. Pointers tile `[1, last_seq]`. Older ranges are fewer, larger packs, recent pushes are small packs, and the frontier separates them. Bar heights are schematic.*

**Invariants.**

**C1 (tiling).** The pointers in `entries` tile `[1, last_seq]`: the first starts at 1, each starts at the previous `Seq + 1`, and the last ends at `last_seq`.

**C2 (state preservation).** Replaying the pointers in order from an empty repository yields refs equal to `index.refs` and a repository containing every object reachable from them. Compaction does not change `index.refs`.

**C3 (immutability before reference).** A compaction entry and its pack are fully uploaded under their final keys before any index references them.

## 3. The merge policy

Pointers are bucketed into tiers by pack size, and only the trailing run is considered:

```go
func (c *Compactor) tier(size int64) int {
	base, tb := c.BaseBytes, c.TierBits
	if base <= 0 {
		base = 4096
	}
	if tb <= 0 {
		tb = 2
	}
	return bits.Len64(uint64(size/base)) / tb
}
```

With the default `TierBits` of 2 each tier is four times larger than the previous one. `plan` walks back from the last pointer while the tier matches, and if the run has at least `MinMerge` (default 4) pointers it returns that range:

```go
t := c.tier(ptrs[n-1].Size)
i = n - 1
for i > 0 && c.tier(ptrs[i-1].Size) == t {
	i--
}
if n-i < c.minMerge() {
	return 0, 0, false
}
return i, n, true
```

`Compact` loops (at most 32 rounds), so a merge that fills a tier cascades: four tier-0 pointers become one pointer that may itself land beside three others of its new tier. The intended consequence, stated in the package comment, is that sizes form a staircase and each byte is rewritten O(log n) times, as opposed to a full snapshot that rewrites everything. That is a design argument, and we have **no measurement** of write amplification, so we do not quote any.

**Code and docs differ here.** D15 describes the merge rule as "while the last two pointers satisfy `size(prev) < 2 * size(next)`"; the code (and `docs/protocol.md`) use the tier rule above. We describe what the code does. The two rules are both size-tiered but not equivalent.

## 4. The merge step

`merge` computes what the merged entry must contain, uploads it, and swaps pointers with one CAS. In order:

1. Compute `before`, the ref map after replaying pointers up to `from-1`, and `after`, the ref map at `to`, by replaying the entries (compaction entries reset the map to their `RefsAfter`).
2. Sync the compactor's local replica, then build a pack of everything reachable from `after` that is not reachable from `before` (`git pack-objects --revs` with `^`-excluded tips).
3. Upload the pack, then the compaction entry (`Put`, deterministic keys).
4. In a CAS loop, reload the index and verify that exactly the planned group is still adjacent and unchanged, then replace it:

```go
for k, g := range group {
	if cur.Entries[pos+k].ID != g.ID {
		return false, 0, nil
	}
}
next := *cur
next.Entries = append(append(append([]index.Pointer(nil), cur.Entries[:pos]...), ptr), cur.Entries[pos+len(group):]...)
next.Frontier = max(cur.Frontier, to)
```

If the group is gone (someone else merged it) the compactor returns without error. If the CAS fails because a push landed, it reloads and retries the same check; a push appended behind the group does not invalidate it. `Refs` and `LastSeq` are copied unchanged.

## 5. Safety argument

**Claim K1 (tiling preserved).** After a successful merge, C1 holds.

*Sketch.* The group is a contiguous run `Entries[pos .. pos+k)` verified by id against the current index, and by C1 its pointers tile `[g0.Start(), gk.Seq]`. The replacement pointer has `From = g0.Start()` and `Seq = gk.Seq`, so it covers exactly the union. Pointers outside the group are unchanged. Pushes append at `last_seq + 1`, which keeps tiling. ∎

**Claim K2 (no acknowledged state is lost).** A successful merge changes neither `index.refs` nor `last_seq`, and replay of the new pointer list is equivalent to replay of the old one.

*Sketch.* Refs are carried through the CAS unmodified, so every acknowledged ref value remains in the index. For equivalence, take a replica holding the state after `from-1` (a fresh replica reaches it by replaying the earlier pointers, which is the induction hypothesis). Applying the old pointers `from..to` adds the objects introduced by those pushes and sets the refs step by step to `after`. Applying the merged pointer adds a pack containing `reachable(after) minus reachable(before)` and sets the refs to `after` absolutely, creating refs that exist in `after` and deleting any that do not (`applyEntry` does both). The replica already has `reachable(before)`, so after ingestion every tip of `after` is connected, which is what `verify` checks. ∎

This needs an assumption that we state explicitly: **A1, local repositories only add objects.** A replica that has applied past `from-1` may now have deleted refs, but the objects those refs reached stay in its object database, and the merged pack deliberately omits objects reachable before the range. If something pruned them (an aggressive `git gc --prune=now`, say), a straddling merged pointer could leave a tip disconnected, and `verify` would catch it and trigger a rebuild rather than serve it. Halyard's own local repack (`RepackLocal`) does not prune unreachable objects. Neither the assumption nor the fallback has a dedicated test.

**Straddling pointers.** A replica whose `applied_seq` lies inside a merged range, say 35 inside `[31, 41]`, takes the pointer in full:

```go
// Pointers that end beyond what we applied. A compaction pointer that
// straddles our position is applied in full: its pack only adds objects
// and its ref state is absolute, so re-applying covered entries is safe.
```

If instead the first needed pointer starts beyond `applied_seq + 1`, the replica cannot bridge the gap and rebuilds (`todo[0].Start() > st.AppliedSeq+1`). This is the same freshness machinery as post 3, with the replica diagram drawing both cases.

![Replica catch-up with pointers](../diagrams/replica-catchup.svg)

*Figure 2. A replica at `applied_seq = 35` takes the straddling pointer `[31, 41]` in full, then the push pointers after it.*

**Claim K3 (crash safety).** A compactor that stops at any point leaves the index unchanged or in the post-merge state, and no reader observes anything else.

*Sketch.* Before step 4 the index is untouched, and C3 means the uploaded entry and pack are unreachable garbage. The CAS is atomic, so the index is either old or new. A retry recomputes the same plan, derives the same entry id (the id includes a hash of the pack), and either reuses the leftover objects or finds the group already merged. ∎

**Claim K4 (deletion safety).** `Collect` never removes an object the current index references or one younger than the retention window.

*Sketch.* It loads the index, marks every pointer's entry and pack as live, then deletes unmarked entries older than `retention` and the packs only those entries referenced. A pack with no referring entry at all is kept, because it may belong to a push between its pack upload and its entry upload. A reader holding an older index may find that objects it wants are gone. That surfaces as `ErrNotFound`, and the materializer's `rebuildFresh` re-reads the index and rebuilds, up to four times, instead of serving a partial repository. ∎

K4 has a real caveat. `Collect` takes its live set from one read of the index, and later lists the store. A push that is staged and published between those two points looks unreferenced. It is protected only by the retention window, because its entry is younger than the cutoff. The tests run `Collect` with retention 0, which is safe there because no pushes are in flight, but with retention 0 under concurrent pushes this would not be safe. A production retention must exceed the longest stage-to-publish latency, and Halyard does not enforce a floor.

## 6. The tests

All of these are in `internal/compaction/compaction_test.go`.

**`TestGeometricMergeShortensLogAndRebuildMatches`** (K1, K2). It pushes 40 commits, compacting after each as the background loop would. It asserts `last_seq == 40`, at most 12 pointers, a nonzero frontier, and then walks the pointers checking that each `Start()` equals the previous `Seq + 1` and the last ends at 40 (C1). Finally a brand new replica rebuilds, `git fsck` passes, the head is correct, and the number of entries applied equals `len(idx.Entries)`, which is the O(pointers) restore cost.

**`TestCompactionPreservesBranchCreateAndDelete`** (K2, the absolute-refs argument). It creates `main`, creates `feature`, advances `main`, deletes `feature`, merges the whole range into one pointer with `MinMerge = 2` and a huge `BaseBytes` so all pointers fall in one tier, and asserts a fresh replica ends with exactly one ref, `main`, at the right commit. If refs were replayed incrementally from a compacted range without absolute state, the deletion would be easy to lose.

**`TestStaleReplicaRecoversAfterCompactionAndGC`** (straddle, K4). A replica syncs at seq 1, five more pushes arrive, they are merged, `Collect` deletes the old entries, another push arrives, and the stale replica syncs and must end at the head. The replica's position is inside the merged range, and the old objects no longer exist.

**`TestCrashBeforeIndexPublishLeavesRepoIntact`** (K3). A `storage.Faulty` rule fails every `putif` on `index.json`. The compaction errors, the index is asserted unchanged (`LastSeq`, number of entries, `Frontier == 0`), a fresh replica still rebuilds the exact head, and after clearing the rule a retry succeeds.

**`TestCompactionRacesWithPushes`** (K1, K2 under concurrency). Five rounds: a goroutine compacts four times while the main goroutine publishes twelve pushes, with `MinMerge = 2`. After both finish and `Collect` runs, `last_seq` must be 15 (nothing lost or duplicated) and a new replica must rebuild the exact head. This is a statistical check of the commutation argument, not a proof.

**`TestCollectKeepsRecentAndLiveObjects`** (K4). With a one hour retention nothing is deleted; with retention 0, after another push, something is, and a fresh replica still rebuilds.

## 7. What the tests do not show

- **Single tier.** Test packs are a few hundred bytes, below the 4096 byte default `BaseBytes`, so every pointer lands in tier 0 and the policy degenerates to "merge any trailing run of four". The tests exercise the merge mechanics and invariants well. They do **not** exercise cascading across tiers or the geometric staircase shape the diagrams draw, and the staircase in Figure 1 is schematic, not data from a run.
- **No write amplification, restore time or pack-count measurements.** `docs/benchmarks.md` does not exist and we quote nothing.
- **Concurrent `Collect` with live pushes** is not tested (see the K4 caveat).
- **Primary-only compaction** is a scheduling decision on nodes. Correctness does not depend on it, since the CAS group check tolerates two compactors, but there is no test that runs two at once.
- **The local-prune assumption A1** is untested.

## 8. Related work

*General background, not a claim about the article.* Size-tiered compaction is the standard policy of several log-structured merge tree stores: merge runs of similarly sized sorted files into one larger file, trading write amplification against read amplification. Git itself has a geometric repack mode that keeps pack sizes in a geometric progression. Halyard's variant differs in two ways that matter for correctness: the merge is a record in the replicated log and not a local file operation, and its atomic commit point is a CAS on a shared index, so replicas learn about it through the same freshness path as any push. Unlike an LSM tree there are no overwritten keys to resolve, because Git objects are immutable and the only mutable state, the refs, is carried absolutely by each compaction entry.

## 9. Limitations

Besides section 7: pointer ranges only merge when adjacent, so a long run of large pushes is never rewritten, which is the intended geometric behavior but means pack counts are bounded by policy and not by a hard limit. A compaction entry reads from the compactor's local replica, so a compactor must first catch up. Idempotent retries after compaction rely on `recent_ids` (256 ids), as described in post 2. Finally, we have not tested against S3, only against the in-memory store.

Previous: [post 4](04-testing-distributed-git-with-fault-injection.md). This is the end of the series.
