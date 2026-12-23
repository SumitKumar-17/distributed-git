package sim

import "fmt"

// ReadParams configures the replica read capacity model.
//
// Every clone does: a freshness check (a conditional GET of the repository
// index against the object store, optionally rate limited per key, plus a
// little replica CPU), possibly a catch-up when the index changed since the
// replica last synced, then the clone work itself on the replica CPU. Replicas
// are independent, so capacity scales linearly unless the shared index key
// limit (IndexGetLimitPerSec) or the write stream's apply cost binds. That
// linearity is a property of the model, not a finding, see docs/simulation.md.
type ReadParams struct {
	R               int      `json:"replicas"`
	CoresPerReplica int      `json:"cores_per_replica"`
	CloneMs         Dist     `json:"clone_cpu_ms"`
	CheckCPUMs      float64  `json:"freshness_check_cpu_ms"`
	NoCheck         bool     `json:"no_freshness_check"` // stale reads, to isolate the cost of the check
	Store           ObjClass `json:"object_store"`
	PushesPerSec    float64  `json:"index_updates_per_s"`
	ApplyMs         Dist     `json:"apply_cpu_ms_per_entry"`
	ClientsPerRep   int      `json:"clients_per_replica"`
	SharedCores     int      `json:"shared_cores"` // >0: all replicas share one host CPU (validation)
	Warmup          int      `json:"warmup_clones"`
	Measure         int      `json:"measure_clones"`
	Seed            uint64   `json:"seed"`
}

// ReadResult is the outcome of one run.
type ReadResult struct {
	Params         ReadParams `json:"params"`
	ClonesPerMin   float64    `json:"clones_per_min"`
	PerReplicaMin  float64    `json:"clones_per_min_per_replica"`
	Latency        Summary    `json:"clone_latency"`
	StaleFraction  float64    `json:"fraction_checks_needing_catchup"`
	CPUUtil        float64    `json:"replica_cpu_utilization"`
	IndexLimitUtil float64    `json:"index_limit_utilization"`
	Failed         bool       `json:"failed"`
	SimSeconds     float64    `json:"sim_seconds"`
	Events         uint64     `json:"events"`
}

// RunReads simulates closed loop clone clients against R replicas.
func RunReads(p ReadParams) (ReadResult, error) {
	res := ReadResult{Params: p}
	if p.R < 1 {
		return res, fmt.Errorf("reads: need R >= 1")
	}
	if p.CoresPerReplica == 0 {
		p.CoresPerReplica = 4
	}
	if p.ClientsPerRep == 0 {
		p.ClientsPerRep = 2 * p.CoresPerReplica
	}
	if p.Warmup == 0 {
		p.Warmup = 20 * p.R
	}
	if p.Measure == 0 {
		p.Measure = 100 * p.R
	}
	if p.ApplyMs.Kind == "" {
		p.ApplyMs = Fixed(0)
	}
	for _, d := range []Dist{p.CloneMs, p.ApplyMs, p.Store.Get, p.Store.Get304} {
		if p.NoCheck && d.Kind == "" {
			continue
		}
		if err := d.Validate(); err != nil {
			return res, err
		}
	}
	res.Params = p
	eng := &Engine{}
	rC, rG, rP := NewRand(p.Seed, 21), NewRand(p.Seed, 22), NewRand(p.Seed, 23)
	var shared *Station
	cpu := make([]*Station, p.R)
	if p.SharedCores > 0 {
		shared = NewStation(eng, "host", p.SharedCores)
		for i := range cpu {
			cpu[i] = shared
		}
	} else {
		for i := range cpu {
			cpu[i] = NewStation(eng, "replica", p.CoresPerReplica)
		}
	}
	var limit *Station
	if p.Store.IndexGetLimitPerSec > 0 {
		limit = NewStation(eng, "index-key", 1)
	}
	version := 0
	synced := make([]int, p.R)
	if p.PushesPerSec > 0 {
		var tick func()
		tick = func() {
			version++
			eng.After(rP.ExpFloat64()*1000/p.PushesPerSec, tick)
		}
		eng.After(rP.ExpFloat64()*1000/p.PushesPerSec, tick)
	}

	done, checks, stale := 0, 0, 0
	var lat []float64
	var tStart, tEnd float64
	finished := false
	var loop func(i int)
	finish := func(i int, t0 float64) {
		done++
		now := eng.Now()
		if done == p.Warmup {
			tStart = now
		}
		if done > p.Warmup && !finished {
			lat = append(lat, now-t0)
			if done == p.Warmup+p.Measure {
				tEnd = now
				finished = true
				eng.Stop()
			}
		}
		loop(i)
	}
	serve := func(i int, t0 float64) {
		cpu[i].Submit(p.CloneMs.Sample(rC), func() { finish(i, t0) })
	}
	loop = func(i int) {
		t0 := eng.Now()
		if p.NoCheck {
			serve(i, t0)
			return
		}
		get := func() {
			checks++
			// the check compares against the index version as of when the
			// GET reaches the store (half its latency)
			g := p.Store.Get304.Sample(rG)
			eng.After(g/2, func() {
				v := version
				eng.After(g/2, func() {
					cpu[i].Submit(p.CheckCPUMs, func() {
						if v == synced[i] {
							serve(i, t0)
							return
						}
						stale++
						missed := v - synced[i]
						synced[i] = v
						eng.After(p.Store.Get.Sample(rG), func() {
							a := 0.0
							for k := 0; k < missed; k++ {
								a += p.ApplyMs.Sample(rC)
							}
							cpu[i].Submit(a, func() { serve(i, t0) })
						})
					})
				})
			})
		}
		if limit != nil {
			limit.Submit(1000/p.Store.IndexGetLimitPerSec, get)
		} else {
			get()
		}
	}
	for i := 0; i < p.R; i++ {
		for c := 0; c < p.ClientsPerRep; c++ {
			i := i
			eng.After(rC.Float64()*p.CloneMs.MeanValue(), func() { loop(i) })
		}
	}
	eng.Run(-1)
	if !finished {
		res.Failed = true
		return res, nil
	}
	dur := tEnd - tStart
	res.SimSeconds = eng.Now() / 1000
	res.Events = eng.Events
	res.ClonesPerMin = float64(p.Measure) / (dur / 60000)
	res.PerReplicaMin = res.ClonesPerMin / float64(p.R)
	res.Latency = Summarize(lat)
	if checks > 0 {
		res.StaleFraction = float64(stale) / float64(checks)
	}
	if shared != nil {
		res.CPUUtil = shared.Utilization()
	} else {
		u := 0.0
		for _, c := range cpu {
			u += c.Utilization()
		}
		res.CPUUtil = u / float64(p.R)
	}
	if limit != nil {
		res.IndexLimitUtil = limit.Utilization()
	}
	return res, nil
}
