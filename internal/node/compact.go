package node

import (
	"context"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/compaction"
)

// CompactionConfig controls the background compaction loop.
type CompactionConfig struct {
	Every      time.Duration
	MinEntries int
	Retention  time.Duration
	// IsPrimary reports whether this node is the preferred compactor for repo
	// (rendezvous rank 0 among healthy nodes). Correctness never depends on it:
	// the index CAS makes concurrent compactors safe, merely wasteful.
	IsPrimary func(repo string) bool
}

// RunCompaction compacts repositories this node is primary for.
func (n *Node) RunCompaction(ctx context.Context, cfg CompactionConfig) {
	c := &compaction.Compactor{Store: n.Cfg.Store, Replica: n.Replica, Node: n.Cfg.Name, Log: n.log, MinEntries: cfg.MinEntries, RepackLocal: true}
	t := time.NewTicker(cfg.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if n.Disabled() {
			continue
		}
		for _, repo := range n.Repos() {
			if cfg.IsPrimary != nil && !cfg.IsPrimary(repo) {
				continue
			}
			start := time.Now()
			res, err := c.Compact(ctx, repo)
			switch {
			case err != nil:
				n.Stats.CompactionErrors.Add(1)
				n.log.Warn("compaction failed", "repo", repo, "err", err)
			case !res.Skipped:
				n.Stats.Compactions.Add(1)
				n.Stats.CompactNanos.Add(int64(time.Since(start)))
			}
			if _, err := c.Collect(ctx, repo, cfg.Retention); err != nil {
				n.log.Warn("collect failed", "repo", repo, "err", err)
			}
		}
	}
}
