package node

import (
	"context"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/replication"
)

func (n *Node) recordLag(d time.Duration) {
	n.Stats.LagLastNanos.Store(int64(d))
	n.Stats.LagSumNanos.Add(int64(d))
	n.Stats.LagCount.Add(1)
	for {
		m := n.Stats.LagMaxNanos.Load()
		if int64(d) <= m || n.Stats.LagMaxNanos.CompareAndSwap(m, int64(d)) {
			return
		}
	}
}

// AttachGossip wires hint delivery into catch-up and publication into
// broadcast. ctx bounds background work started by hints.
func (n *Node) AttachGossip(ctx context.Context, g *replication.Gossiper) {
	n.gossip = g
	n.hintCtx = ctx
}

// HandleHint is the gossip callback. Hints only trigger a verified catch-up;
// they are never trusted as state.
func (n *Node) HandleHint(h replication.Hint) {
	if n.Disabled() {
		return
	}
	if _, ok := n.known.Load(h.Repo); !ok {
		return // not replicating this repo here; it will be materialized on first read
	}
	if n.Replica.LoadState(h.Repo).AppliedSeq >= h.Seq {
		return
	}
	if _, busy := n.pending.LoadOrStore(h.Repo, struct{}{}); busy {
		return // a catch-up is already in flight and will observe the latest index
	}
	n.Stats.HintsActed.Add(1)
	go func() {
		defer n.pending.Delete(h.Repo)
		ctx, cancel := context.WithTimeout(n.hintCtx, 30*time.Second)
		defer cancel()
		if _, err := n.Fresh(ctx, h.Repo); err != nil {
			n.log.Warn("hint catch-up failed", "repo", h.Repo, "err", err)
		}
	}()
}

// RunAntiEntropy periodically verifies every locally held repository against
// the index (one conditional GET each). It makes the system converge even if
// every gossip datagram is lost.
func (n *Node) RunAntiEntropy(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	tick := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick++
			if n.Disabled() {
				continue
			}
			n.known.Range(func(k, _ any) bool {
				n.Stats.AntiEntropyRuns.Add(1)
				if _, err := n.Fresh(ctx, k.(string)); err != nil && ctx.Err() == nil {
					n.log.Warn("anti-entropy failed", "repo", k, "err", err)
				}
				// A 304 proves currency, not disk integrity, so also scrub now and then.
				if tick%n.scrubEvery() == 0 {
					if _, err := n.Scrub(ctx, k.(string)); err != nil && ctx.Err() == nil {
						n.log.Warn("scrub failed", "repo", k, "err", err)
					}
				}
				return ctx.Err() == nil
			})
		}
	}
}

// Repos lists repositories materialized on this node.
func (n *Node) Repos() []string {
	var out []string
	n.known.Range(func(k, _ any) bool { out = append(out, k.(string)); return true })
	return out
}

// Scrub verifies a local repository against the index at the version it
// claims to be at: refs equal the index and every reachable object exists.
// A conditional GET (304) proves the local copy is current, not that its disk
// content is intact, so integrity needs this separate check. On failure the
// repository is rebuilt from object storage. It returns whether it rebuilt.
func (n *Node) Scrub(ctx context.Context, repo string) (rebuilt bool, err error) {
	unlock := n.Replica.Lock(repo)
	defer unlock()
	ok, err := n.Replica.Check(ctx, repo)
	if err != nil {
		return false, err
	}
	if ok {
		return false, nil
	}
	n.log.Warn("scrub found corruption, rebuilding", "repo", repo)
	if _, _, err := n.Replica.Rebuild(ctx, repo); err != nil {
		return true, err
	}
	n.Stats.Rebuilds.Add(1)
	n.Stats.ScrubRepairs.Add(1)
	return true, nil
}

func (n *Node) scrubEvery() int {
	if n.Cfg.ScrubEveryTicks > 0 {
		return n.Cfg.ScrubEveryTicks
	}
	return 15
}

// touch records read or write activity for idle eviction.
func (n *Node) touch(repo string) { n.lastUsed.Store(repo, time.Now()) }

// RunEviction removes local copies of repositories idle for longer than
// idle. They are rematerialized from the WAL on the next request, which is
// what lets a node hold only a warm cache of its repositories.
func (n *Node) RunEviction(ctx context.Context, idle, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n.EvictIdle(idle)
	}
}

// EvictIdle evicts repositories idle for at least idle and returns the count.
func (n *Node) EvictIdle(idle time.Duration) int {
	evicted := 0
	n.known.Range(func(k, _ any) bool {
		repo := k.(string)
		v, ok := n.lastUsed.Load(repo)
		if ok && time.Since(v.(time.Time)) < idle {
			return true
		}
		if n.pushesActive(repo) > 0 {
			return true // a push of this repository is in flight
		}
		unlock := n.Replica.Lock(repo)
		defer unlock()
		if err := n.Replica.Evict(repo); err == nil {
			n.known.Delete(repo)
			n.lastUsed.Delete(repo)
			n.Stats.Evictions.Add(1)
			evicted++
		}
		return true
	})
	return evicted
}
