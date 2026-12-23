package integration

import (
	"context"
	. "github.com/SumitKumar-17/distributed-git/internal/testkit"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func seedReplicas(t *testing.T, c *Cluster, repo string, names ...string) (work string) {
	work = t.TempDir()
	MustGit(t, work, "init", "-q", "-b", "main")
	MustGit(t, work, "remote", "add", "origin", c.URL(names[0], repo))
	Commit(t, work, "seed", "0")
	MustGit(t, work, "push", "-q", "origin", "main")
	for _, n := range names[1:] { // materialize on the other nodes
		MustGit(t, t.TempDir(), "clone", "-q", c.URL(n, repo), filepath.Join(t.TempDir(), "x"))
	}
	return work
}

func TestGossipAcceleratesReplication(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := NewCluster(t, storage.NewMemory(), "n1", "n2", "n3")
	c.EnableGossip(ctx)
	w := seedReplicas(t, c, "o/r", "n1", "n2", "n3")
	Commit(t, w, "f", "1")
	MustGit(t, w, "push", "-q", "origin", "main")
	for _, n := range []string{"n2", "n3"} {
		if !c.WaitSeq(n, "o/r", 2, 2*time.Second) {
			t.Fatalf("%s did not converge through gossip", n)
		}
		if c.Nodes[n].Stats.HintsActed.Load() == 0 {
			t.Fatalf("%s converged without acting on a hint", n)
		}
	}
}

func TestAllGossipLostAntiEntropyStillConverges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := NewCluster(t, storage.NewMemory(), "n1", "n2")
	gs := c.EnableGossip(ctx)
	gs["n2"].SetFaults(1, 0, 0) // n2 drops every datagram
	w := seedReplicas(t, c, "o/r", "n1", "n2")
	go c.Nodes["n2"].RunAntiEntropy(ctx, 50*time.Millisecond)
	Commit(t, w, "f", "1")
	MustGit(t, w, "push", "-q", "origin", "main")
	if !c.WaitSeq("n2", "o/r", 2, 3*time.Second) {
		t.Fatal("anti-entropy failed to repair a replica that lost all gossip")
	}
	if gs["n2"].Dropped.Load() == 0 {
		t.Fatal("test did not exercise loss")
	}
}

func TestReadsAreFreshEvenWithoutGossip(t *testing.T) {
	c := NewCluster(t, storage.NewMemory(), "n1", "n2") // no gossip at all
	w := seedReplicas(t, c, "o/r", "n1", "n2")
	h := Commit(t, w, "f", "1")
	MustGit(t, w, "push", "-q", "origin", "main")
	dst := filepath.Join(t.TempDir(), "d")
	MustGit(t, t.TempDir(), "clone", "-q", c.URL("n2", "o/r"), dst)
	if got := MustGit(t, dst, "rev-parse", "HEAD"); got != h {
		t.Fatalf("stale read from n2: %s want %s", got, h)
	}
}

func TestIdleRepositoryIsEvictedAndRematerialized(t *testing.T) {
	c := NewCluster(t, storage.NewMemory(), "n1")
	w := seedReplicas(t, c, "o/r", "n1")
	h := Commit(t, w, "f", "1")
	MustGit(t, w, "push", "-q", "origin", "main")
	n := c.Nodes["n1"]
	if got := n.EvictIdle(0); got != 1 {
		t.Fatalf("evicted %d repos, want 1", got)
	}
	if _, err := os.Stat(n.Replica.Dir("o/r")); err == nil {
		t.Fatal("local copy should be gone")
	}
	before := n.Stats.Rebuilds.Load()
	dst := filepath.Join(t.TempDir(), "d")
	MustGit(t, t.TempDir(), "clone", "-q", c.URL("n1", "o/r"), dst)
	if MustGit(t, dst, "rev-parse", "HEAD") != h {
		t.Fatal("rematerialized repo serves the wrong head")
	}
	if n.Stats.Rebuilds.Load() != before+1 {
		t.Fatal("expected exactly one rematerialization")
	}
}
