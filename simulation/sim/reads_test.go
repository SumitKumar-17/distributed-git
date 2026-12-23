package sim

import (
	"math"
	"reflect"
	"testing"
)

func readBase() ReadParams {
	return ReadParams{
		R: 1, CoresPerReplica: 2, CloneMs: Fixed(20), CheckCPUMs: 0,
		Store: ObjClass{Get: Fixed(5), Get304: Fixed(4), MBps: 100},
		Seed:  1, Measure: 400, Warmup: 40,
	}
}

// With no queueing surprises, capacity is cores / service time per replica and
// scales exactly linearly in R when nothing is shared.
func TestReadsLinearScaling(t *testing.T) {
	var per []float64
	for _, r := range []int{1, 4, 16} {
		p := readBase()
		p.R = r
		res, err := RunReads(p)
		if err != nil {
			t.Fatal(err)
		}
		per = append(per, res.PerReplicaMin)
	}
	want := 2.0 / 20 * 60000 // clones per min per replica
	for i, v := range per {
		if math.Abs(v-want)/want > 0.03 {
			t.Fatalf("R index %d per replica %.1f want %.1f", i, v, want)
		}
	}
}

// The shared index key limit caps total checks per second regardless of R.
func TestReadsIndexLimitCaps(t *testing.T) {
	p := readBase()
	p.R = 64
	p.Store.IndexGetLimitPerSec = 1000
	res, _ := RunReads(p)
	cap := 1000.0 * 60
	if res.ClonesPerMin > cap*1.03 {
		t.Fatalf("clones/min %.0f exceeds limit %.0f", res.ClonesPerMin, cap)
	}
	if res.IndexLimitUtil < 0.9 {
		t.Fatalf("limit not binding, util %.2f", res.IndexLimitUtil)
	}
}

// A write stream costs replica CPU: capacity falls as the update rate grows.
func TestReadsApplyCost(t *testing.T) {
	p := readBase()
	p.R = 4
	p.ApplyMs = Fixed(10)
	a, _ := RunReads(p)
	p.PushesPerSec = 100
	b, _ := RunReads(p)
	if !(b.ClonesPerMin < a.ClonesPerMin*0.95) || b.StaleFraction <= 0 {
		t.Fatalf("no apply cost visible: %.0f vs %.0f stale %.2f", a.ClonesPerMin, b.ClonesPerMin, b.StaleFraction)
	}
	p.NoCheck, p.PushesPerSec = true, 0
	c, _ := RunReads(p)
	p.NoCheck = false
	p.CheckCPUMs = 2
	d, _ := RunReads(p)
	if !(d.ClonesPerMin < c.ClonesPerMin) {
		t.Fatal("freshness check CPU should reduce capacity")
	}
}

func TestReadsDeterministic(t *testing.T) {
	p := readBase()
	p.R, p.PushesPerSec, p.ApplyMs = 8, 50, Fixed(2)
	p.CloneMs = Lognormal(20, .4)
	a, _ := RunReads(p)
	b, _ := RunReads(p)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("not deterministic")
	}
}

func lagBase() LagParams {
	return LagParams{
		Replicas: 1, GossipDelay: Fixed(1), AntiEntropyMs: 1000,
		Store: ObjClass{Get: Fixed(5), MBps: 1e9}, ApplyMs: Fixed(2), Pushes: 20000, Seed: 1,
	}
}

// Without loss gossip always wins here (1 ms + catch up is below the poll
// wait almost surely); with total loss the lag is U(0,I) + catch up, whose mean
// is I/2 + catch up.
func TestLagAnalytic(t *testing.T) {
	p := lagBase()
	r, _ := RunLag(p)
	catch := 5 + 5 + 2.0
	if math.Abs(r.PerReplica.P50-(1+catch)) > 0.1 {
		t.Fatalf("gossip p50 %.2f want %.2f", r.PerReplica.P50, 1+catch)
	}
	p.LossProb = 1
	r, _ = RunLag(p)
	if math.Abs(r.PerReplica.Mean-(500+catch))/500 > 0.02 || r.GossipShare != 0 {
		t.Fatalf("anti entropy mean %.1f want %.1f share %.2f", r.PerReplica.Mean, 500+catch, r.GossipShare)
	}
}

// Lag is stochastically monotone in the loss probability and the worst
// replica lags at least as much as the typical one.
func TestLagMonotone(t *testing.T) {
	prev := 0.0
	for _, loss := range []float64{0, .1, .5, .9, 1} {
		p := lagBase()
		p.Replicas, p.LossProb = 10, loss
		r, _ := RunLag(p)
		if r.PerReplica.Mean < prev-0.5 {
			t.Fatalf("mean lag fell at loss %v", loss)
		}
		if r.AllReplicas.P50 < r.PerReplica.P50 {
			t.Fatalf("max over replicas below single replica")
		}
		prev = r.PerReplica.Mean
	}
}
