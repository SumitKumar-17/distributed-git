package exp

import (
	"fmt"

	"github.com/SumitKumar-17/distributed-git/simulation/plot"
	"github.com/SumitKumar-17/distributed-git/simulation/sim"
)

func (r *Runner) tpcDist(kind string, medianMs float64) sim.Dist {
	sw := r.Cfg.Sweeps
	switch kind {
	case "fixed":
		return sim.Fixed(medianMs)
	case "lognormal":
		return sim.Lognormal(medianMs, sw.TPCSigma)
	case "bimodal":
		return sim.Bimodal(medianMs, sw.TPCSigma, sw.TPCTailProb, sw.TPCTailMult)
	}
	panic("unknown dist " + kind)
}

func (r *Runner) tpcRun(rep int, ow sim.Dist, mut func(*sim.TPCParams)) (sim.TPCResult, error) {
	p := r.Cfg.TPC
	p.R, p.OneWay, p.Seed = rep, ow, r.Cfg.Seed
	p.Measure = r.meas(300)
	if rep > 100 {
		p.Measure = r.meas(150)
	}
	if mut != nil {
		mut(&p)
	}
	return sim.RunTPC(p)
}

func (r *Runner) tpcCaption() string {
	p := r.Cfg.TPC
	return fmt.Sprintf("Model: Spokes style synchronous replication, 3 round trips under one per-repository lock after a pack fan-out; each phase waits for the slowest replica. Replica CPU %.0f ms per phase and %.0f ms to index the pack, pack %.0f KiB over a %.0f Gbps egress link, %d closed-loop pushers, seed %d.",
		p.PhaseSvcMs[0].MeanValue(), p.PackApplyMs.MeanValue(), p.PackKiB, p.EgressGbps, p.Clients, r.Cfg.Seed)
}

func tpcVsReplicas(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "tpc_throughput_vs_replicas", Cols: []string{"one_way_median_ms", "latency_dist", "replicas", "pushes_per_s", "push_p50_ms", "push_p99_ms", "lock_utilization", "egress_utilization", "replica_cpu_utilization"}}
	var series []plot.Series
	ci := 0
	for _, l := range r.Cfg.Sweeps.TPCOneWayMs {
		for _, kind := range []string{"lognormal", "fixed"} {
			s := plot.Series{Name: fmt.Sprintf("%g ms %s", l, kind), Color: ci % 3, Dashed: kind == "fixed"}
			for _, rep := range r.Cfg.Sweeps.TPCReplicas {
				res, err := r.tpcRun(rep, r.tpcDist(kind, l), nil)
				if err != nil {
					return nil, err
				}
				t.Add(l, kind, rep, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.LockUtil, res.EgressUtil, res.ReplicaUtil)
				s.X, s.Y = append(s.X, float64(rep)), append(s.Y, res.PushesPerSec)
			}
			series = append(series, s)
		}
		ci++
	}
	// the same 5 ms case without the coordinator egress limit, to separate
	// the variance effect from the fan-out bandwidth assumption
	noeg := plot.Series{Name: "5 ms lognormal, no egress cap", Color: 4, Dashed: true}
	for _, rep := range r.Cfg.Sweeps.TPCReplicas {
		res, err := r.tpcRun(rep, r.tpcDist("lognormal", 5), func(p *sim.TPCParams) { p.EgressGbps = 0 })
		if err != nil {
			return nil, err
		}
		t.Add(5.0, "lognormal, no egress cap", rep, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.LockUtil, res.EgressUtil, res.ReplicaUtil)
		noeg.X, noeg.Y = append(noeg.X, float64(rep)), append(noeg.Y, res.PushesPerSec)
	}
	series = append(series, noeg)
	out.Tables = append(out.Tables, t)
	out.Charts["tpc_throughput_vs_replicas"] = plot.Chart{
		Title: "SIMULATION: 3PC push throughput versus replicas", XLabel: "replicas R", YLabel: "pushes per second (one hot repository)",
		LogX: true, LogY: true, Series: series, XTicks: []float64{1, 3, 10, 30, 100, 300, 1000},
		Caption: r.tpcCaption() + fmt.Sprintf(" Solid: lognormal one-way latency with sigma %.2f around the stated median; dashed: fixed latency (the maximum over replicas is then constant, only egress and CPU cost remain).", r.Cfg.Sweeps.TPCSigma),
	}.SVG()
	return out, nil
}

func tpcVsLatency(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "tpc_throughput_vs_latency", Cols: []string{"replicas", "one_way_median_ms", "pushes_per_s", "push_p50_ms"}}
	var series []plot.Series
	for i, rep := range r.Cfg.Sweeps.TPCLatSweepR {
		s := plot.Series{Name: fmt.Sprintf("R=%d", rep), Color: i}
		for _, l := range r.Cfg.Sweeps.TPCLatSweepMs {
			res, err := r.tpcRun(rep, r.tpcDist("lognormal", l), nil)
			if err != nil {
				return nil, err
			}
			t.Add(rep, l, res.PushesPerSec, res.Latency.P50)
			s.X, s.Y = append(s.X, l), append(s.Y, res.PushesPerSec)
		}
		series = append(series, s)
	}
	out.Tables = append(out.Tables, t)
	out.Charts["tpc_throughput_vs_latency"] = plot.Chart{
		Title: "SIMULATION: 3PC push throughput versus one-way latency", XLabel: "median one-way latency (ms)", YLabel: "pushes per second",
		LogX: true, LogY: true, Series: series, Caption: r.tpcCaption() + fmt.Sprintf(" Lognormal latency, sigma %.2f.", r.Cfg.Sweeps.TPCSigma),
	}.SVG()
	return out, nil
}

func tpcDistributions(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "tpc_latency_distributions", Cols: []string{"latency_dist", "replicas", "pushes_per_s", "push_p50_ms", "push_p99_ms"}}
	var series []plot.Series
	for i, kind := range []string{"fixed", "lognormal", "bimodal"} {
		s := plot.Series{Name: kind, Color: i}
		for _, rep := range r.Cfg.Sweeps.TPCReplicas {
			res, err := r.tpcRun(rep, r.tpcDist(kind, 5), nil)
			if err != nil {
				return nil, err
			}
			t.Add(kind, rep, res.PushesPerSec, res.Latency.P50, res.Latency.P99)
			s.X, s.Y = append(s.X, float64(rep)), append(s.Y, res.PushesPerSec)
		}
		series = append(series, s)
	}
	out.Tables = append(out.Tables, t)
	sw := r.Cfg.Sweeps
	out.Charts["tpc_latency_distributions"] = plot.Chart{
		Title: "SIMULATION: 3PC throughput under three latency shapes (median 5 ms)", XLabel: "replicas R", YLabel: "pushes per second",
		LogX: true, XTicks: []float64{1, 3, 10, 30, 100, 300, 1000}, Series: series,
		Caption: r.tpcCaption() + fmt.Sprintf(" Lognormal sigma %.2f; bimodal adds a slow mode of probability %.2f and %gx the median.", sw.TPCSigma, sw.TPCTailProb, sw.TPCTailMult),
	}.SVG()
	return out, nil
}

func tpcOffline(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "tpc_offline_replica", Cols: []string{"case", "replicas", "offline", "ack", "pushes_per_s", "push_p50_ms", "failed"}}
	type cs struct {
		name    string
		offline func(R int) int
		ack     string
	}
	cases := []cs{
		{"quorum, all online", func(int) int { return 0 }, "quorum"},
		{"quorum, 1 replica offline", func(int) int { return 1 }, "quorum"},
		{"all acks, 1 offline (1 s timeout per phase)", func(int) int { return 1 }, "all"},
		{"all acks, all online", func(int) int { return 0 }, "all"},
	}
	var series []plot.Series
	for i, c := range cases {
		s := plot.Series{Name: c.name, Color: i, Dashed: i == 3}
		for _, rep := range []int{3, 5, 9, 25, 100} {
			off := c.offline(rep)
			res, err := r.tpcRun(rep, r.tpcDist("lognormal", 5), func(p *sim.TPCParams) {
				p.Offline, p.Ack = off, c.ack
				p.Measure = min(p.Measure, r.meas(60)+1)
			})
			if err != nil {
				return nil, err
			}
			t.Add(c.name, rep, off, c.ack, res.PushesPerSec, res.Latency.P50, res.Failed)
			s.X, s.Y = append(s.X, float64(rep)), append(s.Y, res.PushesPerSec)
		}
		series = append(series, s)
	}
	// beyond quorum: record failure rows (no throughput)
	for _, rep := range []int{3, 5, 9, 25, 100} {
		off := rep - (rep/2 + 1) + 1
		res, err := r.tpcRun(rep, r.tpcDist("lognormal", 5), func(p *sim.TPCParams) { p.Offline, p.Ack = off, "quorum" })
		if err != nil {
			return nil, err
		}
		t.Add("quorum lost", rep, off, "quorum", res.PushesPerSec, 0.0, res.Failed)
	}
	out.Tables = append(out.Tables, t)
	out.Charts["tpc_offline_replica"] = plot.Chart{
		Title: "SIMULATION: 3PC with one replica offline", XLabel: "replicas R", YLabel: "pushes per second",
		LogX: true, LogY: true, XTicks: []float64{3, 5, 10, 25, 50, 100}, Series: series,
		Caption: r.tpcCaption() + " Median one-way latency 5 ms, lognormal. With a quorum ack rule the offline replica is simply not waited for; with an all-acks rule the coordinator is modelled as waiting a 1 s timeout in every phase before proceeding (a simplification). When more than R minus quorum replicas are offline pushes cannot commit (recorded as failed in the CSV).",
	}.SVG()
	return out, nil
}
