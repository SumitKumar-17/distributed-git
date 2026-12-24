// Package compaction keeps the WAL short with size-tiered (geometric)
// merging that is itself recorded in the log, and collects obsolete objects.
//
// Model. The index holds an ordered list of pointers. A pointer covers either
// one push or, after compaction, a contiguous range [from, to] of earlier
// pushes. Merging k adjacent pointers (chosen by the suffix ratio rule, see
// plan) produces one pointer
// whose WAL entry carries one pack (the objects introduced by the range) and
// the absolute ref state at `to`. Sizes therefore form a geometric staircase
// (large old packs, small recent ones) and each byte is rewritten O(log n)
// times, unlike a full snapshot that rewrites the whole repository every time.
// The highest `to` of any compaction pointer is the compaction frontier.
//
// Pointers that carry no pack (ref-only pushes) count as MinWeight bytes when
// planning, so runs of them are merged too and the index stays bounded.
//
// Pointers that carry no pack (ref-only pushes) count as MinWeight bytes when
// planning, so runs of them are merged too and the index stays bounded.
//
// Safety argument (design D9/D15):
//   - The compaction entry and its pack are immutable and uploaded before they
//     are referenced.
//   - The only mutation is one CAS on the index that replaces pointers
//     [i..j] by the merged pointer, after verifying that exactly those
//     pointers are still adjacent in the current index. Pointers after j and
//     the ref map are untouched, so a racing push either lands first (the CAS
//     fails, we re-plan) or after (it is appended behind the merged pointer).
//     No acknowledged ref state leaves the index.
//   - Applying the merged pointer is equivalent to applying the range: the
//     pack contains exactly reachable(refs at to) minus reachable(refs at
//     from-1) and the ref state is absolute.
//   - Deletion happens strictly later (Collect), only for objects the index no
//     longer references and only after a retention window.
//
// Garbage collection safety (docs/protocol.md, "Garbage collection"). Every
// staged object has a key that is written exactly once (wal.Attempt), so
// Collect can never race a rewrite of a key it is deleting. A publisher
// refuses to publish an entry older than index.Options.MaxStageAge, and
// Collect refuses a retention below MinRetention (a multiple of that
// deadline), so an object old enough to be collected can no longer be
// published by a conforming client. The remaining assumption is bounded clock
// skew between clients and collectors, small against MinRetention. It is
// narrowed to one round trip by the pre-CAS existence check (refs.Manager
// enables index.Options.VerifyStaged by default; merge does the same check for
// its own entry and pack).
package compaction

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"sort"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/materializer"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

type Compactor struct {
	Store   storage.Store
	Replica *materializer.Replica
	Node    string
	Log     *slog.Logger
	// MinMerge is the fewest pointers a merge may combine (default 4). MinEntries is accepted as a legacy alias.
	MinMerge   int
	MinEntries int
	// Ratio is the suffix ratio of the merge rule (default 1/3), see plan.
	Ratio float64
	// BaseBytes and TierBits belonged to the old size tier rule and are
	// ignored; they remain so existing literals keep compiling.
	BaseBytes int64
	TierBits  int
	// RepackLocal also consolidates the local git packs after a merge.
	RepackLocal bool
	// MaxStageAge is the publish deadline for compaction entries (default
	// index.DefaultMaxStageAge): a merge that took longer is abandoned.
	MaxStageAge time.Duration
	// MinRetention is the smallest retention Collect accepts (default
	// DefaultMinRetention).
	MinRetention time.Duration
	// Unsafe lets Collect run with a retention below MinRetention. Tests
	// only: it voids the garbage collection safety argument.
	Unsafe bool
}

// DefaultMinRetention is three times index.DefaultMaxStageAge: the publish
// deadline plus room for clock skew, CAS latency and a slow Collect scan.
const DefaultMinRetention = 3 * index.DefaultMaxStageAge

// ErrRetentionTooShort is returned by Collect for a retention below the
// minimum, which could delete objects of a push that is still publishing.
var ErrRetentionTooShort = errors.New("compaction: retention below the safe minimum")

type Result struct {
	Skipped     bool
	Merges      int    // merge operations performed
	Merged      int    // pointers consumed by merges
	FrontierSeq uint64 // compaction frontier after the run
	PackBytes   int64  // bytes of merged packs written
	Duration    time.Duration
}

func (c *Compactor) log() *slog.Logger {
	if c.Log == nil {
		return slog.Default()
	}
	return c.Log
}

func (c *Compactor) minMerge() int {
	switch {
	case c.MinMerge > 0:
		return c.MinMerge
	case c.MinEntries > 1:
		return c.MinEntries
	}
	return 4
}

// ratio is the suffix ratio: a pointer smaller than ratio times everything
// after it violates the geometric invariant (default 1/3, so every pointer
// holds at least a quarter of itself plus its tail).
func (c *Compactor) ratio() float64 {
	if c.Ratio > 0 {
		return c.Ratio
	}
	return 1.0 / 3
}

// plan returns the half-open pointer range [i, j) to merge, or ok=false.
//
// Rule (suffix ratio, replaces the size tier rule, see D15): scanning from the
// newest pointer, find the rightmost i such that at least MinMerge pointers
// start at i and size(i) < ratio * (sum of the sizes after i); merge [i, n).
// After Compact returns, every pointer with MinMerge or more pointers behind
// it holds at least ratio times its tail, so the tail sum grows by 1+ratio per
// pointer going left and the index holds at most MinMerge + log_{1+ratio}(total
// bytes / smallest push) pointers whatever the push size distribution. The
// merge rewrites the tail plus one pointer smaller than ratio times the tail,
// so each byte is rewritten O(log n) times. Any contiguous range is a valid
// merge (see the safety argument above), so the rule is free to pick one.
//
// Sizes are floored at MinWeight (see weight). A pointer that adds no objects
// (ref moves to existing commits, branch or tag deletes) has pack size 0, and
// with raw sizes `0 < ratio*0` is false, so a run of them was never merged and
// the index grew without bound until a non-empty push arrived. With the floor
// every pointer weighs at least 1, the suffix of k empty pointers weighs k, and
// the rule merges them like any other run; the merged pointer again weighs 1,
// so n ref-only pushes settle at O(log n) pointers. The pointer count bound
// holds with "smallest push" read as MinWeight.
//
// Sizes are floored at MinWeight. A pointer that adds no objects (ref moves to
// existing commits, branch or tag deletes) has pack size 0, and with raw sizes
// `0 < ratio*0` is false, so a run of them was never merged and the index grew
// without bound until a non-empty push arrived. With the floor every pointer
// weighs at least 1, a suffix of k empty pointers weighs k, and the rule merges
// them like any other run; the merged pointer again weighs 1 (it carries no
// pack), so n ref-only pushes settle at O(log n) pointers. The pointer count
// bound holds with "smallest push" read as MinWeight.
func (c *Compactor) plan(ptrs []index.Pointer) (i, j int, ok bool) {
	n, m := len(ptrs), c.minMerge()
	var tail int64
	for k := n - 1; k >= 0; k-- {
		w := weight(ptrs[k].Size)
		if n-k >= m && float64(w) < c.ratio()*float64(tail) {
			return k, n, true
		}
		tail += w
	}
	return 0, 0, false
}

// MinWeight is the least size, in bytes, a pointer counts as when planning.
const MinWeight = 1

func weight(size int64) int64 { return max(size, MinWeight) }

// Compact merges until the geometric invariant holds. It is safe to run
// concurrently with pushes and other compactors, and to crash at any point.
func (c *Compactor) Compact(ctx context.Context, repo string) (*Result, error) {
	start := time.Now()
	res := &Result{}
	for round := 0; round < 32; round++ {
		idx, _, err := index.Load(ctx, c.Store, repo)
		if err != nil {
			return nil, err
		}
		res.FrontierSeq = idx.Frontier
		i, j, ok := c.plan(idx.Entries)
		if !ok {
			break
		}
		done, bytes, err := c.merge(ctx, repo, idx, i, j)
		if err != nil {
			return nil, err
		}
		if done {
			res.Merges++
			res.Merged += j - i
			res.PackBytes += bytes
			res.FrontierSeq = max(res.FrontierSeq, idx.Entries[j-1].Seq)
		}
	}
	res.Skipped = res.Merges == 0
	res.Duration = time.Since(start)
	if !res.Skipped {
		c.log().Info("compacted", "repo", repo, "merges", res.Merges, "pointers", res.Merged, "frontier", res.FrontierSeq, "ms", res.Duration.Milliseconds())
	}
	return res, nil
}

// refsThrough replays pointers up to and including seq (a pointer boundary).
func (c *Compactor) refsThrough(ctx context.Context, idx *index.Index, seq uint64) (map[string]string, error) {
	refs := map[string]string{}
	for _, p := range idx.Entries {
		if p.Seq > seq {
			break
		}
		e, err := wal.Load(ctx, c.Store, p.Key)
		if err != nil {
			return nil, err
		}
		if e.Kind == wal.KindCompaction {
			refs = map[string]string{}
			for k, v := range e.RefsAfter {
				refs[k] = v
			}
			continue
		}
		for _, u := range e.RefUpdates {
			if wal.IsZero(u.New) {
				delete(refs, u.Ref)
			} else {
				refs[u.Ref] = u.New
			}
		}
	}
	return refs, nil
}

func values(m map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range m {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// merge replaces idx.Entries[i:j] by one compaction pointer.
func (c *Compactor) merge(ctx context.Context, repo string, idx *index.Index, i, j int) (done bool, packBytes int64, err error) {
	group := append([]index.Pointer(nil), idx.Entries[i:j]...)
	from, to := group[0].Start(), group[len(group)-1].Seq

	before, err := c.refsThrough(ctx, idx, from-1)
	if err != nil {
		return false, 0, err
	}
	after, err := c.refsThrough(ctx, idx, to)
	if err != nil {
		return false, 0, err
	}

	// Objects come from the local replica, brought up to date first.
	unlock := c.Replica.Lock(repo)
	lr, _, err := c.Replica.Sync(ctx, repo)
	if err != nil {
		unlock()
		return false, 0, fmt.Errorf("compaction: materialize: %w", err)
	}
	pack, err := lr.PackRange(ctx, values(after), values(before))
	unlock()
	if err != nil {
		return false, 0, err
	}

	at := wal.NewAttempt()
	e := &wal.Entry{Repo: repo, Kind: wal.KindCompaction, Node: c.Node, CreatedAt: at.Stamp,
		Range: &wal.Range{From: from, To: to}, RefsAfter: after}
	sum := "empty"
	if len(pack) > 0 {
		h := sha256.Sum256(pack)
		sha := hex.EncodeToString(h[:])
		sum = sha[:12]
		e.Pack = &wal.PackRef{Key: wal.AttemptPackKey(repo, sha, at), SHA256: sha, Size: int64(len(pack))}
		if _, err := c.Store.Put(ctx, e.Pack.Key, pack); err != nil {
			return false, 0, err
		}
	}
	e.ID = fmt.Sprintf("cmp-%d-%d-%s", from, to, sum)
	eb, err := e.Encode()
	if err != nil {
		return false, 0, err
	}
	ekey := wal.AttemptEntryKey(repo, e.ID, at)
	e.Key = ekey
	if _, err := c.Store.Put(ctx, ekey, eb); err != nil {
		return false, 0, err
	}
	ptr := index.Pointer{Seq: to, From: from, ID: e.ID, Key: ekey, Kind: string(wal.KindCompaction)}
	if e.Pack != nil {
		ptr.Size = e.Pack.Size
	}

	maxAge := c.MaxStageAge
	if maxAge == 0 {
		maxAge = index.DefaultMaxStageAge
	}
	// Same defense as index.Options.VerifyStaged for pushes: with a skewed
	// clock another collector may already have deleted our staged objects.
	for _, k := range []string{ekey, packKey(e)} {
		if k == "" {
			continue
		}
		if ok, err := index.Exists(ctx, c.Store, k); err != nil {
			return false, 0, err
		} else if !ok {
			return false, 0, nil // collected under us: a later round merges again
		}
	}
	for attempt := 1; attempt <= 64; attempt++ {
		if time.Since(at.Stamp) > maxAge {
			return false, 0, nil // past the publish deadline: Collect may take it; a later round merges again
		}
		cur, ver, err := index.Load(ctx, c.Store, repo)
		if err != nil {
			return false, 0, err
		}
		pos := -1
		for k, p := range cur.Entries {
			if p.ID == group[0].ID {
				pos = k
				break
			}
		}
		if pos < 0 || pos+len(group) > len(cur.Entries) {
			return false, 0, nil // someone else already merged this range
		}
		for k, g := range group {
			if cur.Entries[pos+k].ID != g.ID {
				return false, 0, nil
			}
		}
		next := *cur
		next.Entries = append(append(append([]index.Pointer(nil), cur.Entries[:pos]...), ptr), cur.Entries[pos+len(group):]...)
		next.Frontier = max(cur.Frontier, to)
		next.UpdatedAt, next.UpdatedBy = time.Now().UTC(), c.Node
		b, _ := json.Marshal(&next)
		if _, err := c.Store.PutIf(ctx, wal.IndexKey(repo), b, ver); err == nil {
			if c.RepackLocal {
				u := c.Replica.Lock(repo)
				if lr, err := openLocal(c.Replica, repo); err == nil {
					if err := lr.RepackLocal(ctx); err != nil {
						c.log().Warn("local repack failed", "repo", repo, "err", err)
					}
				}
				u()
			}
			return true, ptr.Size, nil
		} else if !errors.Is(err, storage.ErrPreconditionFailed) {
			return false, 0, err
		}
		select {
		case <-time.After(time.Duration(rand.Intn(10)+1) * time.Millisecond):
		case <-ctx.Done():
			return false, 0, ctx.Err()
		}
	}
	return false, 0, index.ErrTooManyRetries
}

func packKey(e *wal.Entry) string {
	if e.Pack == nil {
		return ""
	}
	return e.Pack.Key
}

// Collect deletes WAL entries and packs that the index no longer references
// and that are older than retention. It never deletes anything referenced by
// the index or by a recent orphan entry.
//
// Soundness. Objects written by this version have attempt keys (wal.Attempt):
// the key is written once, its stamp is in the key, its content is immutable.
// "Expired" is therefore a stable verdict, and the deletion needs no
// conditional or revalidating step: a conforming publisher stops publishing an
// entry MaxStageAge after its stamp, and retention is at least MinRetention,
// so nothing Collect deletes can still become referenced. A pack is deleted
// only with the entry that names it, or, when no entry names it, once its own
// stamp is past retention (a client that died between pack and entry upload).
//
// Legacy objects (deterministic keys from earlier versions) may be rewritten
// by a retry, so their entry is read again right before deletion; that narrows
// but cannot close the race. They age out once no writer produces them.
func (c *Compactor) Collect(ctx context.Context, repo string, retention time.Duration) (deleted int, err error) {
	min := c.MinRetention
	if min == 0 {
		min = DefaultMinRetention
	}
	if retention < min && !c.Unsafe {
		return 0, fmt.Errorf("%w: %s < %s", ErrRetentionTooShort, retention, min)
	}
	// List first, then read the index: an entry published after the index
	// read was staged within MaxStageAge, hence not older than retention.
	walKeys, err := c.Store.List(ctx, "repos/"+repo+"/wal/")
	if err != nil {
		return 0, err
	}
	packKeys, err := c.Store.List(ctx, "repos/"+repo+"/packs/")
	if err != nil {
		return 0, err
	}
	idx, _, err := index.Load(ctx, c.Store, repo)
	if err != nil {
		return 0, err
	}
	liveEntry := map[string]bool{}
	livePack := map[string]bool{}
	for _, p := range idx.Entries {
		liveEntry[p.Key] = true
		e, err := wal.Load(ctx, c.Store, p.Key)
		if err != nil {
			return 0, fmt.Errorf("collect: live entry %s unreadable: %w", p.Key, err)
		}
		if e.Pack != nil {
			livePack[e.Pack.Key] = true
		}
	}
	cutoff := time.Now().Add(-retention)
	candidatePacks := map[string]bool{}
	referencedPacks := map[string]bool{} // named by some entry that is not being deleted
	for _, k := range walKeys {
		if liveEntry[k] {
			continue
		}
		e, err := wal.Load(ctx, c.Store, k)
		if err != nil {
			continue // unreadable orphan: leave it for inspection
		}
		if e.CreatedAt.After(cutoff) {
			if e.Pack != nil {
				referencedPacks[e.Pack.Key] = true
			}
			continue
		}
		if _, stamped := wal.StagedAt(k); !stamped {
			// Legacy key: re-read, the key may have been rewritten since the listing.
			again, err := wal.Load(ctx, c.Store, k)
			if err != nil || again.CreatedAt.After(cutoff) {
				if err == nil && again.Pack != nil {
					referencedPacks[again.Pack.Key] = true
				}
				continue
			}
		}
		if e.Pack != nil {
			candidatePacks[e.Pack.Key] = true
		}
		if err := c.Store.Delete(ctx, k); err != nil {
			return deleted, err
		}
		deleted++
	}
	// Orphan packs: no entry names them, and their own stamp is past retention.
	for _, k := range packKeys {
		if livePack[k] || referencedPacks[k] || candidatePacks[k] {
			continue
		}
		if at, ok := wal.StagedAt(k); ok && at.Before(cutoff) {
			candidatePacks[k] = true
		}
	}
	for k := range candidatePacks {
		if livePack[k] || referencedPacks[k] {
			continue
		}
		if err := c.Store.Delete(ctx, k); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}
