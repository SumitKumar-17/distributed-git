package sim

import (
	"fmt"
	"math"
	"sort"
)

// TPCParams configures the Spokes-style synchronous replication model.
//
// Model of one push (see docs/simulation.md, section "Model 1"):
//
//  1. the client CPU work (optional, only used for validation hosts),
//  2. pack fan-out: the coordinator sends the pack to every online replica
//     over a shared egress link; each replica then spends PackApplyMs of CPU;
//     the push waits for the Need-th replica to hold the pack,
//  3. the per-repository reference lock is taken (FIFO, one holder),
//  4. Phases round trips, each: coordinator to every online replica
//     (OneWay), replica CPU (PhaseSvcMs), reply (OneWay). A phase completes at
//     the Need-th reply, i.e. the maximum over replicas when Need is all,
//  5. the lock is released and the push is acknowledged.
type TPCParams struct {
	R       int  `json:"replicas"`
	Offline int  `json:"offline"`
	OneWay  Dist `json:"one_way_ms"`
	// Phases is the number of round trips under the lock (3 for 3PC, 1 for the
	// benchmark's apply-everywhere model).
	Phases int `json:"phases"`
	// PhaseSvcMs is the replica CPU per phase (length Phases or a single value
	// reused). PackApplyMs is the replica CPU to index the received pack.
	PhaseSvcMs  []Dist  `json:"phase_service_ms"`
	PackApplyMs Dist    `json:"pack_apply_ms"`
	PackKiB     float64 `json:"pack_kib"`
	EgressGbps  float64 `json:"egress_gbps"` // 0 disables the egress bottleneck
	// Ack is "all" or "quorum". With Ack=all and an offline replica every
	// phase waits TimeoutMs and then proceeds with the quorum (a conservative
	// model of failure detection), see docs.
	Ack       string  `json:"ack"`
	TimeoutMs float64 `json:"timeout_ms"`
	// Clients is the closed-loop concurrency of pushers.
	Clients int `json:"clients"`
	// LocalFirst makes replica 0 co-located with the coordinator (no network
	// delay), as in the benchmark harness.
	LocalFirst bool `json:"local_first"`
	// SharedCores > 0 puts all replica and client CPU work on one shared
	// station with that many cores (the benchmark host model). 0 gives every
	// replica its own single core.
	SharedCores int  `json:"shared_cores"`
	ClientCPUMs Dist `json:"client_cpu_ms"`
	// Warmup and Measure are counts of completed pushes.
	Warmup  int    `json:"warmup_pushes"`
	Measure int    `json:"measure_pushes"`
	Seed    uint64 `json:"seed"`
}

// TPCResult is the outcome of one run.
type TPCResult struct {
	Params        TPCParams `json:"params"`
	PushesPerSec  float64   `json:"pushes_per_s"`
	Latency       Summary   `json:"push_latency"`
	LockWait      Summary   `json:"lock_wait"`
	LockHeld      Summary   `json:"lock_held"`
	ReplicaUtil   float64   `json:"replica_cpu_utilization"`
	EgressUtil    float64   `json:"egress_utilization"`
	LockUtil      float64   `json:"lock_utilization"`
	Failed        bool      `json:"failed"`
	FailureReason string    `json:"failure_reason,omitempty"`
	SimSeconds    float64   `json:"sim_seconds"`
	Events        uint64    `json:"events"`
}

func (p *TPCParams) defaults() {
	if p.Phases == 0 {
		p.Phases = 3
	}
	if p.Ack == "" {
		p.Ack = "all"
	}
	if p.Clients == 0 {
		p.Clients = 64
	}
	if p.Warmup == 0 {
		p.Warmup = 20
	}
	if p.Measure == 0 {
		p.Measure = 300
	}
	if p.TimeoutMs == 0 {
		p.TimeoutMs = 1000
	}
	if p.OneWay.Kind == "" {
		p.OneWay = Fixed(5)
	}
	if p.PackApplyMs.Kind == "" {
		p.PackApplyMs = Fixed(0)
	}
	if p.ClientCPUMs.Kind == "" {
		p.ClientCPUMs = Fixed(0)
	}
	if len(p.PhaseSvcMs) == 0 {
		p.PhaseSvcMs = []Dist{Fixed(0)}
	}
}

func (p *TPCParams) svc(phase int) Dist {
	if phase < len(p.PhaseSvcMs) {
		return p.PhaseSvcMs[phase]
	}
	return p.PhaseSvcMs[len(p.PhaseSvcMs)-1]
}

// Need returns how many replies a phase waits for.
func (p *TPCParams) Need() int {
	if p.Ack == "quorum" {
		return p.R/2 + 1
	}
	return p.R - p.Offline
}

// RunTPC simulates the model with closed-loop clients and returns the steady
// state push throughput.
func RunTPC(p TPCParams) (TPCResult, error) {
	p.defaults()
	res := TPCResult{Params: p}
	if p.R < 1 || p.Offline < 0 || p.Offline >= p.R {
		return res, fmt.Errorf("tpc: need R >= 1 and 0 <= offline < R")
	}
	if p.Ack != "all" && p.Ack != "quorum" {
		return res, fmt.Errorf("tpc: ack must be all or quorum")
	}
	for _, d := range append([]Dist{p.OneWay, p.PackApplyMs, p.ClientCPUMs}, p.PhaseSvcMs...) {
		if err := d.Validate(); err != nil {
			return res, err
		}
	}
	online := p.R - p.Offline
	quorum := p.R/2 + 1
	if online < quorum {
		res.Failed, res.FailureReason = true, "online replicas below quorum: pushes cannot commit"
		return res, nil
	}
	need := p.Need()
	// With Ack=all and an offline replica the coordinator waits TimeoutMs per
	// phase for the missing reply and then commits with the quorum it has.
	penalty := 0.0
	if p.Ack == "all" && p.Offline > 0 {
		need = online
		penalty = p.TimeoutMs
	}
	if need > online {
		need = online
	}

	eng := &Engine{}
	rOne := NewRand(p.Seed, 1)
	rSvc := NewRand(p.Seed, 2)
	lock := NewMutex(eng)
	var egress *Station
	if p.EgressGbps > 0 {
		egress = NewStation(eng, "egress", 1)
	}
	var shared *Station
	cpus := make([]*Station, online)
	if p.SharedCores > 0 {
		shared = NewStation(eng, "host", p.SharedCores)
		for i := range cpus {
			cpus[i] = shared
		}
	} else {
		for i := range cpus {
			cpus[i] = NewStation(eng, fmt.Sprintf("replica%d", i), 1)
		}
	}

	var lat, lwait, lheld []float64
	completed := 0
	var tStart, tEnd float64
	finished := false

	// gather calls done when the need-th of the online replicas has completed
	// the per-replica pipeline built by step (which receives the replica index
	// and a callback to invoke when that replica is done).
	gather := func(step func(i int, fin func()), done func()) {
		cnt := 0
		for i := 0; i < online; i++ {
			step(i, func() {
				cnt++
				if cnt == need {
					done()
				}
			})
		}
	}

	ow := func(i int) float64 {
		if p.LocalFirst && i == 0 {
			return 0
		}
		return p.OneWay.Sample(rOne)
	}
	phase := func(k int, done func()) {
		svc := p.svc(k)
		gather(func(i int, fin func()) {
			eng.After(ow(i), func() {
				cpus[i].Submit(svc.Sample(rSvc), func() {
					eng.After(ow(i), fin)
				})
			})
		}, func() {
			if penalty > 0 {
				eng.After(penalty, done)
			} else {
				done()
			}
		})
	}

	var push func()
	finish := func(t0, tq, tl float64) {
		completed++
		now := eng.Now()
		if completed == p.Warmup {
			tStart = now
		}
		if completed > p.Warmup && !finished {
			lat = append(lat, now-t0)
			lwait = append(lwait, tl-tq)
			lheld = append(lheld, now-tl)
			if completed == p.Warmup+p.Measure {
				tEnd = now
				finished = true
				eng.Stop()
			}
		}
		push()
	}
	push = func() {
		t0 := eng.Now()
		fanout := func() {
			start := func() {
				gather(func(i int, fin func()) {
					eng.After(ow(i), func() {
						cpus[i].Submit(p.PackApplyMs.Sample(rSvc), fin)
					})
				}, func() {
					tq := eng.Now()
					lock.Acquire(func() {
						tl := eng.Now()
						var run func(k int)
						run = func(k int) {
							if k == p.Phases {
								lock.Release()
								finish(t0, tq, tl)
								return
							}
							phase(k, func() { run(k + 1) })
						}
						run(0)
					})
				})
			}
			if egress != nil {
				egress.Submit(float64(online)*p.PackKiB*1024*8/(p.EgressGbps*1e9)*1000, start)
			} else {
				start()
			}
		}
		if cpu := p.ClientCPUMs.Sample(rSvc); cpu > 0 && shared != nil {
			shared.Submit(cpu, fanout)
		} else {
			fanout()
		}
	}
	for c := 0; c < p.Clients; c++ {
		push()
	}
	eng.Run(-1)
	if !finished {
		res.Failed, res.FailureReason = true, "simulation drained before the measurement window completed"
		return res, nil
	}
	dur := tEnd - tStart
	res.SimSeconds = eng.Now() / 1000
	res.Events = eng.Events
	res.PushesPerSec = float64(p.Measure) / (dur / 1000)
	res.Latency, res.LockWait, res.LockHeld = Summarize(lat), Summarize(lwait), Summarize(lheld)
	res.LockUtil = lock.Utilization()
	if egress != nil {
		res.EgressUtil = egress.Utilization()
	}
	if shared != nil {
		res.ReplicaUtil = shared.Utilization()
	} else {
		u := 0.0
		for _, c := range cpus {
			u += c.Utilization()
		}
		res.ReplicaUtil = u / float64(len(cpus))
	}
	return res, nil
}

// orderStat is kept for analytic checks in tests.
func orderStat(xs []float64, k int) float64 {
	cp := append([]float64(nil), xs...)
	sort.Float64s(cp)
	return cp[int(math.Min(float64(k), float64(len(cp))))-1]
}
