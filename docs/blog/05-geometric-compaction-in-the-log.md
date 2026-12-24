# Geometric compaction recorded in the log

*Halyard research notes, part 5 of 7*

**Abstract.** A write-ahead log that only grows makes restore cost grow with history, and a Git repository with thousands of tiny packs is slow to read. Halyard bounds both by merging a suffix of adjacent log pointers into one pointer whose WAL entry carries a single range pack and the absolute ref state at the end of the range. The merge is itself a log record, published with one CAS on the index, so it needs no new coordination mechanism. The rule that picks the suffix changed twice: a size tier rule shipped first and was replaced after a growth study showed the index growing linearly when pack sizes vary; the current suffix ratio rule has a proved bound on the number of pointers for any push size distribution. We state the invariants, give the safety argument that is also written in the header of `internal/compaction/compaction.go`, and map each claim to the tests that back it, including the policy tests that exercise 20000 pushes of eight size distributions. We also say where the tests fall short.

**Thesis.** If a compaction changes only the pointer list, replaces a group of adjacent pointers by one pointer covering exactly their union, and leaves `refs` and `last_seq` untouched, then it commutes with pushes under the index CAS and cannot remove any acknowledged state.

## 1. Problem and provenance

Replaying every push on restore costs time proportional to the number of pushes, and each push adds a pack that Git must consult. The article names both reasons for compacting (full restore replays all entries, and Git lookups slow as pack count grows), says only the primary compacts, and shows the result in a figure of geometrically decreasing local packs next to a frontier and an index listing in which compacted entries stand in for the range they cover. In our notes that figure is tagged [V] (`docs/research-notes.md`, section 9): the shape is visible, the policy is not. The article does not specify triggers, size parameters, how the frontier is stored, or how races with in-flight pushes are handled.

Everything below those lines is Halyard's own design (decision D15, with the deletion rules of D16): the merge rule, the entry format, the CAS protocol and the deletion rules. An earlier Halyard design (D9) rewrote a full snapshot of the repository each time. We replaced it because a full rewrite costs the size of the repository on every compaction.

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

A push pointer covers exactly `Seq`. A compaction pointer covers `[From, Seq]`. The index also records `Frontier`, the highest `Seq` covered by any compaction pointer. A compaction WAL entry (`wal.KindCompaction`) carries `Range{From, To}`, `RefsAfter` (the absolute ref map at `To`) and one pack. Entry ids are `cmp-<from>-<to>-<first 12 hex of pack sha>`, but since D16 the object keys carry an attempt stamp and a nonce, so re-running the same merge writes new keys and never rewrites an old one (post 6).

![Key layout and pointer staircase](../diagrams/key-layout.svg)

*Figure 1. Pointers tile `[1, last_seq]`. Older ranges are fewer, larger packs, recent pushes are small packs, and the frontier separates them. Bar heights are schematic.*

**Invariants.**

**C1 (tiling).** The pointers in `entries` tile `[1, last_seq]`: the first starts at 1, each starts at the previous `Seq + 1`, and the last ends at `last_seq`.

**C2 (state preservation).** Replaying the pointers in order from an empty repository yields refs equal to `index.refs` and a repository containing every object reachable from them. Compaction does not change `index.refs`.

**C3 (immutability before reference).** A compaction entry and its pack are fully uploaded under their final keys before any index references them.

## 3. The merge policy

The rule looks at the whole pointer list from the newest end. It finds the rightmost pointer `i` such that at least `MinMerge` (default 4) pointers start at `i` and the pack size of `i` is below `ratio` (default 1/3) times the total size of everything after it, and merges `[i, n)`:

```go
func (c *Compactor) plan(ptrs []index.Pointer) (i, j int, ok bool) {
	n, m := len(ptrs), c.minMerge()
	var tail int64
	for k := n - 1; k >= 0; k-- {
		if n-k >= m && float64(ptrs[k].Size) < c.ratio()*float64(tail) {
			return k, n, true
		}
		tail += ptrs[k].Size
	}
	return 0, 0, false
}
```

`Compact` loops (at most 32 rounds) until `plan` finds nothing, so one push can cascade. The merged pointer then has size equal to the whole tail plus the merged head, which is more than `ratio` times anything that is left behind it, so the staircase stays geometric.

![Suffix ratio compaction](../diagrams/compaction-staircase.svg)

*Figure 2. A worked example computed with the real rule on illustrative sizes (not measured data): after the newest push the oldest eligible pointer is the first 12, whose tail is 37 and 12 is less than 37/3, so nine pointers merge into one of size 49.*

**Why this rule.** After `Compact` returns, every pointer that has `MinMerge` or more pointers behind it holds at least `ratio` times its tail. So the tail sum grows by a factor `1 + ratio` for each pointer going left, and the number of pointers is at most `MinMerge + log_{1+ratio}(total bytes / smallest push)`, whatever the size distribution. Each merge rewrites the tail plus one pointer smaller than `ratio` times the tail, which gives logarithmic write amplification.

**History, and what the first two rules got wrong.** This is the third merge rule of D15, and the first two failed in ways that only the growth study showed.

1. The rule written in the first D15 text was "while the last two pointers satisfy `size(prev) < 2 * size(next)`". It bounds the pointers by log2 but merges about once per push. This was never the shipped code.
2. The shipped rule bucketed pointers into size tiers, `tier = bitlen(size / BaseBytes) / 2` (each tier four times larger), and merged the trailing run of four pointers of one tier. It merged rarely, which is what we wanted, but when pack sizes straddle a tier boundary the trailing run is never four long and the index grows linearly: 15263 pointers after 20000 pushes at lognormal sigma 0.3 in the planning simulation (`docs/protocol.md`), and 65 of 80 pointers with the real compactor at sigma 1.0. The earlier version of this post said "we have no measurement of write amplification" and described the tier code; the code and the numbers have since changed.
3. The suffix ratio rule keeps the `MinMerge` batching, has the proven bound above for any distribution, and measures as follows (quoted from `docs/protocol.md`, produced by `internal/compaction/growth_test.go`, which runs the planning rule with a merged pack equal to the sum of its parts): 8 to 57 pointers over 20000 pushes for identical, lognormal (sigma 0.3 to 2), bimodal, alternating, growing and shrinking sizes, against bounds of 39 to 98, and write amplification (rewritten bytes per pushed byte) of 6.0 at lognormal sigma 0.6, 4.8 to 6.7 across the workloads in the exploration run. With the real compactor and real git packs, the sigma 1.0 case that left 65 of 80 pointers now leaves 8 (`TestRealCompactorPointerCountWithVariedPackSizes`, which allows at most 25 after 80 pushes).

## 4. The merge step

`merge` computes what the merged entry must contain, uploads it, and swaps pointers with one CAS. In order:

1. Compute `before`, the ref map after replaying pointers up to `from-1`, and `after`, the ref map at `to`, by replaying the entries (compaction entries reset the map to their `RefsAfter`).
2. Sync the compactor's local replica, then build a pack of everything reachable from `after` that is not reachable from `before` (`git pack-objects --revs` with `^`-excluded tips).
3. Upload the pack, then the compaction entry (`Put`, under attempt keys stamped with the start of this attempt).
4. In a CAS loop, first check that the attempt is still younger than `MaxStageAge` (a merge that took longer is abandoned and a later round plans it again), then reload the index and verify that exactly the planned group is still adjacent and unchanged, then replace it:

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

*Figure 3. A replica at `applied_seq = 35` takes the straddling pointer `[31, 41]` in full, then the push pointers after it.*

**Claim K3 (crash safety).** A compactor that stops at any point leaves the index unchanged or in the post-merge state, and no reader observes anything else.

*Sketch.* Before step 4 the index is untouched, and C3 means the uploaded entry and pack are unreachable garbage. The CAS is atomic, so the index is either old or new. A retry recomputes the plan and writes a fresh attempt (new keys), or finds the group already merged; the abandoned attempt is garbage that `Collect` removes after the retention window. ∎

**Claim K4 (deletion safety).** `Collect` never removes an object the current index references or one younger than the retention window, and an object it may remove can no longer be published.

*Sketch.* It loads the index, marks every pointer's entry and pack as live, then deletes unmarked entries older than `retention` together with the pack only they referenced, and unreferenced packs whose own key stamp is past retention. It refuses a retention below `MinRetention` (15 minutes). Publishers refuse an entry older than `MaxStageAge` (5 minutes), compaction included, and keys are never rewritten, so an object past retention cannot be published and cannot be rewritten under the collector. A reader holding an older index may find that objects it wants are gone. That surfaces as `ErrNotFound`, and the materializer's `rebuildFresh` re-reads the index and rebuilds, up to four times, instead of serving a partial repository. ∎

The version of this post that preceded D16 carried a caveat here: `Collect` read the index once and listed the store later, a push staged in between was protected only by the retention window, and `Collect` enforced no floor. That caveat was a real race, found by the formal model and reproduced against the code; post 6 tells the story. What remains is a timing assumption, bounded clock skew and a CAS round trip inside the margin between the 5 and 15 minute settings, which is stated and not tested.

## 6. The tests

The first six are in `internal/compaction/compaction_test.go`.

**`TestGeometricMergeShortensLogAndRebuildMatches`** (K1, K2). It pushes 40 commits, compacting after each as the background loop would. It asserts `last_seq == 40`, at most 12 pointers, a nonzero frontier, and then walks the pointers checking that each `Start()` equals the previous `Seq + 1` and the last ends at 40 (C1). Finally a brand new replica rebuilds, `git fsck` passes, the head is correct, and the number of entries applied equals `len(idx.Entries)`, which is the O(pointers) restore cost.

**`TestCompactionPreservesBranchCreateAndDelete`** (K2, the absolute-refs argument). It creates `main`, creates `feature`, advances `main`, deletes `feature`, merges the whole range into one pointer with `MinMerge = 2` and a huge `Ratio` so the rule selects the whole range, and asserts a fresh replica ends with exactly one ref, `main`, at the right commit. If refs were replayed incrementally from a compacted range without absolute state, the deletion would be easy to lose.

**`TestStaleReplicaRecoversAfterCompactionAndGC`** (straddle, K4). A replica syncs at seq 1, five more pushes arrive, they are merged, `Collect` deletes the old entries, another push arrives, and the stale replica syncs and must end at the head. The replica's position is inside the merged range, and the old objects no longer exist.

**`TestCrashBeforeIndexPublishLeavesRepoIntact`** (K3). A `storage.Faulty` rule fails every `putif` on `index.json`. The compaction errors, the index is asserted unchanged (`LastSeq`, number of entries, `Frontier == 0`), a fresh replica still rebuilds the exact head, and after clearing the rule a retry succeeds.

**`TestCompactionRacesWithPushes`** (K1, K2 under concurrency). Five rounds: a goroutine compacts four times while the main goroutine publishes twelve pushes, with `MinMerge = 2`. After both finish and `Collect` runs, `last_seq` must be 15 (nothing lost or duplicated) and a new replica must rebuild the exact head. This is a statistical check of the commutation argument, not a proof.

**`TestCollectKeepsRecentAndLiveObjects`** (K4). With a one hour retention nothing is deleted; with an unsafe zero retention, after another push, something is, and a fresh replica still rebuilds. (Retention below the minimum now needs `Compactor.Unsafe`, which tests use; production code gets `ErrRetentionTooShort`.)

**`TestPolicyBoundsPointersForAnyPackSizeDistribution`**, **`TestPolicyWriteAmplification`** and **`TestRealCompactorPointerCountWithVariedPackSizes`** (`growth_test.go`, `real_growth_test.go`). The first pushes 20000 synthetic packs of each of eight size distributions through `plan` and fails if the pointer count ever exceeds the proven bound. The second fails above a write amplification of 12 (the measured value is about 6). The third runs the real compactor over 80 real commits of lognormal size at sigma 0.3 and 1.0 and rebuilds at the end. These replace the single tier limitation below.

## 7. What the tests do not show

- **The planning tests use a model of pack sizes.** `growth_test.go` treats a merged pack as the sum of its parts, which holds for disjoint object sets but not for real repositories where deltas and compression change sizes. The real compactor test covers only 80 pushes. The pointer bound is proved for the rule, not measured on production traffic.
- **No restore time, pack count or wall clock measurements.** Write amplification is counted in bytes by the planner, not measured as I/O. Restore time before and after compaction on a real repository is a pending benchmark; `docs/benchmarks.md` holds only exploratory runs on a loaded machine and we quote none of them.
- **Primary-only compaction** is a scheduling decision on nodes. Correctness does not depend on it, since the CAS group check tolerates two compactors, but there is no test that runs two at once against real packs (the formal model has up to two compactors at small bounds).
- **The local-prune assumption A1** is untested.
- **Clock skew** in the deadline and retention argument is assumed, not tested.

## 8. Related work

*General background, not a claim about the article.* Size-tiered compaction is the standard policy of several log-structured merge tree stores: merge runs of similarly sized sorted files into one larger file, trading write amplification against read amplification. Git itself has a geometric repack mode that keeps pack sizes in a geometric progression. Halyard's variant differs in two ways that matter for correctness: the merge is a record in the replicated log and not a local file operation, and its atomic commit point is a CAS on a shared index, so replicas learn about it through the same freshness path as any push. Unlike an LSM tree there are no overwritten keys to resolve, because Git objects are immutable and the only mutable state, the refs, is carried absolutely by each compaction entry.

## 9. Limitations

Besides section 7: pointer ranges only merge as a suffix, so a long run of large pushes is never rewritten, which is the intended geometric behavior. The bound on pointers is a function of the ratio of total bytes to the smallest push, so a repository with a few enormous pushes and many tiny ones has a larger bound than the headline numbers suggest. A compaction entry reads from the compactor's local replica, so a compactor must first catch up. Idempotent retries after compaction rely on `recent_ids` (256 ids), as described in post 2. Finally, we have not tested against S3, only against the in-memory store, and `MinMerge` and `ratio` are untuned beyond the growth tests.

Previous: [post 4](04-testing-distributed-git-with-fault-injection.md). Next: [post 6](06-garbage-collection-races-and-the-model-checker.md), on the garbage collection race that this design once had.
