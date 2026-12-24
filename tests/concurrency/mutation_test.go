package concurrency

import (
	"strings"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/chaos"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// A checker that cannot fail is worthless. Each test plants a real bug in the
// layer under the nodes and requires the chaos run to be reported as failed,
// by the expected check, within a bounded number of seeds.

type mutant struct {
	name      string
	cfg       func(seed int64) chaos.Config
	wantCheck []string // any one of these checks must fire
}

func slowStore(c *chaos.Cluster) {
	// A little store latency widens the read-modify-write windows.
	c.Faulty.AddRule(storage.Rule{Op: "*", Delay: 2 * time.Millisecond})
}

var mutants = []mutant{
	{
		name: "DropCAS",
		cfg: func(seed int64) chaos.Config {
			return chaos.Config{Seed: seed, Workers: 6, OpsPerWorker: 25, StalePct: 1, RetryPct: 1, Setup: slowStore,
				Cluster: chaos.ClusterConfig{Nodes: 3, StoreWrap: func(s storage.Store) storage.Store {
					return &chaos.DropCAS{Store: s, KeyContains: "index.json"}
				}}}
		},
		wantCheck: []string{"linearizability", "durability", "index", "read-your-writes", "monotonic-reads", "convergence"},
	},
	{
		name: "StaleReplica",
		cfg: func(seed int64) chaos.Config {
			return chaos.Config{Seed: seed, Workers: 4, OpsPerWorker: 30, PushPct: 40,
				Cluster: chaos.ClusterConfig{Nodes: 3, NodeWrap: func(name string, s storage.Store) storage.Store {
					if name != "n2" {
						return s
					}
					return &chaos.StaleProbe{Store: s, KeyContains: "index.json", AfterVersions: 4}
				}}}
		},
		wantCheck: []string{"read-your-writes", "monotonic-reads", "linearizability", "convergence"},
	},
	{
		name: "LostWALWrites",
		cfg: func(seed int64) chaos.Config {
			return chaos.Config{Seed: seed, Workers: 3, OpsPerWorker: 6, OpTimeout: 150 * time.Millisecond, QuiesceTimeout: time.Second,
				Cluster: chaos.ClusterConfig{Nodes: 2, NoVerifyStaged: true, StoreWrap: func(s storage.Store) storage.Store {
					return &chaos.DropPuts{Store: s, KeyContains: "/wal/", Every: 3}
				}}}
		},
		wantCheck: []string{"index", "durability"},
	},
}

func TestCheckerCatchesMutants(t *testing.T) {
	maxSeeds := 6
	if long() {
		maxSeeds = 12
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			caught, ran := 0, 0
			var first *chaos.Report
			for seed := int64(1); seed <= int64(maxSeeds); seed++ {
				rep := chaos.Run(t, m.cfg(seed))
				record(rep)
				ran++
				if !rep.Failed() {
					continue
				}
				caught++
				if first == nil {
					first = rep
				}
				if caught >= 1 && !long() {
					break // one detection is enough for the smoke profile
				}
			}
			t.Logf("%s: checker flagged %d of %d seeds", m.name, caught, ran)
			if caught == 0 {
				t.Fatalf("checker did not detect the %s bug in %d seeds", m.name, ran)
			}
			hit := false
			for _, v := range first.Violations {
				for _, w := range m.wantCheck {
					if strings.HasPrefix(v.Check, w) {
						hit = true
					}
				}
			}
			if !hit {
				t.Fatalf("violations did not include any of %v:\n%s", m.wantCheck, first.Describe(""))
			}
			t.Logf("first detection:\n%s", firstLines(first.Describe(""), 24))
		})
	}
}

func firstLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = append(lines[:n], "...")
	}
	return strings.Join(lines, "\n")
}
