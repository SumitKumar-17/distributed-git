package sim

import (
	"fmt"
	"sort"
)

// LagParams configures the replication lag model.
//
// For each pushed entry and each replica two independent routes race:
//
//	gossip:       with probability 1-LossProb a UDP hint arrives after
//	              GossipDelay and triggers an immediate catch-up;
//	anti-entropy: the replica polls every AntiEntropyMs with a uniformly random
//	              phase, so the wait to its next poll is U(0, interval).
//
// A catch-up costs one index GET (200), one fetch of the entry and pack and an
// apply. Lag is the time from the index CAS success to the replica having
// applied the entry; the earlier route wins. This is a Monte Carlo composition
// of independent delays, not a queueing model: it ignores replicas that are
// busy catching up on an earlier entry (a source of optimism in the tail).
type LagParams struct {
	Replicas      int      `json:"replicas"`
	LossProb      float64  `json:"gossip_loss_prob"`
	GossipDelay   Dist     `json:"gossip_delay_ms"`
	AntiEntropyMs float64  `json:"anti_entropy_interval_ms"`
	Store         ObjClass `json:"object_store"`
	PackBytes     float64  `json:"pack_bytes"`
	ApplyMs       Dist     `json:"apply_ms"`
	Pushes        int      `json:"pushes"`
	Seed          uint64   `json:"seed"`
}

// LagResult holds lag samples summarised.
type LagResult struct {
	Params      LagParams    `json:"params"`
	PerReplica  Summary      `json:"per_replica_lag"`
	AllReplicas Summary      `json:"all_replicas_lag"` // max over replicas per push
	GossipShare float64      `json:"fraction_via_gossip"`
	CDF         [][2]float64 `json:"cdf"` // (lag_ms, cumulative fraction) for per replica lag
	CDFAll      [][2]float64 `json:"cdf_all_replicas"`
}

// RunLag samples the lag distribution.
func RunLag(p LagParams) (LagResult, error) {
	res := LagResult{Params: p}
	if p.Replicas < 1 || p.Pushes < 1 {
		return res, fmt.Errorf("lag: need replicas >= 1 and pushes >= 1")
	}
	if p.LossProb < 0 || p.LossProb > 1 {
		return res, fmt.Errorf("lag: loss probability must be in [0,1]")
	}
	if p.AntiEntropyMs <= 0 {
		return res, fmt.Errorf("lag: anti entropy interval must be > 0")
	}
	r := NewRand(p.Seed, 31)
	var per, all []float64
	viaG := 0
	for k := 0; k < p.Pushes; k++ {
		worst := 0.0
		for i := 0; i < p.Replicas; i++ {
			catch := p.Store.Get.Sample(r) + p.Store.Get.Sample(r) + p.PackBytes/(p.Store.MBps*1e3) + p.ApplyMs.Sample(r)
			poll := r.Float64() * p.AntiEntropyMs
			lag := poll + catch
			if r.Float64() >= p.LossProb {
				if g := p.GossipDelay.Sample(r) + catch; g < lag {
					lag = g
					viaG++
				}
			}
			per = append(per, lag)
			if lag > worst {
				worst = lag
			}
		}
		all = append(all, worst)
	}
	res.GossipShare = float64(viaG) / float64(len(per))
	res.PerReplica, res.AllReplicas = Summarize(per), Summarize(all)
	res.CDF, res.CDFAll = cdfPoints(per, 400), cdfPoints(all, 400)
	return res, nil
}

func cdfPoints(xs []float64, n int) [][2]float64 {
	sort.Float64s(xs)
	if len(xs) < n {
		n = len(xs)
	}
	out := make([][2]float64, 0, n)
	for k := 1; k <= n; k++ {
		idx := (k*len(xs))/n - 1
		out = append(out, [2]float64{xs[idx], float64(idx+1) / float64(len(xs))})
	}
	return out
}
