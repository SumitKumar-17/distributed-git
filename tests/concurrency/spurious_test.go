package concurrency

import (
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/chaos"
)

// TestSequentialPusherIsNeverRejected: one client pushes strictly in sequence
// with the correct old value while the cluster runs its normal background
// activity (gossip hints, anti-entropy, scrub). The only concurrent actors
// are the system's own replication loops, so every rejection is spurious.
func TestSequentialPusherIsNeverRejected(t *testing.T) {
	cfg := chaos.Config{Seed: 77, Workers: 4, ReaderWorkers: 3, OpsPerWorker: 60, StalePct: 1, Branches: 1, RetryPct: 1}
	cfg.Check.LenientRejects = false
	rep := chaos.Run(t, cfg)
	t.Log(rep.CountString())
	rej := 0
	for _, o := range rep.History {
		if o.Kind == chaos.KindPush && o.Result == chaos.ResRejected && !o.Stale {
			rej++
			t.Logf("spurious rejection: %s", o)
		}
	}
	if rej > 0 {
		t.Errorf("%d pushes with a correct old value were rejected with no competing writer", rej)
	}
}
