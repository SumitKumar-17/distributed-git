// Package concurrency runs the randomized chaos and linearizability suite
// (see docs/chaos-testing.md). The smoke profile runs by default with fixed
// seeds. DGIT_CHAOS_LONG=1 runs the long profile, DGIT_CHAOS_SEED=<n> replays
// one seed, DGIT_CHAOS_SEEDS=<k> sets the number of long profile seeds.
package concurrency

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/chaos"
)

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func long() bool { return os.Getenv("DGIT_CHAOS_LONG") != "" }

// replaySeed returns the seed requested through DGIT_CHAOS_SEED, if any.
func replaySeed() (int64, bool) {
	v, err := strconv.ParseInt(os.Getenv("DGIT_CHAOS_SEED"), 10, 64)
	return v, err == nil
}

func repro(test string) string {
	return fmt.Sprintf("DGIT_CHAOS_SEED=<seed> go test -p 2 ./tests/concurrency -run '%s' -count=1 -v", test)
}

var totals struct{ runs, pushes, acked, reads, nemesis int }

func record(rep *chaos.Report) {
	totals.runs++
	for k, v := range rep.Counts {
		switch {
		case k == "push_ok":
			totals.acked += v
			totals.pushes += v
		case len(k) > 5 && k[:5] == "push_":
			totals.pushes += v
		case len(k) > 5 && k[:5] == "read_":
			totals.reads += v
		case len(k) > 8 && k[:8] == "nemesis_":
			totals.nemesis += v
		}
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	if totals.runs > 0 {
		fmt.Printf("chaos totals: runs=%d pushes=%d (acked=%d) reads=%d nemesis_steps=%d\n", totals.runs, totals.pushes, totals.acked, totals.reads, totals.nemesis)
	}
	os.Exit(code)
}

func runSeed(t *testing.T, name string, cfg chaos.Config) *chaos.Report {
	t.Helper()
	start := time.Now()
	rep := chaos.Run(t, cfg)
	record(rep)
	if dir := os.Getenv("DGIT_CHAOS_DUMP"); dir != "" {
		_ = os.WriteFile(fmt.Sprintf("%s/history-%s-%d.json", dir, name, cfg.Seed), chaos.JSON(rep.History), 0o644)
	}
	t.Logf("seed=%d %s in %v: %s index_seq=%d", cfg.Seed, name, time.Since(start).Round(time.Millisecond), rep.CountString(), rep.IndexSeq)
	if rep.Failed() {
		t.Fatalf("%s", rep.Describe(repro(name)))
	}
	return rep
}

func seeds(smoke []int64) []int64 {
	if s, ok := replaySeed(); ok {
		return []int64{s}
	}
	if long() {
		n := envInt("DGIT_CHAOS_SEEDS", 40)
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(1000 + i)
		}
		return out
	}
	return smoke
}

func TestChaosNoFaults(t *testing.T) {
	for _, seed := range seeds([]int64{1}) {
		cfg := chaos.Config{Seed: seed, Workers: 4, OpsPerWorker: 30}
		if long() {
			cfg.OpsPerWorker = 150
		}
		runSeed(t, "TestChaosNoFaults", cfg)
	}
}

func TestChaosNemesis(t *testing.T) {
	for _, seed := range seeds([]int64{11, 12}) {
		// The smoke mix is the full fault mix (store, gossip, compaction,
		// Collect, wipe, evict, scrub, kill, restart) at a small size. The
		// disk and process faults used to be excluded because they exposed
		// the findings fixed in docs/chaos-testing.md; they are the
		// regression guard for those fixes now.
		cfg := chaos.Config{Seed: seed, Workers: 4, OpsPerWorker: 25, Nemesis: true, Mix: chaos.DefaultMix}
		if long() {
			cfg.OpsPerWorker = 200
			cfg.Workers = 6
			cfg.Mix = nil // DefaultMix: all faults
			cfg.Cluster.Nodes = 4
		}
		runSeed(t, "TestChaosNemesis", cfg)
	}
}
