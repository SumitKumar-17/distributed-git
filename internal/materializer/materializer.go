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
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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

	// Hook, if set, is called at named points of a rebuild. Tests use it to
	// act at a precise moment; it must not call back into the Replica.
	Hook func(stage string)
	// Grace is how long a replaced or evicted repository directory stays on
	// disk (renamed into Root/.trash) before it is deleted, so that a git
	// process that already started on it can finish against an intact copy.
	// Default 3s.
	Grace time.Duration

	mu    sync.Mutex // guards the maps below
	locks map[string]*sync.Mutex
	life  map[string]*sync.RWMutex
	gen   map[string]uint64
	seq   atomic.Uint64
}

// ErrBusy is returned by Evict when a lease is held on the repository.
var ErrBusy = errors.New("materializer: repository is in use")

const trashName = ".trash"

var tmpRe = regexp.MustCompile(`\.git\.new-\d+$`)

func (r *Replica) hook(stage string) {
	if r.Hook != nil {
		r.Hook(stage)
	}
}

// State is the replica's durable bookkeeping for one repository.
type State struct {
	AppliedSeq uint64          `json:"applied_seq"`
	ETag       storage.Version `json:"etag"`
	// Refs is the number of refs the index had when the replica last
	// verified. It lets the 304 fast path notice a repository that lost its
	// refs without running git (zero means unknown).
	Refs int `json:"refs,omitempty"`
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
	r := &Replica{Store: st, Root: root, Log: log, Grace: 3 * time.Second,
		locks: map[string]*sync.Mutex{}, life: map[string]*sync.RWMutex{}, gen: map[string]uint64{}}
	r.sweep()
	return r
}

// sweep removes residue of a previous process: trashed directories and
// half-built rebuild directories. Nothing in them is ever referenced.
func (r *Replica) sweep() {
	_ = os.RemoveAll(filepath.Join(r.Root, trashName))
	filepath.WalkDir(r.Root, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if tmpRe.MatchString(p) {
			os.RemoveAll(p)
			return filepath.SkipDir
		}
		if strings.HasSuffix(p, ".git") {
			return filepath.SkipDir
		}
		return nil
	})
}

func (r *Replica) lifeLock(repo string) *sync.RWMutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.life[repo]
	if !ok {
		l = &sync.RWMutex{}
		r.life[repo] = l
	}
	return l
}

// Gen is the repository's replacement generation. It changes whenever the
// directory is swapped for a rebuilt one, evicted or wiped.
func (r *Replica) Gen(repo string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen[repo]
}

func (r *Replica) bump(repo string) {
	r.mu.Lock()
	r.gen[repo]++
	r.mu.Unlock()
}

// RLock takes a shared lease on the repository directory and returns the
// release. While any lease is held the directory is neither replaced nor
// removed (rebuild swaps, eviction and wipe wait or give up), so a request
// can run several git processes against one stable directory. In-place
// catch-up (applying entries) is not blocked by leases. A lease holder must
// not call Sync, Rebuild or Lock while holding it.
func (r *Replica) RLock(repo string) func() {
	l := r.lifeLock(repo)
	l.RLock()
	return l.RUnlock
}

// discard moves a directory into the trash and deletes it after Grace.
func (r *Replica) discard(path string) error {
	trash := filepath.Join(r.Root, trashName)
	if err := os.MkdirAll(trash, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(trash, fmt.Sprintf("%d-%d", time.Now().UnixNano(), r.seq.Add(1)))
	if err := os.Rename(path, dst); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	time.AfterFunc(r.Grace, func() { os.RemoveAll(dst) })
	return nil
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
	if err == nil && !lr.Intact() {
		err = errors.New("repository directory is damaged")
	}
	if err != nil {
		st = State{} // no usable local repo means any recorded state is meaningless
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
		// A 304 proves the replica is current, not that its disk is intact.
		// A stat-level check catches a repository that lost its refs or
		// objects (half-removed by a disk fault or an external process)
		// without running git on the hot path.
		if st.Refs > 0 && (!lr.HasAnyRef() || !lr.HasAnyObjects()) {
			r.Log.Warn("replica current but its refs or objects vanished, rebuilding", "repo", repo, "applied", st.AppliedSeq)
			return r.rebuildFresh(ctx, repo, start)
		}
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
	if err := r.saveState(repo, State{AppliedSeq: idx.LastSeq, ETag: ver, Refs: len(idx.Refs)}); err != nil {
		return nil, res, err
	}
	res.Seq, res.Duration, res.PublishedAt = idx.LastSeq, time.Since(start), idx.UpdatedAt
	return lr, res, nil
}

// Rebuild replaces the local repository by one reconstructed from object
// storage alone. The deletion of the old the local repository and reconstructs it from object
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
	// The recorded state no longer describes what is on disk once a rebuild
	// starts; if the rebuild fails the next Sync must not trust it.
	_ = os.Remove(r.statePath(repo))
	// Build next to the live directory and swap it in atomically, so a
	// concurrent reader sees the old complete repository or the new complete
	// one, never an emptied or half-replayed directory.
	dir := r.dir(repo)
	tmp := fmt.Sprintf("%s.new-%d", dir, r.seq.Add(1))
	_ = os.RemoveAll(tmp)
	swapped := false
	defer func() {
		if !swapped {
			os.RemoveAll(tmp)
		}
	}()
	lr, err := git.Init(ctx, tmp)
	if err != nil {
		return nil, res, err
	}
	r.hook("rebuild:init")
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
	r.hook("rebuild:built")
	if err := r.swapIn(repo, tmp); err != nil {
		return nil, res, err
	}
	swapped = true
	lr = &git.Repo{Dir: dir}
	if err := r.saveState(repo, State{AppliedSeq: idx.LastSeq, ETag: ver, Refs: len(idx.Refs)}); err != nil {
		return nil, res, err
	}
	res.Seq, res.Duration, res.PublishedAt = idx.LastSeq, time.Since(start), idx.UpdatedAt
	r.Log.Info("repository materialized", "repo", repo, "seq", idx.LastSeq, "entries", res.Applied, "ms", res.Duration.Milliseconds())
	return lr, res, nil
}

// swapIn atomically replaces the live directory by tmp. It waits for leases.
func (r *Replica) swapIn(repo, tmp string) error {
	l := r.lifeLock(repo)
	l.Lock()
	defer l.Unlock()
	dir := r.dir(repo)
	if _, err := os.Lstat(dir); err == nil {
		if err := r.discard(dir); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	r.bump(repo)
	return nil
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

// Evict removes the local copy; it is rebuilt on next use. The directory is
// renamed away atomically (and deleted after Grace), so a concurrent reader
// sees the whole repository or none of it. It returns ErrBusy without doing
// anything when a lease is held. Callers must hold Lock(repo).
func (r *Replica) Evict(repo string) error {
	l := r.lifeLock(repo)
	if !l.TryLock() {
		return ErrBusy
	}
	defer l.Unlock()
	return r.removeLocked(repo)
}

func (r *Replica) removeLocked(repo string) error {
	_ = os.Remove(r.statePath(repo))
	err := r.discard(r.dir(repo))
	r.bump(repo)
	return err
}

// WipeAll removes every local repository, as if the disk was lost, safely
// against concurrent requests: it takes every known repository's lock and
// waits for leases, then renames each top level entry into the trash. Readers
// that already started finish against the trashed copy; later requests find
// nothing and rebuild from object storage.
func (r *Replica) WipeAll() error {
	r.mu.Lock()
	var names []string
	for n := range r.locks {
		names = append(names, n)
	}
	r.mu.Unlock()
	sort.Strings(names)
	for _, n := range names {
		unlock := r.Lock(n)
		defer unlock()
		l := r.lifeLock(n)
		l.Lock()
		defer l.Unlock()
		defer r.bump(n)
	}
	entries, err := os.ReadDir(r.Root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == trashName {
			continue
		}
		if err := r.discard(filepath.Join(r.Root, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

var _ = strings.TrimSpace

// Check verifies the local repository against the index it last synced to
// (refs equal and all objects reachable). It reports false for a missing or
// damaged repository. Callers must hold Lock(repo).
func (r *Replica) Check(ctx context.Context, repo string) (bool, error) {
	lr, err := git.Open(r.dir(repo))
	if err != nil || !lr.Intact() {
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
