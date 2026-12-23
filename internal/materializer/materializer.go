// Package materializer maintains disposable local bare repositories from the
// durable state in object storage: it catches replicas up by replaying WAL
// entries, verifies them against the index, and rebuilds them from scratch
// (snapshot plus WAL) when they are missing, stale beyond repair or corrupt.
package materializer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

type Replica struct {
	Store storage.Store
	Root  string // local directory holding <repo>.git and <repo>.state.json
	Log   *slog.Logger

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// State is the replica's durable bookkeeping for one repository.
type State struct {
	AppliedSeq uint64          `json:"applied_seq"`
	ETag       storage.Version `json:"etag"`
}

type SyncResult struct {
	Seq      uint64
	Applied  int  // entries applied during this call
	Fresh    bool // 304: nothing to do
	Rebuilt  bool
	Duration time.Duration
	// PublishedAt is when the index version we caught up to was written.
	PublishedAt time.Time
}

var ErrCorrupt = errors.New("materializer: local repository does not match the index after rebuild")

func New(st storage.Store, root string, log *slog.Logger) *Replica {
	if log == nil {
		log = slog.Default()
	}
	return &Replica{Store: st, Root: root, Log: log, locks: map[string]*sync.Mutex{}}
}

// Lock serializes local mutation of one repository and returns the unlock.
func (r *Replica) Lock(repo string) func() {
	r.mu.Lock()
	l, ok := r.locks[repo]
	if !ok {
		l = &sync.Mutex{}
		r.locks[repo] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (r *Replica) dir(repo string) string {
	return filepath.Join(r.Root, filepath.FromSlash(repo)+".git")
}
func (r *Replica) statePath(repo string) string {
	return filepath.Join(r.Root, filepath.FromSlash(repo)+".state.json")
}

func (r *Replica) LoadState(repo string) State {
	var s State
	if b, err := os.ReadFile(r.statePath(repo)); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

func (r *Replica) saveState(repo string, s State) error {
	p := r.statePath(repo)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Sync brings the local repository to the latest published state and
// verifies it. Callers must hold Lock(repo). This is the freshness check
// performed before serving any read: a 304 from the index costs one
// conditional GET.
func (r *Replica) Sync(ctx context.Context, repo string) (*git.Repo, SyncResult, error) {
	return r.sync(ctx, repo, 0)
}

// maxSyncRetries bounds how often a failed apply or verification is retried
// against a freshly read index before the replica is declared damaged.
// Concurrent pushes on the same node briefly hold ref locks and commit their
// local reference transaction after the index CAS, so a single failed
// attempt is expected under load and is not evidence of corruption.
const maxSyncRetries = 3

func (r *Replica) sync(ctx context.Context, repo string, depth int) (*git.Repo, SyncResult, error) {
	start := time.Now()
	res := SyncResult{}
	lr, err := git.Open(r.dir(repo))
	st := r.LoadState(repo)
	if err != nil {
		st = State{} // no local repo means any recorded state is meaningless
		lr = nil
	}
	if lr == nil {
		// No local repository: unconditional read, then build from scratch.
		idx, ver, err := index.Load(ctx, r.Store, repo)
		if err != nil {
			return nil, res, err
		}
		return r.rebuild(ctx, repo, idx, ver, start)
	}
	idx, ver, nm, err := index.LoadIfChanged(ctx, r.Store, repo, st.ETag)
	if err != nil {
		return nil, res, err
	}
	if nm {
		res.Fresh, res.Seq, res.Duration = true, st.AppliedSeq, time.Since(start)
		return lr, res, nil
	}
	if idx.LastSeq < st.AppliedSeq {
		r.Log.Warn("replica ahead of index, rebuilding", "repo", repo, "applied", st.AppliedSeq, "last_seq", idx.LastSeq)
		return r.rebuild(ctx, repo, idx, ver, start)
	}
	// Pointers that end beyond what we applied. A compaction pointer that
	// straddles our position is applied in full: its pack only adds objects
	// and its ref state is absolute, so re-applying covered entries is safe.
	var todo []index.Pointer
	for _, p := range idx.Entries {
		if p.Seq > st.AppliedSeq {
			todo = append(todo, p)
		}
	}
	if st.AppliedSeq < idx.LastSeq && (len(todo) == 0 || todo[0].Start() > st.AppliedSeq+1) {
		return r.rebuildFresh(ctx, repo, start) // gap: needed entries are gone
	}
	for _, p := range todo {
		if err := r.applyEntry(ctx, lr, repo, p); err != nil {
			// The index we hold may be outdated (entries compacted and
			// collected since we read it), so rebuild from a fresh read.
			if depth < maxSyncRetries {
				time.Sleep(time.Duration(15<<depth) * time.Millisecond)
				return r.sync(ctx, repo, depth+1)
			}
			r.Log.Warn("apply failed, rebuilding", "repo", repo, "seq", p.Seq, "err", err)
			return r.rebuildFresh(ctx, repo, start)
		}
		st.AppliedSeq = p.Seq
		res.Applied++
		// ETag is deliberately not advanced until the whole catch-up verifies.
		if err := r.saveState(repo, State{AppliedSeq: st.AppliedSeq}); err != nil {
			return nil, res, err
		}
	}
	if err := r.verify(ctx, lr, idx); err != nil {
		if depth < maxSyncRetries {
			time.Sleep(time.Duration(15<<depth) * time.Millisecond)
			return r.sync(ctx, repo, depth+1)
		}
		r.Log.Warn("verification failed, rebuilding", "repo", repo, "err", err)
		return r.rebuildFresh(ctx, repo, start)
	}
	if err := r.saveState(repo, State{AppliedSeq: idx.LastSeq, ETag: ver}); err != nil {
		return nil, res, err
	}
	res.Seq, res.Duration, res.PublishedAt = idx.LastSeq, time.Since(start), idx.UpdatedAt
	return lr, res, nil
}

// Rebuild deletes the local repository and reconstructs it from object
// storage alone.
func (r *Replica) Rebuild(ctx context.Context, repo string) (*git.Repo, SyncResult, error) {
	return r.rebuildFresh(ctx, repo, time.Now())
}

// rebuildFresh reads the index again and rebuilds, retrying a few times when
// a concurrent compaction removes objects out from under the replay.
func (r *Replica) rebuildFresh(ctx context.Context, repo string, start time.Time) (*git.Repo, SyncResult, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		idx, ver, err := index.Load(ctx, r.Store, repo)
		if err != nil {
			return nil, SyncResult{}, err
		}
		lr, res, err := r.rebuild(ctx, repo, idx, ver, start)
		if err == nil || !errors.Is(err, storage.ErrNotFound) {
			return lr, res, err
		}
		lastErr = err
	}
	return nil, SyncResult{}, lastErr
}

func (r *Replica) rebuild(ctx context.Context, repo string, idx *index.Index, ver storage.Version, start time.Time) (*git.Repo, SyncResult, error) {
	res := SyncResult{Rebuilt: true}
	_ = os.Remove(r.statePath(repo))
	if err := os.RemoveAll(r.dir(repo)); err != nil {
		return nil, res, err
	}
	lr, err := git.Init(ctx, r.dir(repo))
	if err != nil {
		return nil, res, err
	}
	var applied uint64
	for _, p := range idx.Entries {
		if p.Seq <= applied {
			continue
		}
		if p.Start() > applied+1 {
			return nil, res, fmt.Errorf("materializer: gap in WAL: have %d, next pointer starts at %d", applied, p.Start())
		}
		if err := r.applyEntry(ctx, lr, repo, p); err != nil {
			return nil, res, fmt.Errorf("materializer: replay seq %d: %w", p.Seq, err)
		}
		applied = p.Seq
		res.Applied++
	}
	if err := r.verify(ctx, lr, idx); err != nil {
		return nil, res, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if err := r.saveState(repo, State{AppliedSeq: idx.LastSeq, ETag: ver}); err != nil {
		return nil, res, err
	}
	res.Seq, res.Duration, res.PublishedAt = idx.LastSeq, time.Since(start), idx.UpdatedAt
	r.Log.Info("repository materialized", "repo", repo, "seq", idx.LastSeq, "entries", res.Applied, "ms", res.Duration.Milliseconds())
	return lr, res, nil
}

func (r *Replica) ingestPack(ctx context.Context, lr *git.Repo, p *wal.PackRef) error {
	data, _, err := r.Store.Get(ctx, p.Key)
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != p.SHA256 {
		return fmt.Errorf("pack %s checksum mismatch", p.Key)
	}
	_, err = lr.IndexPack(ctx, bytes.NewReader(data))
	return err
}

// applyEntry is idempotent: re-applying an entry whose refs already hold the
// new values is a no-op, which makes crash recovery between steps safe.
func (r *Replica) applyEntry(ctx context.Context, lr *git.Repo, repo string, p index.Pointer) error {
	e, err := wal.Load(ctx, r.Store, p.Key)
	if err != nil {
		return err
	}
	var tips []string
	for _, u := range e.RefUpdates {
		if !wal.IsZero(u.New) {
			tips = append(tips, u.New)
		}
	}
	for _, sha := range e.RefsAfter {
		tips = append(tips, sha)
	}
	// Skip the download when the objects are already present and connected
	// (for example on the node that accepted the push).
	if e.Pack != nil && (len(tips) == 0 || lr.CheckConnected(ctx, tips) != nil) {
		if err := r.ingestPack(ctx, lr, e.Pack); err != nil {
			return err
		}
	}
	cur, err := lr.Refs(ctx)
	if err != nil {
		return err
	}
	if e.Kind == wal.KindCompaction {
		// Absolute ref state: set every ref, delete the ones that vanished.
		for ref, sha := range e.RefsAfter {
			if cur[ref] != sha {
				if err := lr.UpdateRef(ctx, ref, sha, cur[ref]); err != nil {
					return fmt.Errorf("ref %s: %w", ref, err)
				}
			}
		}
		for ref, have := range cur {
			if _, keep := e.RefsAfter[ref]; !keep {
				if err := lr.UpdateRef(ctx, ref, wal.ZeroSHA, have); err != nil {
					return fmt.Errorf("ref %s: %w", ref, err)
				}
			}
		}
		return nil
	}
	for _, u := range e.RefUpdates {
		have := cur[u.Ref]
		switch {
		case have == u.New, wal.IsZero(have) && wal.IsZero(u.New):
			continue
		}
		if err := lr.UpdateRef(ctx, u.Ref, u.New, have); err != nil {
			return fmt.Errorf("ref %s: %w", u.Ref, err)
		}
	}
	return nil
}

// verify checks that local refs equal the index and all objects are present.
func (r *Replica) verify(ctx context.Context, lr *git.Repo, idx *index.Index) error {
	got, err := lr.Refs(ctx)
	if err != nil {
		return err
	}
	if len(got) != len(idx.Refs) {
		return fmt.Errorf("ref count: local %d, index %d", len(got), len(idx.Refs))
	}
	var tips []string
	for ref, sha := range idx.Refs {
		if got[ref] != sha {
			return fmt.Errorf("ref %s: local %s, index %s", ref, got[ref], sha)
		}
		tips = append(tips, sha)
	}
	if err := lr.CheckConnected(ctx, tips); err != nil {
		return fmt.Errorf("connectivity: %w", err)
	}
	return nil
}

// Dir returns the local repository path (it may not exist yet).
func (r *Replica) Dir(repo string) string { return r.dir(repo) }

// Evict removes the local copy; it is rebuilt on next use.
func (r *Replica) Evict(repo string) error {
	_ = os.Remove(r.statePath(repo))
	return os.RemoveAll(r.dir(repo))
}

var _ = strings.TrimSpace

// Check verifies the local repository against the index it last synced to
// (refs equal and all objects reachable). It reports false for a missing or
// damaged repository. Callers must hold Lock(repo).
func (r *Replica) Check(ctx context.Context, repo string) (bool, error) {
	lr, err := git.Open(r.dir(repo))
	if err != nil {
		return false, nil
	}
	idx, _, err := index.Load(ctx, r.Store, repo)
	if err != nil {
		return false, err
	}
	st := r.LoadState(repo)
	if st.AppliedSeq != idx.LastSeq {
		return true, nil // not at the latest version; Sync will handle it
	}
	return r.verify(ctx, lr, idx) == nil, nil
}
