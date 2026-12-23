package sim

import (
	"math"
	"reflect"
	"testing"
)

func base() TPCParams {
	return TPCParams{R: 1, OneWay: Fixed(5), Phases: 3, Clients: 8, Warmup: 5, Measure: 100, Seed: 1}
}

// With one replica, fixed latency and no CPU, a push holds the lock for
// exactly 3 round trips, so throughput is 1/(3*2*oneway) and the lock hold
// time equals 3 round trips.
func TestTPCSingleReplicaIsThreeRoundTrips(t *testing.T) {
	r, err := RunTPC(base())
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(r.LockHeld.P50-30) > 1e-9 || math.Abs(r.LockHeld.Max-30) > 1e-9 {
		t.Fatalf("lock held %+v want exactly 30 ms", r.LockHeld)
	}
	// fan-out is one extra one-way trip before the lock; latency of a push
	// that does not wait for the lock would be 5+30; throughput is lock bound.
	want := 1000.0 / 30
	if math.Abs(r.PushesPerSec-want)/want > 0.01 {
		t.Fatalf("throughput %.3f want %.3f", r.PushesPerSec, want)
	}
}

func TestTPCDeterministic(t *testing.T) {
	p := base()
	p.R = 7
	p.OneWay = Bimodal(5, 0.4, 0.05, 6)
	a, _ := RunTPC(p)
	b, _ := RunTPC(p)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("same seed differs:\n%+v\n%+v", a, b)
	}
	p.Seed = 2
	c, _ := RunTPC(p)
	if c.PushesPerSec == a.PushesPerSec {
		t.Fatalf("different seeds gave identical throughput")
	}
}

// The max over R replicas of an i.i.d. latency is stochastically increasing in
// R, so throughput with a variable latency must not increase with R.
func TestTPCThroughputFallsWithReplicas(t *testing.T) {
	prev := math.Inf(1)
	for _, r := range []int{1, 3, 9, 27, 81} {
		p := base()
		p.R = r
		p.OneWay = Lognormal(5, 0.5)
		p.Measure = 600
		res, _ := RunTPC(p)
		if res.PushesPerSec > prev*1.03 {
			t.Fatalf("R=%d throughput %.2f rose above %.2f", r, res.PushesPerSec, prev)
		}
		prev = res.PushesPerSec
	}
}

// Quorum with one replica offline must beat all-acks-with-timeout, and with
// too many replicas offline pushes must fail.
func TestTPCOffline(t *testing.T) {
	p := base()
	p.R, p.Offline, p.OneWay = 5, 1, Lognormal(5, 0.3)
	p.Ack = "quorum"
	q, _ := RunTPC(p)
	p.Ack = "all"
	a, _ := RunTPC(p)
	if !(q.PushesPerSec > 10*a.PushesPerSec) {
		t.Fatalf("quorum %.2f all+timeout %.2f", q.PushesPerSec, a.PushesPerSec)
	}
	p.Offline, p.Ack = 3, "quorum"
	if f, _ := RunTPC(p); !f.Failed {
		t.Fatal("expected failure below quorum")
	}
}

// Conservation: every started push either finished or is in flight; the
// lock is never held by two pushes, so utilization <= 1.
func TestTPCConservation(t *testing.T) {
	p := base()
	p.R = 9
	p.EgressGbps, p.PackKiB = 1, 64
	p.PhaseSvcMs = []Dist{Fixed(0.5)}
	p.PackApplyMs = Fixed(1)
	r, _ := RunTPC(p)
	if r.LockUtil > 1+1e-9 || r.EgressUtil > 1+1e-9 || r.ReplicaUtil > 1+1e-9 {
		t.Fatalf("utilization above 1: %+v", r)
	}
	if r.Latency.N != p.Measure {
		t.Fatalf("recorded %d latencies, want %d", r.Latency.N, p.Measure)
	}
}

// Shared CPU: with C cores and per-push CPU demand D (summed over replicas)
// throughput cannot exceed C/D.
func TestTPCSharedCPUBound(t *testing.T) {
	p := base()
	p.R, p.SharedCores, p.OneWay = 4, 2, Fixed(0)
	p.PhaseSvcMs = []Dist{Fixed(10)}
	p.Phases = 1
	p.Clients = 16
	r, _ := RunTPC(p)
	bound := 2.0 / (4 * 10) * 1000 // pushes/s
	if r.PushesPerSec > bound*1.02 {
		t.Fatalf("throughput %.2f exceeds CPU bound %.2f", r.PushesPerSec, bound)
	}
}
