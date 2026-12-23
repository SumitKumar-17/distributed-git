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
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n.Disabled() {
				continue
			}
			n.known.Range(func(k, _ any) bool {
				n.Stats.AntiEntropyRuns.Add(1)
				if _, err := n.Fresh(ctx, k.(string)); err != nil && ctx.Err() == nil {
					n.log.Warn("anti-entropy failed", "repo", k, "err", err)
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
