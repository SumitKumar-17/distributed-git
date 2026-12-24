// Package node is a storage node: it serves the Git smart HTTP protocol from
// a disposable local repository and routes every write through the WAL and
// index so that object storage remains the source of truth.
package node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/SumitKumar-17/distributed-git/internal/metrics"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/materializer"
	"github.com/SumitKumar-17/distributed-git/internal/refs"
	"github.com/SumitKumar-17/distributed-git/internal/replication"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

type Config struct {
	Name         string
	Store        storage.Store
	DataDir      string
	Log          *slog.Logger
	MaxPushBytes int64
	// ScrubEveryTicks runs an integrity scrub every N anti-entropy ticks (default 15).
	ScrubEveryTicks int
	Index           index.Options
	// PushLockWait bounds how long a push waits for an earlier push to the
	// same ref on this node (default 30s).
	PushLockWait time.Duration
	// NoVerifyStaged disables the pre-CAS existence check of staged objects
	// (refs.Manager.NoVerifyStaged). Only the chaos mutation tests set it, to
	// plant a lost write bug the check would otherwise defend against.
	NoVerifyStaged bool
}

type Node struct {
	Cfg     Config
	Replica *materializer.Replica
	Refs    *refs.Manager
	Stats   Stats
	Lat     Latency
	log     *slog.Logger

	gate     pushGate
	refLocks refLocks
	hintCtx  context.Context
	gossip   *replication.Gossiper
	pending  sync.Map // repo -> struct{}: coalesces concurrent hint-triggered syncs
	known    sync.Map // repo -> struct{}: repos materialized here
	lastUsed sync.Map // repo -> time.Time of last request

	// TestHook, if set, is called at named points of Push (tests only).
	TestHook func(stage string)

	mu       sync.Mutex
	disabled bool // simulated failure: reject all requests (used by test harness)
}

// Stats are process counters exposed in Prometheus text format.
// Latency histograms, exposed on /metrics.
type Latency struct {
	Push, Sync, Stage, Publish *metrics.Histogram
}

type Stats struct {
	LagLastNanos, LagMaxNanos, LagSumNanos, LagCount                     atomic.Int64
	HintsActed, AntiEntropyRuns                                          atomic.Int64
	Pushes, PushConflicts, PushErrors, Fetches, Syncs, Rebuilds, Fresh   atomic.Int64
	PushNanos, SyncNanos                                                 atomic.Int64
	Compactions, CompactionErrors, CompactNanos, ScrubRepairs, Evictions atomic.Int64
	PushRetries, PushRejected                                            atomic.Int64
}

// ErrRetryable marks a failure that happened before anything was published:
// the client may retry the same push unchanged.
var ErrRetryable = errors.New("node: retryable: push not published")

var repoRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+){0,3}$`)

var segBad = regexp.MustCompile(`\.new-\d+`)

// ValidRepo rejects names that could escape the data directory or nest local
// state (repository directories, state files, rebuild temporaries, the trash
// and the empty repository) inside another repository's directory: no segment
// may end in .git, .lock or .state.json, equal .trash or .empty, or contain
// .new-<digits>. Names under a service endpoint prefix (auth.ReservedRepo)
// are refused too.
func ValidRepo(name string) bool {
	if !repoRe.MatchString(name) || auth.ReservedRepo(name) {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		switch {
		case seg == "." || seg == ".." || seg == ".trash" || seg == ".empty":
			return false
		case strings.HasSuffix(seg, ".git"), strings.HasSuffix(seg, ".lock"), strings.HasSuffix(seg, ".state.json"):
			return false
		case segBad.MatchString(seg):
			return false
		}
	}
	return true
}

func New(cfg Config) (*Node, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.MaxPushBytes == 0 {
		cfg.MaxPushBytes = 1 << 30
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, err
	}
	log := cfg.Log.With("node", cfg.Name)
	n := &Node{Cfg: cfg, log: log}
	n.Replica = materializer.New(cfg.Store, cfg.DataDir, log)
	n.Lat = Latency{Push: metrics.NewHistogram(nil), Sync: metrics.NewHistogram(nil), Stage: metrics.NewHistogram(nil), Publish: metrics.NewHistogram(nil)}
	n.Refs = &refs.Manager{Store: cfg.Store, Node: cfg.Name, Index: cfg.Index, NoVerifyStaged: cfg.NoVerifyStaged, OnStage: n.Lat.Stage.Observe, OnPublish: n.Lat.Publish.Observe}
	return n, nil
}

// SetDisabled makes the node reject traffic, simulating a dead process.
func (n *Node) SetDisabled(v bool) { n.mu.Lock(); n.disabled = v; n.mu.Unlock() }
func (n *Node) Disabled() bool     { n.mu.Lock(); defer n.mu.Unlock(); return n.disabled }

// Fresh brings the local repo up to date with the index (the pre-read check).
// The returned handle is not protected against the directory being replaced
// afterwards (scrub repair, eviction, wipe): the replacement is atomic, so a
// later git call sees the old complete repository, the new complete one, or an
// error, never a half-built one. Callers that run several git processes on
// the handle should use Acquire instead.
func (n *Node) Fresh(ctx context.Context, repo string) (*git.Repo, error) {
	lr, _, err := n.fresh(ctx, repo)
	return lr, err
}

func (n *Node) fresh(ctx context.Context, repo string) (*git.Repo, uint64, error) {
	unlock := n.Replica.Lock(repo)
	defer unlock()
	lr, res, err := n.Replica.Sync(ctx, repo)
	if err != nil {
		return nil, 0, err
	}
	gen := n.Replica.Gen(repo)
	n.Stats.Syncs.Add(1)
	n.Stats.SyncNanos.Add(int64(res.Duration))
	n.Lat.Sync.Observe(res.Duration)
	if res.Fresh {
		n.Stats.Fresh.Add(1)
	}
	if res.Rebuilt {
		n.Stats.Rebuilds.Add(1)
	}
	n.known.Store(repo, struct{}{})
	n.touch(repo)
	if res.Applied > 0 && !res.PublishedAt.IsZero() {
		n.recordLag(time.Since(res.PublishedAt))
	}
	return lr, gen, nil
}

// Acquire is Fresh plus a lease: until release is called the repository is
// not evicted or wiped by this node, and a directory replaced by a rebuild
// (scrub repair, catch-up fallback) is kept on disk until the lease is
// released. A rebuild does not wait for leases, so several git processes run
// by one lease holder may see the old directory and then the new one; both
// are complete repositories. A holder that needs one stable directory for
// several processes must check Replica.Gen (see prepare). The holder must not
// call Fresh, Scrub or anything else that takes the replica lock before
// release. Wipe waits for leases; eviction skips a leased repository.
func (n *Node) Acquire(ctx context.Context, repo string) (*git.Repo, func(), error) {
	lr, _, rel, err := n.acquire(ctx, repo)
	return lr, rel, err
}

// acquire is Acquire that also returns the replacement generation the lease
// was taken at.
func (n *Node) acquire(ctx context.Context, repo string) (*git.Repo, uint64, func(), error) {
	for i := 0; i < 8; i++ {
		lr, gen, err := n.fresh(ctx, repo)
		if err != nil {
			return nil, 0, nil, err
		}
		rel := n.Replica.RLock(repo)
		if n.Replica.Gen(repo) == gen {
			var once sync.Once
			return lr, gen, func() { once.Do(rel) }, nil
		}
		rel() // replaced between the freshness check and the lease: check again
	}
	return nil, 0, nil, fmt.Errorf("%w: repository kept being replaced", ErrRetryable)
}

// PushResult is the per-ref outcome of a push.
type PushResult struct {
	Failed    map[string]string // ref -> reason
	UnpackErr string
	Seq       uint64
}

// pushAttempts bounds how often the local preparation of one push is redone
// when the local replica proves unusable (replaced, damaged) or the ref
// transaction cannot be prepared although the index agrees with the client.
const pushAttempts = 4

// prepared is the outcome of the local part of a push (steps 1 to 3a). The
// lease on the local directory is already released: the prepared transaction
// holds only its own ref locks, and a replacement of the directory during the
// index CAS merely turns the later local commit into a no-op that the next
// catch-up repairs from the log.
type prepared struct {
	txn   *git.RefTxn
	fixed []byte
	res   *PushResult // final result, when the push ends here
	retry bool
	cause error
}

// validateCommands checks everything a client controls before any state is
// touched. A non-nil result rejects the whole push (atomic, like git's own
// all-or-nothing report for a malformed request).
func validateCommands(cmds []git.Command) *PushResult {
	reasons := make([]string, len(cmds))
	seen := map[string]bool{}
	bad := false
	for i, c := range cmds {
		switch {
		case wal.ValidRefName(c.Ref) != nil:
			reasons[i] = "invalid ref name"
		case wal.ValidSHA(c.Old) != nil || wal.ValidSHA(c.New) != nil:
			reasons[i] = "invalid object id"
		case seen[c.Ref]:
			reasons[i] = "multiple updates for one ref"
		}
		seen[c.Ref] = true
		if reasons[i] != "" {
			bad = true
		}
	}
	if !bad {
		return nil
	}
	res := &PushResult{Failed: map[string]string{}}
	for i, c := range cmds {
		if reasons[i] != "" {
			res.Failed[c.Ref] = reasons[i]
		}
	}
	for _, c := range cmds {
		if _, ok := res.Failed[c.Ref]; !ok {
			res.Failed[c.Ref] = "push rejected: another command in it is invalid"
		}
	}
	return res
}

// Push ingests a pack, durably stages and publishes the ref updates, then
// applies them locally. cmds are validated against the published index by CAS.
//
// Everything before publication is local and side effect free for the rest of
// the system. A failure there is either a genuine conflict (the index holds a
// different value than the client's old value) or a retryable error
// (ErrRetryable): the push was not published and may be re-sent unchanged. A
// ref transaction that cannot be prepared while the index agrees with the
// client is never reported as a conflict.
//
// Pushes to the same ref of the same repository are serialized in this
// process (refs are locked in sorted order for multi-ref pushes), so a push
// that races another on this node waits for it and then conflicts cleanly
// instead of failing to lock the ref in the local repository.
func (n *Node) Push(ctx context.Context, repo string, cmds []git.Command, pack []byte) (*PushResult, error) {
	start := time.Now()
	defer func() { d := time.Since(start); n.Stats.PushNanos.Add(int64(d)); n.Lat.Push.Observe(d) }()
	n.Stats.Pushes.Add(1)
	cmds = append([]git.Command(nil), cmds...)
	for i := range cmds {
		if cmds[i].Old == "" {
			cmds[i].Old = wal.ZeroSHA
		}
	}
	if res := validateCommands(cmds); res != nil {
		n.log.Warn("push rejected: invalid command", "repo", repo, "commands", len(cmds))
		n.Stats.PushRejected.Add(1)
		return res, nil
	}
	names := make([]string, len(cmds))
	for i, c := range cmds {
		names[i] = c.Ref
	}
	unlockRefs, err := n.lockRefs(ctx, repo, names)
	if err != nil {
		n.Stats.PushErrors.Add(1)
		return nil, err
	}
	defer unlockRefs()
	// Counts pushes of this repository, including their local transaction: it
	// is what makes "only push in flight" decisions (stale lock removal,
	// eviction) safe.
	defer n.beginPush(repo)()

	var updates []wal.RefUpdate
	var tips []string
	changes := make([]git.RefChange, len(cmds))
	for i, c := range cmds {
		updates = append(updates, wal.RefUpdate{Ref: c.Ref, Old: c.Old, New: c.New})
		changes[i] = git.RefChange{Ref: c.Ref, Old: c.Old, New: c.New}
		if !wal.IsZero(c.New) {
			tips = append(tips, c.New)
		}
	}
	var p prepared
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			n.Stats.PushRetries.Add(1)
			if err := sleepCtx(ctx, time.Duration(5<<attempt)*time.Millisecond); err != nil {
				return nil, err
			}
		}
		p = n.prepare(ctx, repo, cmds, changes, tips, pack)
		if !p.retry {
			break
		}
		if attempt+1 >= pushAttempts {
			n.Stats.PushErrors.Add(1)
			return nil, fmt.Errorf("%w: %v", ErrRetryable, p.cause)
		}
	}
	if p.res != nil {
		return p.res, nil
	}
	if p.txn == nil && p.cause != nil {
		return nil, p.cause
	}
	txn, fixed := p.txn, p.fixed
	res := &PushResult{Failed: map[string]string{}}
	// 3b. Durable staging and atomic publication (the acknowledgement point).
	id, err := newID()
	if err != nil {
		txn.Abort()
		return nil, err
	}
	r, err := n.Refs.Commit(ctx, refs.Request{Repo: repo, ID: id, Pack: fixed, Updates: updates})
	if err != nil {
		txn.Abort()
		var rc *index.RefConflict
		if !errors.As(err, &rc) {
			n.Stats.PushErrors.Add(1)
			return nil, err
		}
		// The CAS rejected the push. It is acknowledged anyway only when the
		// log already holds every one of its updates (a retried push whose
		// first attempt was published but not acknowledged); one matching ref
		// among several is not enough.
		idx, _, ierr := index.Load(ctx, n.Cfg.Store, repo)
		if ierr != nil {
			n.Stats.PushErrors.Add(1)
			return nil, fmt.Errorf("%w: conflict re-check failed: %v", ErrRetryable, ierr)
		}
		if !allApplied(idx.Refs, cmds) {
			n.Stats.PushConflicts.Add(1)
			for _, c := range cmds {
				res.Failed[c.Ref] = "stale info: ref was updated concurrently"
			}
			return res, nil
		}
		n.log.Info("push already applied", "repo", repo, "ref", rc.Ref)
	} else {
		res.Seq = r.Seq
		if n.gossip != nil {
			n.gossip.Broadcast(replication.Hint{Repo: repo, Seq: r.Seq, ETag: string(r.Version)})
		}
	}
	// 4. Commit the local transaction. Failure here does not undo the
	// acknowledged push: the next Fresh() call repairs the replica from the log.
	if err == nil && r != nil && !r.Duplicate {
		if cerr := txn.Commit(); cerr != nil {
			n.log.Warn("local ref commit failed", "repo", repo, "err", cerr)
		}
	} else {
		txn.Abort()
	}
	if _, err := n.Fresh(ctx, repo); err != nil {
		n.log.Warn("post-publish local apply failed", "repo", repo, "err", err)
	}
	return res, nil
}

// prepare runs steps 1 to 3a of a push under a lease on the local repository.
// The lease is released before it returns: a rebuild may replace the
// directory at any moment, which every step below tolerates by checking the
// replacement generation and retrying.
func (n *Node) prepare(ctx context.Context, repo string, cmds []git.Command, changes []git.RefChange, tips []string, pack []byte) prepared {
	// 1. Fresh local view so thin packs resolve against current objects.
	lr, gen, release, err := n.acquire(ctx, repo)
	if err != nil {
		if errors.Is(err, ErrRetryable) {
			return prepared{retry: true, cause: err}
		}
		return prepared{cause: err}
	}
	defer release()
	replaced := func() bool { return n.Replica.Gen(repo) != gen }
	// An acknowledged-but-lost push retried by the client: every ref already
	// holds the requested value, so report success without publishing again.
	if cur, err := lr.Refs(ctx); err == nil && allApplied(cur, cmds) {
		n.log.Info("push already applied", "repo", repo)
		return prepared{res: &PushResult{Failed: map[string]string{}}}
	}
	n.hook("push:acquired")
	// 2. Ingest the pack locally (completes thin packs) and verify connectivity.
	var fixed []byte
	if len(pack) > 0 {
		path, err := lr.IndexPackStrict(ctx, bytesReader(pack))
		if err != nil {
			if replaced() || n.damaged(ctx, repo, lr) {
				return prepared{retry: true, cause: err}
			}
			n.log.Warn("unpack failed", "repo", repo, "err", err)
			return prepared{res: &PushResult{Failed: map[string]string{}, UnpackErr: "index-pack failed"}}
		}
		if fixed, err = os.ReadFile(path); err != nil {
			if os.IsNotExist(err) {
				return prepared{retry: true, cause: err}
			}
			return prepared{cause: err}
		}
	}
	if err := lr.CheckConnected(ctx, tips); err != nil {
		if replaced() || n.damaged(ctx, repo, lr) {
			return prepared{retry: true, cause: err}
		}
		return prepared{res: &PushResult{Failed: map[string]string{}, UnpackErr: "missing necessary objects"}}
	}
	// 3a. Prepare the reference transaction on the local repo: lock the refs
	// and verify old values, as git's own two-phase ref update. This
	// rejects stale clients early.
	n.hook("push:before-prepare")
	// The git helper process outlives request cancellation so that Abort can
	// always release the locks.
	txn, err := lr.BeginRefTxn(context.WithoutCancel(ctx), changes)
	if err == nil {
		n.hook("push:prepared")
		return prepared{txn: txn, fixed: fixed}
	}
	// Not prepared. Nothing was published. Decide between a genuine
	// conflict and local trouble by asking the index, not the local disk.
	idx, _, ierr := index.Load(ctx, n.Cfg.Store, repo)
	if ierr != nil {
		return prepared{retry: true, cause: fmt.Errorf("prepare failed (%v) and the index is unreadable: %w", err, ierr)}
	}
	if !indexAgrees(idx, cmds) {
		n.Stats.PushConflicts.Add(1)
		res := &PushResult{Failed: map[string]string{}}
		for _, c := range cmds {
			res.Failed[c.Ref] = "stale info: ref changed or is locked"
		}
		return prepared{res: res}
	}
	n.log.Warn("ref transaction not prepared although the index agrees, retrying", "repo", repo, "err", err)
	release() // clearStaleLocks takes the replica lock, which a lease holder must not
	n.clearStaleLocks(repo)
	return prepared{retry: true, cause: err}
}

// damaged reports whether the repository directory was removed or emptied
// under the caller (as opposed to the request itself being bad). A repository
// that is intact but holds no objects is damaged only if the index says it
// should hold some: an empty repository receiving its first (bad) push is
// simply empty.
func (n *Node) damaged(ctx context.Context, repo string, lr *git.Repo) bool {
	if !lr.Intact() {
		return true
	}
	if lr.HasAnyObjects() {
		return false
	}
	idx, _, err := index.Load(ctx, n.Cfg.Store, repo)
	if err != nil {
		return true // cannot tell: retry rather than blame the client
	}
	return idx.LastSeq > 0 || len(idx.Refs) > 0
}

// indexAgrees reports whether the index holds every command's old value.
func indexAgrees(idx *index.Index, cmds []git.Command) bool {
	for _, c := range cmds {
		have := idx.Refs[c.Ref]
		if have == "" {
			have = wal.ZeroSHA
		}
		old := c.Old
		if old == "" {
			old = wal.ZeroSHA
		}
		if have != old {
			return false
		}
	}
	return true
}

// clearStaleLocks removes leftover ref lock files, but only when this is the
// only push in flight on the repository (new pushes wait until it is done)
// and no catch-up is running (it takes the replica lock), so a lock file can
// only be residue of a crashed process.
func (n *Node) clearStaleLocks(repo string) {
	unlock := n.Replica.Lock(repo)
	defer unlock()
	n.exclusivePush(repo, func() {
		if lr, err := git.Open(n.Replica.Dir(repo)); err == nil && lr.RemoveStaleRefLocks() > 0 {
			n.log.Warn("removed stale ref locks", "repo", repo)
		}
	})
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (n *Node) hook(stage string) {
	if n.TestHook != nil {
		n.TestHook(stage)
	}
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("node: id: %w", err)
	}
	return "push-" + hex.EncodeToString(b[:]), nil
}

// allApplied reports whether every command's target value is already current.
func allApplied(cur map[string]string, cmds []git.Command) bool {
	for _, c := range cmds {
		have, ok := cur[c.Ref]
		if wal.IsZero(c.New) {
			if ok {
				return false
			}
			continue
		}
		if !ok || have != c.New {
			return false
		}
	}
	return true
}
