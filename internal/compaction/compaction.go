// Package compaction folds the WAL prefix into a snapshot so that recovery
// replays a bounded number of entries, and collects obsolete objects.
//
// Safety argument (see docs/design-decisions.md D9):
//   - A snapshot at sequence N describes the repository state after entry N.
//     It is immutable and uploaded before it is referenced.
//   - The only mutation is a CAS on the index that sets snapshot=N and drops
//     pointers with seq <= N. Entries and refs after N are untouched, so a push
//     racing with compaction either lands before the CAS (and is retained,
//     since its seq > N or it forces a retry) or after it (and is appended to
//     the trimmed list). No acknowledged ref state is ever removed from the
//     index.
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
	"math/rand"
	"sort"
	"strings"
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
	// MinEntries is the number of indexed WAL entries that triggers compaction.
	MinEntries int
	// RepackLocal also consolidates the local git packs after a snapshot.
	RepackLocal bool
}

type Result struct {
	Skipped      bool
	SnapshotSeq  uint64
	EntriesDrop  int
	SnapshotSize int64
	Duration     time.Duration
}

func (c *Compactor) log() *slog.Logger {
	if c.Log == nil {
		return slog.Default()
	}
	return c.Log
}

// Compact creates a snapshot at the replica's current sequence and publishes
// it. It is safe to run concurrently with pushes and to crash at any point.
func (c *Compactor) Compact(ctx context.Context, repo string) (*Result, error) {
	start := time.Now()
	idx, _, err := index.Load(ctx, c.Store, repo)
	if err != nil {
		return nil, err
	}
	if len(idx.Entries) < max(c.MinEntries, 1) {
		return &Result{Skipped: true}, nil
	}

	// 1. Materialize at a known sequence N and verify it against the index.
	unlock := c.Replica.Lock(repo)
	lr, sres, err := c.Replica.Sync(ctx, repo)
	if err != nil {
		unlock()
		return nil, fmt.Errorf("compaction: materialize: %w", err)
	}
	seq := sres.Seq
	refs, err := lr.Refs(ctx)
	if err != nil {
		unlock()
		return nil, err
	}
	// The local state is only snapshot-worthy if it equals the index at seq.
	// Sync verified refs against the index version it caught up to, whose
	// LastSeq is seq.
	tips := make([]string, 0, len(refs))
	for _, sha := range refs {
		tips = append(tips, sha)
	}
	sort.Strings(tips)
	pack, err := lr.PackReachable(ctx, tips)
	unlock()
	if err != nil {
		return nil, err
	}

	// 2. Upload immutable snapshot objects. Idempotent keys; crash-safe.
	var pref *wal.PackRef
	if len(pack) > 0 {
		ps := sha256.Sum256(pack)
		pref = &wal.PackRef{Key: wal.PackKey(repo, hex.EncodeToString(ps[:])), SHA256: hex.EncodeToString(ps[:]), Size: int64(len(pack))}
		if _, err := c.Store.Put(ctx, pref.Key, pack); err != nil {
			return nil, err
		}
	}
	man := wal.Snapshot{Version: 1, Repo: repo, Seq: seq, Refs: refs, Pack: pref, CreatedAt: time.Now().UTC()}
	mb, err := json.Marshal(man)
	if err != nil {
		return nil, err
	}
	ms := sha256.Sum256(mb)
	sref := &index.SnapshotRef{Seq: seq, Key: wal.SnapshotKey(repo, seq, hex.EncodeToString(ms[:8])), SHA256: hex.EncodeToString(ms[:])}
	if _, err := c.Store.Put(ctx, sref.Key, mb); err != nil {
		return nil, err
	}

	// 3. Publish: CAS the index, retrying when pushes race with us.
	dropped := 0
	for attempt := 1; attempt <= 64; attempt++ {
		cur, ver, err := index.Load(ctx, c.Store, repo)
		if err != nil {
			return nil, err
		}
		if cur.Snapshot != nil && cur.Snapshot.Seq >= seq {
			return &Result{Skipped: true, SnapshotSeq: cur.Snapshot.Seq}, nil // someone compacted further
		}
		if seq > cur.LastSeq {
			return nil, errors.New("compaction: snapshot is ahead of the index (store regressed)")
		}
		next := *cur
		next.Snapshot = sref
		next.Entries = nil
		for _, p := range cur.Entries {
			if p.Seq > seq {
				next.Entries = append(next.Entries, p)
			} else {
				dropped++
			}
		}
		next.UpdatedAt, next.UpdatedBy = time.Now().UTC(), c.Node
		b, _ := json.Marshal(&next)
		if _, err := c.Store.PutIf(ctx, wal.IndexKey(repo), b, ver); err == nil {
			break
		} else if !errors.Is(err, storage.ErrPreconditionFailed) {
			return nil, err
		}
		dropped = 0
		select {
		case <-time.After(time.Duration(rand.Intn(10)+1) * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if attempt == 64 {
			return nil, index.ErrTooManyRetries
		}
	}
	if c.RepackLocal {
		u := c.Replica.Lock(repo)
		if lr, err := openLocal(c.Replica, repo); err == nil {
			if err := lr.RepackLocal(ctx); err != nil {
				c.log().Warn("local repack failed", "repo", repo, "err", err)
			}
		}
		u()
	}
	res := &Result{SnapshotSeq: seq, EntriesDrop: dropped, SnapshotSize: int64(len(pack)), Duration: time.Since(start)}
	c.log().Info("compacted", "repo", repo, "snapshot_seq", seq, "dropped", dropped, "ms", res.Duration.Milliseconds())
	return res, nil
}

// Collect deletes WAL entries, packs and snapshots that the index no longer
// references and that are older than retention. It never deletes an object
// referenced by the index, a retained entry or the current snapshot, and it
// only deletes packs that an expired entry or snapshot referenced (a pack
// with no referrer at all might belong to a push between its pack upload and
// entry upload, so it is left alone).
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
	liveSnap := ""
	if idx.Snapshot != nil {
		liveSnap = idx.Snapshot.Key
		if b, _, err := c.Store.Get(ctx, liveSnap); err == nil {
			var s wal.Snapshot
			if json.Unmarshal(b, &s) == nil && s.Pack != nil {
				livePack[s.Pack.Key] = true
			}
		} else {
			return 0, fmt.Errorf("collect: live snapshot unreadable: %w", err)
		}
	}
	cutoff := time.Now().Add(-retention)
	prefix := "repos/" + repo + "/"
	candidatePacks := map[string]bool{}
	retainedPacks := map[string]bool{}

	walKeys, err := c.Store.List(ctx, prefix+"wal/")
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
	snapKeys, err := c.Store.List(ctx, prefix+"snapshots/")
	if err != nil {
		return deleted, err
	}
	for _, k := range snapKeys {
		if k == liveSnap || !strings.HasSuffix(k, ".snap") {
			continue
		}
		b, _, err := c.Store.Get(ctx, k)
		if err != nil {
			continue
		}
		var s wal.Snapshot
		if json.Unmarshal(b, &s) != nil {
			continue
		}
		if s.CreatedAt.After(cutoff) {
			if s.Pack != nil {
				retainedPacks[s.Pack.Key] = true
			}
			continue
		}
		if s.Pack != nil {
			candidatePacks[s.Pack.Key] = true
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
