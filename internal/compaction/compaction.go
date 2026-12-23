// Package compaction keeps the WAL short with size-tiered (geometric)
// merging that is itself recorded in the log, and collects obsolete objects.
//
// Model. The index holds an ordered list of pointers. A pointer covers either
// one push or, after compaction, a contiguous range [from, to] of earlier
// pushes. Merging k adjacent pointers of similar size produces one pointer
// whose WAL entry carries one pack (the objects introduced by the range) and
// the absolute ref state at `to`. Sizes therefore form a geometric staircase
// (large old packs, small recent ones) and each byte is rewritten O(log n)
// times, unlike a full snapshot that rewrites the whole repository every time.
// The highest `to` of any compaction pointer is the compaction frontier.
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
package compaction

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/bits"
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
	// MinMerge is how many adjacent same-tier pointers trigger a merge
	// (default 4). MinEntries is accepted as a legacy alias.
	MinMerge   int
	MinEntries int
	// BaseBytes and TierBits define tiers: tier = bitlen(size/BaseBytes)/TierBits,
	// so with TierBits=2 each tier is 4x larger than the previous one.
	BaseBytes int64
	TierBits  int
	// RepackLocal also consolidates the local git packs after a merge.
	RepackLocal bool
}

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

// plan returns the half-open pointer range [i, j) to merge, or ok=false.
func (c *Compactor) plan(ptrs []index.Pointer) (i, j int, ok bool) {
	n := len(ptrs)
	if n < c.minMerge() {
		return 0, 0, false
	}
	t := c.tier(ptrs[n-1].Size)
	i = n - 1
	for i > 0 && c.tier(ptrs[i-1].Size) == t {
		i--
	}
	if n-i < c.minMerge() {
		return 0, 0, false
	}
	return i, n, true
}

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

	e := &wal.Entry{Repo: repo, Kind: wal.KindCompaction, Node: c.Node, CreatedAt: time.Now().UTC(),
		Range: &wal.Range{From: from, To: to}, RefsAfter: after}
	sum := "empty"
	if len(pack) > 0 {
		h := sha256.Sum256(pack)
		sha := hex.EncodeToString(h[:])
		sum = sha[:12]
		e.Pack = &wal.PackRef{Key: wal.PackKey(repo, sha), SHA256: sha, Size: int64(len(pack))}
		if _, err := c.Store.Put(ctx, e.Pack.Key, pack); err != nil {
			return false, 0, err
		}
	}
	e.ID = fmt.Sprintf("cmp-%d-%d-%s", from, to, sum)
	eb, err := e.Encode()
	if err != nil {
		return false, 0, err
	}
	ekey := wal.EntryKey(repo, e.ID)
	if _, err := c.Store.Put(ctx, ekey, eb); err != nil {
		return false, 0, err
	}
	ptr := index.Pointer{Seq: to, From: from, ID: e.ID, Key: ekey, Kind: string(wal.KindCompaction)}
	if e.Pack != nil {
		ptr.Size = e.Pack.Size
	}

	for attempt := 1; attempt <= 64; attempt++ {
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

// Collect deletes WAL entries and packs that the index no longer references
// and that are older than retention. It never deletes anything referenced by
// the index or by a recent orphan entry, and it only deletes packs that an
// expired entry referenced (a pack with no referrer at all might belong to a
// push between its pack upload and entry upload, so it is left alone).
func (c *Compactor) Collect(ctx context.Context, repo string, retention time.Duration) (deleted int, err error) {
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
	retainedPacks := map[string]bool{}
	walKeys, err := c.Store.List(ctx, "repos/"+repo+"/wal/")
	if err != nil {
		return 0, err
	}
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
				retainedPacks[e.Pack.Key] = true
			}
			continue
		}
		if e.Pack != nil {
			candidatePacks[e.Pack.Key] = true
		}
		if err := c.Store.Delete(ctx, k); err != nil {
			return deleted, err
		}
		deleted++
	}
	for k := range candidatePacks {
		if livePack[k] || retainedPacks[k] {
			continue
		}
		if err := c.Store.Delete(ctx, k); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}
