package exp

import (
	"fmt"

	"github.com/SumitKumar-17/distributed-git/simulation/plot"
	"github.com/SumitKumar-17/distributed-git/simulation/sim"
)

func compaction(r *Runner) (*Output, error) {
	out := newOutput()
	suffix := r.Cfg.WAL.Compaction.Policy
	suffix.Kind = "suffix"
	tier := sim.TierPolicy() // superseded, kept to show the failure the real compactor confirmed
	// 1. policy alone: write amplification and index length versus pushes.
	t1 := &Table{Name: "compaction_policy_vs_pushes", Cols: []string{"policy", "pack_model", "pushes", "final_pointers", "max_pointers", "merges", "write_amplification", "restore_packs", "restore_mib"}}
	models := []struct {
		policy string
		pol    sim.CompactionPolicy
		name   string
		d      sim.Dist
	}{
		{"suffix", suffix, "identical 64 KiB", sim.Fixed(65536)},
		{"suffix", suffix, "lognormal sigma 0.3", sim.Lognormal(49152, 0.3)},
		{"suffix", suffix, "lognormal sigma 0.8", sim.Lognormal(49152, 0.8)},
		{"suffix", suffix, "lognormal sigma 2.0", sim.Lognormal(49152, 2.0)},
		{"tier (superseded)", tier, "identical 64 KiB", sim.Fixed(65536)},
		{"tier (superseded)", tier, "lognormal sigma 0.8", sim.Lognormal(49152, 0.8)},
	}
	var wa, ptr []plot.Series
	for i, m := range models {
		label := fmt.Sprintf("%s, %s", m.policy, m.name)
		sw := plot.Series{Name: label, Color: i, Dashed: m.policy != "suffix"}
		sp := plot.Series{Name: label, Color: i, Dashed: m.policy != "suffix"}
		for _, n := range r.Cfg.Sweeps.CompactPushes {
			st := sim.SimulateCompaction(n, m.d, m.pol, r.Cfg.WAL.Compaction.Shrink, r.Cfg.Seed)
			t1.Add(m.policy, m.name, n, st.Pointers, st.MaxPointers, st.Merges, st.WriteAmp, st.Pointers, st.FinalBytes/(1<<20))
			sw.X, sw.Y = append(sw.X, float64(n)), append(sw.Y, st.WriteAmp)
			sp.X, sp.Y = append(sp.X, float64(n)), append(sp.Y, float64(st.MaxPointers))
		}
		wa, ptr = append(wa, sw), append(ptr, sp)
	}
	none := plot.Series{Name: "no compaction", Color: 7, Dashed: true, NoDots: true}
	for _, n := range r.Cfg.Sweeps.CompactPushes {
		none.X, none.Y = append(none.X, float64(n)), append(none.Y, float64(n))
	}
	ptr = append(ptr, none)
	cap1 := fmt.Sprintf("Suffix ratio rule = internal/compaction (D15): merge from the rightmost pointer that has at least %d pointers behind it and is smaller than %.3g of everything after it. Tier rule = the superseded first rule (bitlen(size/%d)/%d tiers, trailing same-tier run of %d), shown dashed. Compaction runs to a fixpoint after every push, no time dimension; a merged pack is the sum of its inputs (shrink %.2f). Pack size median 48 KiB (lognormal) or 64 KiB (identical). Seed %d.", suffix.MinMerge, suffix.SuffixRatio, tier.BaseBytes, tier.TierBits, tier.MinMerge, r.Cfg.WAL.Compaction.Shrink, r.Cfg.Seed)
	out.Charts["compaction_write_amplification"] = plot.Chart{
		Title: "SIMULATION: compaction write amplification", XLabel: "pushes since the start of the log", YLabel: "bytes merged per byte pushed",
		LogX: true, Series: wa, Caption: cap1,
	}.SVG()
	out.Charts["compaction_index_pointers"] = plot.Chart{
		Title: "SIMULATION: index length, suffix ratio rule versus superseded tier rule", XLabel: "pushes since the start of the log", YLabel: "maximum pointers in the index",
		LogX: true, LogY: true, Series: ptr, Caption: cap1,
	}.SVG()

	// 2. integrated: CPU on the primary versus push rate.
	t2 := &Table{Name: "compaction_cpu_vs_push_rate", Cols: []string{"case", "offered_pushes_per_s", "achieved_pushes_per_s", "merge_cpu_cores", "primary_cpu_utilization", "mean_pointers", "max_pointers", "merges", "write_amplification", "compaction_cas_conflicts"}}
	cases := []struct {
		name string
		pol  sim.CompactionPolicy
		d    sim.Dist
	}{
		{"suffix rule, identical 64 KiB", suffix, sim.Fixed(65536)},
		{"suffix rule, identical 512 KiB", suffix, sim.Fixed(512 * 1024)},
		{"suffix rule, lognormal 64 KiB sigma 0.8", suffix, sim.Lognormal(65536, 0.8)},
		{"tier rule (superseded), lognormal 64 KiB sigma 0.8", tier, sim.Lognormal(65536, 0.8)},
	}
	var cs []plot.Series
	for i, c := range cases {
		s := plot.Series{Name: c.name, Color: i}
		for _, rate := range []float64{10, 25, 50, 100, 150, 200} {
			p := r.walParams("express")
			p.ClientsPerNode, p.ArrivalPerSec, p.MaxBatch = 0, rate, 16
			p.PackBytes = c.d
			p.Compaction.Policy = c.pol
			p.Measure = r.meas(3000)
			res, err := sim.RunWAL(p)
			if err != nil {
				return nil, err
			}
			if res.Failed {
				t2.Add(c.name+" (overloaded, did not complete)", rate, 0.0, 0.0, 0.0, 0.0, 0, 0, 0.0, 0)
				continue
			}
			k := res.Compaction
			t2.Add(c.name, rate, res.PushesPerSec, k.CPUCores, res.PrimaryCPUUtil, res.PointersMean, res.PointersMax, k.Merges, k.WriteAmp, k.CASConflicts)
			s.X, s.Y = append(s.X, res.PushesPerSec), append(s.Y, k.CPUCores)
		}
		cs = append(cs, s)
	}
	out.Tables = append(out.Tables, t1, t2)
	wp := r.Cfg.WAL.Compaction
	out.Charts["compaction_cpu_vs_push_rate"] = plot.Chart{
		Title: "SIMULATION: compaction CPU on the primary versus push rate", XLabel: "pushes per second (open-loop arrivals)", YLabel: "primary cores busy merging",
		LogX: true, Series: cs, XTicks: []float64{10, 25, 50, 100, 200},
		Caption: fmt.Sprintf("Model: merge CPU = %.0f ms + bytes / %.0f MB/s on one core of the primary, plus object store GETs of the inputs, a PUT of the result and a CAS that retries on conflict. Express class store, batches of up to 16, seed %d. All merge parameters are assumptions.", wp.MergeFixedMs, wp.MergeMBps, r.Cfg.Seed),
	}.SVG()
	return out, nil
}

func readsVsReplicas(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "reads_clones_vs_replicas", Cols: []string{"series", "replicas", "clones_per_min", "clones_per_min_per_replica", "clone_p50_ms", "clone_p99_ms", "stale_check_fraction", "replica_cpu_utilization", "index_limit_utilization"}}
	std, _ := r.Cfg.Class("standard")
	ex, _ := r.Cfg.Class("express")
	lim := std
	lim.IndexGetLimitPerSec = 5500
	type c struct {
		name  string
		store sim.ObjClass
		push  float64
		dash  bool
	}
	cases := []c{
		{"standard, read only", std, 0, false},
		{"express, read only", ex, 0, false},
		{"standard, 100 index updates/s", std, 100, false},
		{"standard, index key capped at 5.5k GET/s", lim, 0, true},
	}
	var series []plot.Series
	var one float64
	for i, cs := range cases {
		s := plot.Series{Name: cs.name, Color: i, Dashed: cs.dash}
		for _, rep := range r.Cfg.Sweeps.ReadReplicas {
			p := r.Cfg.Read
			p.R, p.Store, p.PushesPerSec, p.Seed = rep, cs.store, cs.push, r.Cfg.Seed
			p.Warmup, p.Measure = 20*rep, r.meas(100)*rep
			res, err := sim.RunReads(p)
			if err != nil {
				return nil, err
			}
			if i == 0 && rep == r.Cfg.Sweeps.ReadReplicas[0] {
				one = res.ClonesPerMin / float64(rep)
			}
			t.Add(cs.name, rep, res.ClonesPerMin, res.PerReplicaMin, res.Latency.P50, res.Latency.P99, res.StaleFraction, res.CPUUtil, res.IndexLimitUtil)
			s.X, s.Y = append(s.X, float64(rep)), append(s.Y, res.ClonesPerMin)
		}
		series = append(series, s)
	}
	ideal := plot.Series{Name: "ideal linear", Color: 7, Dashed: true, NoDots: true}
	for _, rep := range r.Cfg.Sweeps.ReadReplicas {
		ideal.X, ideal.Y = append(ideal.X, float64(rep)), append(ideal.Y, one*float64(rep))
	}
	series = append(series, ideal)
	out.Tables = append(out.Tables, t)
	p := r.Cfg.Read
	out.Charts["reads_clones_vs_replicas"] = plot.Chart{
		Title: "SIMULATION: clone capacity versus replicas", XLabel: "replicas R", YLabel: "clones per minute",
		LogX: true, LogY: true, Series: series, XTicks: []float64{1, 3, 10, 30, 100, 300, 1000},
		Caption: fmt.Sprintf("Model: closed-loop clone clients; each clone does a freshness check (conditional GET of the index, %.1f ms replica CPU), a catch-up if the index moved, then %.0f ms median (lognormal) of replica CPU on %d cores. Replicas are independent, so linearity is built in; only the apply cost of the write stream (%.0f ms per entry per replica) and the assumed per-key limit bend it. Seed %d.", p.CheckCPUMs, p.CloneMs.Median, p.CoresPerReplica, p.ApplyMs.Median, r.Cfg.Seed),
	}.SVG()

	// cost of the freshness check, R = 10
	t2 := &Table{Name: "reads_freshness_check_cost", Cols: []string{"variant", "clones_per_min", "clone_p50_ms", "delta_capacity_pct", "delta_latency_ms"}}
	var base, baseLat float64
	for i, v := range []struct {
		name string
		mut  func(*sim.ReadParams)
	}{
		{"no freshness check (stale reads)", func(p *sim.ReadParams) { p.NoCheck = true }},
		{"standard 304 check, 0.2 ms CPU", func(p *sim.ReadParams) { p.Store = std }},
		{"express 304 check, 0.2 ms CPU", func(p *sim.ReadParams) { p.Store = ex }},
		{"standard 304 check, 2 ms CPU (heavy TLS/HTTP)", func(p *sim.ReadParams) { p.Store = std; p.CheckCPUMs = 2 }},
	} {
		p := r.Cfg.Read
		p.R, p.Seed, p.Store = 10, r.Cfg.Seed, std
		p.Warmup, p.Measure = 200, r.meas(100)*10
		v.mut(&p)
		res, err := sim.RunReads(p)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			base, baseLat = res.ClonesPerMin, res.Latency.P50
		}
		t2.Add(v.name, res.ClonesPerMin, res.Latency.P50, (res.ClonesPerMin-base)/base*100, res.Latency.P50-baseLat)
	}
	out.Tables = append(out.Tables, t2)
	return out, nil
}

func lag(r *Runner) (*Output, error) {
	out := newOutput()
	sum := &Table{Name: "lag_summary", Cols: []string{"loss_prob", "anti_entropy_ms", "replicas", "per_replica_p50_ms", "per_replica_p95_ms", "per_replica_p99_ms", "per_replica_max_ms", "all_replicas_p50_ms", "all_replicas_p99_ms", "fraction_via_gossip"}}
	cdf := &Table{Name: "lag_cdf", Cols: []string{"loss_prob", "anti_entropy_ms", "lag_ms", "cumulative_fraction"}}
	run := func(loss, interval float64) (sim.LagResult, error) {
		p := r.Cfg.Lag
		p.LossProb, p.AntiEntropyMs, p.Seed = loss, interval, r.Cfg.Seed
		p.Store, _ = r.Cfg.Class("standard")
		p.Pushes = r.meas(p.Pushes)
		return sim.RunLag(p)
	}
	base := r.Cfg.Lag.AntiEntropyMs
	var cdfSeries []plot.Series
	for i, loss := range r.Cfg.Sweeps.LagLoss {
		res, err := run(loss, base)
		if err != nil {
			return nil, err
		}
		s := plot.Series{Name: fmt.Sprintf("loss %g", loss), Color: i % len(plot.Palette), Step: true}
		for _, pt := range res.CDF {
			cdf.Add(loss, base, pt[0], pt[1])
			s.X, s.Y = append(s.X, pt[0]), append(s.Y, pt[1])
		}
		cdfSeries = append(cdfSeries, s)
	}
	pcts := map[string]*plot.Series{"per replica p50": {Name: "per replica p50", Color: 0}, "per replica p99": {Name: "per replica p99", Color: 1}, "slowest of all replicas p50": {Name: "slowest replica p50", Color: 2}}
	order := []string{"per replica p50", "per replica p99", "slowest of all replicas p50"}
	for _, interval := range r.Cfg.Sweeps.LagIntervals {
		for _, loss := range r.Cfg.Sweeps.LagLoss {
			res, err := run(loss, interval)
			if err != nil {
				return nil, err
			}
			sum.Add(loss, interval, r.Cfg.Lag.Replicas, res.PerReplica.P50, res.PerReplica.P95, res.PerReplica.P99, res.PerReplica.Max, res.AllReplicas.P50, res.AllReplicas.P99, res.GossipShare)
			if interval == base {
				pcts["per replica p50"].X = append(pcts["per replica p50"].X, loss)
				pcts["per replica p50"].Y = append(pcts["per replica p50"].Y, res.PerReplica.P50)
				pcts["per replica p99"].X = append(pcts["per replica p99"].X, loss)
				pcts["per replica p99"].Y = append(pcts["per replica p99"].Y, res.PerReplica.P99)
				pcts["slowest of all replicas p50"].X = append(pcts["slowest of all replicas p50"].X, loss)
				pcts["slowest of all replicas p50"].Y = append(pcts["slowest of all replicas p50"].Y, res.AllReplicas.P50)
			}
		}
	}
	out.Tables = append(out.Tables, sum, cdf)
	p := r.Cfg.Lag
	cap := fmt.Sprintf("Model: for every entry and replica, a UDP hint (lost with the stated probability, otherwise delivered after a lognormal delay, median %.1f ms) races a periodic anti-entropy poll every %.0f ms at a random phase; the winner triggers a catch-up of two object store GETs plus %.0f ms median apply. %d replicas, %d pushes, seed %d. Monte Carlo composition of independent delays, no queueing.", p.GossipDelay.Median, base, p.ApplyMs.Median, p.Replicas, r.meas(p.Pushes), r.Cfg.Seed)
	out.Charts["lag_cdf"] = plot.Chart{
		Title: "SIMULATION: replication lag CDF versus gossip loss probability", XLabel: "lag from index commit to applied on the replica (ms)", YLabel: "cumulative fraction of (push, replica) pairs",
		LogX: true, Series: cdfSeries, XTicks: []float64{10, 20, 50, 100, 200, 500, 1000, 2000}, Caption: cap,
	}.SVG()
	var ps []plot.Series
	for _, k := range order {
		ps = append(ps, *pcts[k])
	}
	out.Charts["lag_percentiles_vs_loss"] = plot.Chart{
		Title: "SIMULATION: replication lag versus gossip loss probability", XLabel: "gossip loss probability", YLabel: "lag (ms)",
		LogY: true, Series: ps, Caption: cap,
	}.SVG()

	var is []plot.Series
	for i, loss := range []float64{0.1, 0.5, 1} {
		s := plot.Series{Name: fmt.Sprintf("loss %g", loss), Color: i}
		for _, interval := range r.Cfg.Sweeps.LagIntervals {
			res, err := run(loss, interval)
			if err != nil {
				return nil, err
			}
			s.X, s.Y = append(s.X, interval), append(s.Y, res.PerReplica.P99)
		}
		is = append(is, s)
	}
	out.Charts["lag_p99_vs_interval"] = plot.Chart{
		Title: "SIMULATION: p99 replication lag versus anti-entropy interval", XLabel: "anti-entropy interval (ms)", YLabel: "per replica p99 lag (ms)",
		LogX: true, LogY: true, Series: is, XTicks: []float64{100, 250, 500, 1000, 2000, 5000}, Caption: cap,
	}.SVG()
	return out, nil
}
