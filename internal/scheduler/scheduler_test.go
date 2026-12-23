package scheduler

import (
	"fmt"
	"testing"
	"time"
)

func names(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("node-%d", i))
	}
	return out
}

func TestRankDeterministicAndOrderIndependent(t *testing.T) {
	a := Rank("org/repo", []string{"a", "b", "c", "d"})
	b := Rank("org/repo", []string{"d", "c", "b", "a"})
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("%v vs %v", a, b)
		}
	}
}

func TestBalance(t *testing.T) {
	ns := names(5)
	count := map[string]int{}
	const repos = 5000
	for i := 0; i < repos; i++ {
		count[Place(fmt.Sprint("r", i), ns, 1)[0]]++
	}
	for n, c := range count {
		if c < repos/5*8/10 || c > repos/5*12/10 {
			t.Fatalf("node %s holds %d of %d, outside 20%% of fair share", n, c, repos)
		}
	}
}

func TestMinimalDisruptionOnNodeLoss(t *testing.T) {
	before, after := names(5), names(5)[:4]
	var repos []string
	for i := 0; i < 3000; i++ {
		repos = append(repos, fmt.Sprint("r", i))
	}
	moves := Rebalance(repos, before, after, 1)
	// Only repos whose primary was the removed node may move.
	for _, m := range moves {
		if Place(m.Repo, before, 1)[0] != "node-4" {
			t.Fatalf("repo %s moved though its primary survived", m.Repo)
		}
	}
	if len(moves) < 400 || len(moves) > 800 {
		t.Fatalf("expected about 1/5 of repos to move, got %d", len(moves))
	}
}

func TestRegistryHealthTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	r := NewRegistry(3 * time.Second)
	r.Now = func() time.Time { return now }
	r.Heartbeat(NodeInfo{Name: "a"})
	r.Heartbeat(NodeInfo{Name: "b"})
	now = now.Add(2 * time.Second)
	r.Heartbeat(NodeInfo{Name: "a"})
	now = now.Add(2 * time.Second)
	if got := r.Names(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("healthy: %v", got)
	}
	if len(r.Nodes()) != 2 {
		t.Fatal("dead nodes should stay listed as unhealthy")
	}
}
