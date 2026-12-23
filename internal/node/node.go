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
	"sync"
	"sync/atomic"
	"time"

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
}

type Node struct {
	Cfg     Config
	Replica *materializer.Replica
	Refs    *refs.Manager
	Stats   Stats
	Lat     Latency
	log     *slog.Logger

	inflight atomic.Int64 // pushes between ref-transaction prepare and commit/abort
	hintCtx  context.Context
	gossip   *replication.Gossiper
	pending  sync.Map // repo -> struct{}: coalesces concurrent hint-triggered syncs
	known    sync.Map // repo -> struct{}: repos materialized here
	lastUsed sync.Map // repo -> time.Time of last request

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
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+){0,3}$`)

// ValidRepo rejects names that could escape the data directory.
func ValidRepo(name string) bool {
	return repoRe.MatchString(name) && !regexp.MustCompile(`(^|/)\.\.?(/|$)`).MatchString(name)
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
	n.Refs = &refs.Manager{Store: cfg.Store, Node: cfg.Name, Index: cfg.Index, OnStage: n.Lat.Stage.Observe, OnPublish: n.Lat.Publish.Observe}
	return n, nil
}

// SetDisabled makes the node reject traffic, simulating a dead process.
func (n *Node) SetDisabled(v bool) { n.mu.Lock(); n.disabled = v; n.mu.Unlock() }
func (n *Node) Disabled() bool     { n.mu.Lock(); defer n.mu.Unlock(); return n.disabled }

// Fresh brings the local repo up to date with the index (the pre-read check).
func (n *Node) Fresh(ctx context.Context, repo string) (*git.Repo, error) {
	unlock := n.Replica.Lock(repo)
	defer unlock()
	lr, res, err := n.Replica.Sync(ctx, repo)
	if err != nil {
		return nil, err
	}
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
	return lr, nil
}

// PushResult is the per-ref outcome of a push.
type PushResult struct {
	Failed    map[string]string // ref -> reason
	UnpackErr string
	Seq       uint64
}

// Push ingests a pack, durably stages and publishes the ref updates, then
// applies them locally. cmds are validated against the published index by CAS.
func (n *Node) Push(ctx context.Context, repo string, cmds []git.Command, pack []byte) (*PushResult, error) {
	start := time.Now()
	defer func() { d := time.Since(start); n.Stats.PushNanos.Add(int64(d)); n.Lat.Push.Observe(d) }()
	n.Stats.Pushes.Add(1)
	res := &PushResult{Failed: map[string]string{}}

	// 1. Fresh local view so thin packs resolve against current objects.
	lr, err := n.Fresh(ctx, repo)
	if err != nil {
		return nil, err
	}
	// An acknowledged-but-lost push retried by the client: every ref already
	// holds the requested value, so report success without publishing again.
	if cur, err := lr.Refs(ctx); err == nil && allApplied(cur, cmds) {
		n.log.Info("push already applied", "repo", repo)
		return res, nil
	}
	// 2. Ingest the pack locally (completes thin packs) and verify connectivity.
	var fixed []byte
	if len(pack) > 0 {
		path, err := lr.IndexPack(ctx, bytesReader(pack))
		if err != nil {
			res.UnpackErr = "index-pack failed"
			n.log.Warn("unpack failed", "repo", repo, "err", err)
			return res, nil
		}
		if fixed, err = os.ReadFile(path); err != nil {
			return nil, err
		}
	}
	var updates []wal.RefUpdate
	var tips []string
	for _, c := range cmds {
		updates = append(updates, wal.RefUpdate{Ref: c.Ref, Old: c.Old, New: c.New})
		if !wal.IsZero(c.New) {
			tips = append(tips, c.New)
		}
	}
	if err := lr.CheckConnected(ctx, tips); err != nil {
		res.UnpackErr = "missing necessary objects"
		return res, nil
	}
	// 3a. Prepare the reference transaction on the local repo: lock the refs
	// and verify old values, as git's own two-phase ref update. This
	// serializes same-node pushes and rejects stale clients early.
	changes := make([]git.RefChange, len(cmds))
	for i, c := range cmds {
		changes[i] = git.RefChange{Ref: c.Ref, Old: c.Old, New: c.New}
	}
	// The git helper process outlives request cancellation so that Abort can
	// always release the locks.
	n.inflight.Add(1)
	defer n.inflight.Add(-1)
	txn, err := lr.BeginRefTxn(context.WithoutCancel(ctx), changes)
	if err != nil && n.inflight.Load() == 1 && lr.RemoveStaleRefLocks() > 0 {
		// This is the only push in flight on this node, so a leftover lock file is residue
		// of a crashed process. Remove it and try once more.
		n.log.Warn("removed stale ref locks", "repo", repo)
		txn, err = lr.BeginRefTxn(context.WithoutCancel(ctx), changes)
	}
	if err != nil {
		n.Stats.PushConflicts.Add(1)
		for _, c := range cmds {
			res.Failed[c.Ref] = "stale info: ref changed or is locked"
		}
		return res, nil
	}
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
		if errors.As(err, &rc) {
			if alreadyApplied(rc, cmds) {
				// A retried push whose first attempt was published but not acknowledged.
				res.Seq = 0
				n.log.Info("push already applied", "repo", repo, "ref", rc.Ref)
			} else {
				n.Stats.PushConflicts.Add(1)
				for _, c := range cmds {
					res.Failed[c.Ref] = "stale info: ref was updated concurrently"
				}
				return res, nil
			}
		} else {
			n.Stats.PushErrors.Add(1)
			return nil, err
		}
	} else {
		res.Seq = r.Seq
		if n.gossip != nil {
			n.gossip.Broadcast(replication.Hint{Repo: repo, Seq: r.Seq, ETag: string(r.Version)})
		}
	}
	// 4. Commit the local transaction. Failure here does not undo the
	// acknowledged push: the next Fresh() call repairs the replica from the log.
	if txn != nil && err == nil && r != nil && !r.Duplicate {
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

func alreadyApplied(rc *index.RefConflict, cmds []git.Command) bool {
	for _, c := range cmds {
		if c.Ref == rc.Ref {
			return rc.Have == c.New
		}
	}
	return false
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
