package exp

import (
	"fmt"

	"github.com/SumitKumar-17/distributed-git/simulation/plot"
	"github.com/SumitKumar-17/distributed-git/simulation/sim"
)

func (r *Runner) walParams(class string) sim.WALParams {
	p := r.Cfg.WAL
	st, err := r.Cfg.Class(class)
	if err != nil {
		panic(err)
	}
	p.Store = st
	p.Seed = r.Cfg.Seed
	p.Measure = r.meas(p.Measure)
	return p
}

// scaleClass rescales every latency of c so its PUT median equals putMedian.
func scaleClass(c sim.ObjClass, putMedian float64) sim.ObjClass {
	k := putMedian / c.Put.Median
	c.Put, c.PutIf, c.Get, c.Get304 = c.Put.Scaled(k), c.PutIf.Scaled(k), c.Get.Scaled(k), c.Get304.Scaled(k)
	return c
}

func (r *Runner) walCaption() string {
	p := r.Cfg.WAL
	std, _ := r.Cfg.Class("standard")
	ex, _ := r.Cfg.Class("express")
	return fmt.Sprintf("Model: WAL on object store, pack and entry PUT in parallel, then GET index, conditional PUT, CAS retry with jittered exponential backoff (%g to %g ms). Assumed store classes (free parameters): standard PUT median %g ms, express %g ms. Local receive cost median %.0f ms on %d cores, pack median %.0f KiB, index CPU %.1f ms + %g us per pointer, compaction on, seed %d.",
		p.BackoffBaseMs, p.BackoffMaxMs, std.Put.Median, ex.Put.Median, p.LocalMs.Median, p.NodeCores, p.PackBytes.Median/1024, p.IndexBaseCPUMs, p.IndexPerEntryCPUUs, r.Cfg.Seed)
}

func walVsPut(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "wal_pushes_vs_put_latency", Cols: []string{"put_median_ms", "max_batch", "pushes_per_s", "push_p50_ms", "push_p99_ms", "mean_batch", "index_cas_per_s", "conflicts_per_push"}}
	base, _ := r.Cfg.Class("standard")
	var series []plot.Series
	for i, b := range []int{1, 4, 16} {
		s := plot.Series{Name: fmt.Sprintf("batch up to %d", b), Color: i}
		for _, m := range r.Cfg.Sweeps.WALPutMedians {
			p := r.walParams("standard")
			p.Store = scaleClass(base, m)
			p.MaxBatch, p.ClientsPerNode = b, 128
			res, err := sim.RunWAL(p)
			if err != nil {
				return nil, err
			}
			t.Add(m, b, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.MeanBatch, res.CASPerSec, res.ConflictsPerPush)
			s.X, s.Y = append(s.X, m), append(s.Y, res.PushesPerSec)
		}
		series = append(series, s)
	}
	out.Tables = append(out.Tables, t)
	out.Charts["wal_pushes_vs_put_latency"] = plot.Chart{
		Title: "SIMULATION: WAL pushes per second versus PUT latency", XLabel: "PUT median latency (ms); GET and conditional PUT scale with it", YLabel: "pushes per second (one repository, one primary)",
		LogX: true, LogY: true, Series: series, XTicks: []float64{2, 5, 10, 20, 50, 100},
		Caption: r.walCaption() + " 128 closed-loop pushers on one primary, group commit without a wait window.",
	}.SVG()
	return out, nil
}

func walVsWriters(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "wal_pushes_vs_writers", Cols: []string{"class", "max_batch", "writers", "pushes_per_s", "push_p50_ms", "push_p99_ms", "mean_batch"}}
	var series []plot.Series
	i := 0
	for _, cl := range []string{"standard", "express"} {
		for _, b := range []int{1, 16} {
			s := plot.Series{Name: fmt.Sprintf("%s, batch %d", cl, b), Color: i, Dashed: b == 1}
			i++
			for _, w := range r.Cfg.Sweeps.WALWriters {
				p := r.walParams(cl)
				p.MaxBatch, p.ClientsPerNode = b, w
				res, err := sim.RunWAL(p)
				if err != nil {
					return nil, err
				}
				t.Add(cl, b, w, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.MeanBatch)
				s.X, s.Y = append(s.X, float64(w)), append(s.Y, res.PushesPerSec)
			}
			series = append(series, s)
		}
	}
	out.Tables = append(out.Tables, t)
	out.Charts["wal_pushes_vs_writers"] = plot.Chart{
		Title: "SIMULATION: WAL pushes per second versus concurrent pushers", XLabel: "concurrent pushers (closed loop, one primary)", YLabel: "pushes per second",
		LogX: true, LogY: true, Series: series, XTicks: []float64{1, 2, 4, 8, 16, 32, 64, 128, 256},
		Caption: r.walCaption() + " Dashed: no batching; solid: group commit up to 16 pushes per index CAS.",
	}.SVG()
	return out, nil
}

func walVsBatch(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "wal_pushes_vs_batch", Cols: []string{"class", "batch_window_ms", "max_batch", "pushes_per_s", "push_p50_ms", "push_p99_ms", "mean_batch"}}
	var series []plot.Series
	i := 0
	for _, c := range []struct {
		cl  string
		win float64
	}{{"standard", 0}, {"standard", 5}, {"express", 0}, {"express", 2}} {
		name := fmt.Sprintf("%s, no wait", c.cl)
		if c.win > 0 {
			name = fmt.Sprintf("%s, %g ms window", c.cl, c.win)
		}
		s := plot.Series{Name: name, Color: i, Dashed: c.win > 0}
		i++
		for _, b := range r.Cfg.Sweeps.WALBatches {
			p := r.walParams(c.cl)
			p.MaxBatch, p.ClientsPerNode, p.BatchWindowMs = b, 128, c.win
			res, err := sim.RunWAL(p)
			if err != nil {
				return nil, err
			}
			t.Add(c.cl, c.win, b, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.MeanBatch)
			s.X, s.Y = append(s.X, float64(b)), append(s.Y, res.PushesPerSec)
		}
		series = append(series, s)
	}
	out.Tables = append(out.Tables, t)
	out.Charts["wal_pushes_vs_batch"] = plot.Chart{
		Title: "SIMULATION: WAL pushes per second versus maximum batch size", XLabel: "maximum pushes per index CAS", YLabel: "pushes per second",
		LogX: true, LogY: true, Series: series, XTicks: []float64{1, 2, 4, 8, 16, 32, 64},
		Caption: r.walCaption() + " 128 closed-loop pushers, one primary. A batch window makes the publisher wait up to that long for more pushes before it publishes.",
	}.SVG()
	return out, nil
}

func walVsReplicas(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "wal_pushes_vs_replicas", Cols: []string{"system", "replicas", "pushes_per_s", "push_p50_ms", "normalized_to_R3"}}
	type line struct {
		name string
		s    plot.Series
		vals map[int]float64
	}
	var lines []*line
	i := 0
	for _, c := range []struct {
		cl string
		b  int
	}{{"standard", 1}, {"express", 1}, {"express", 16}} {
		l := &line{name: fmt.Sprintf("WAL %s, batch %d", c.cl, c.b), vals: map[int]float64{}}
		l.s = plot.Series{Name: l.name, Color: i}
		i++
		for _, rep := range r.Cfg.Sweeps.WALReplicas {
			p := r.walParams(c.cl)
			p.MaxBatch, p.Replicas = c.b, rep
			res, err := sim.RunWAL(p)
			if err != nil {
				return nil, err
			}
			l.vals[rep] = res.PushesPerSec
			t.Add(l.name, rep, res.PushesPerSec, res.Latency.P50, 0.0)
		}
		lines = append(lines, l)
	}
	l := &line{name: "3PC, 5 ms lognormal", vals: map[int]float64{}}
	l.s = plot.Series{Name: l.name, Color: 3, Dashed: true}
	for _, rep := range r.Cfg.Sweeps.WALReplicas {
		res, err := r.tpcRun(rep, r.tpcDist("lognormal", 5), nil)
		if err != nil {
			return nil, err
		}
		l.vals[rep] = res.PushesPerSec
		t.Add(l.name, rep, res.PushesPerSec, res.Latency.P50, 0.0)
	}
	lines = append(lines, l)
	// normalise to R=3 (or the smallest R if 3 is absent)
	ref := 3
	if _, ok := lines[0].vals[3]; !ok {
		ref = r.Cfg.Sweeps.WALReplicas[0]
	}
	for _, l := range lines {
		for _, rep := range r.Cfg.Sweeps.WALReplicas {
			l.s.X, l.s.Y = append(l.s.X, float64(rep)), append(l.s.Y, l.vals[rep]/l.vals[ref])
		}
	}
	for _, row := range t.Rows {
		for _, l := range lines {
			if row[0] == l.name {
				row[4] = l.vals[row[1].(int)] / l.vals[ref]
			}
		}
	}
	var series []plot.Series
	for _, l := range lines {
		series = append(series, l.s)
	}
	lo, hi := 0.0, 1.6
	out.Tables = append(out.Tables, t)
	out.Charts["push_throughput_shape_vs_replicas"] = plot.Chart{
		Title: "SIMULATION: push throughput versus replicas, relative to R = " + fmt.Sprint(ref), XLabel: "replicas R", YLabel: "pushes per second relative to R = " + fmt.Sprint(ref),
		LogX: true, XTicks: []float64{1, 3, 10, 30, 100, 300, 1000}, Series: series, YMin: &lo, YMax: &hi,
		Caption: r.walCaption() + fmt.Sprintf(" In the WAL model replicas are not on the commit path, so the only R dependent cost is the UDP hint send on the primary (%g us per replica per published batch); flatness is a property of the model by construction. 3PC: median 5 ms lognormal sigma %.2f, see tpc_throughput_vs_replicas.", r.Cfg.WAL.GossipSendUs, r.Cfg.Sweeps.TPCSigma),
	}.SVG()
	return out, nil
}

func walConflicts(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "wal_conflicts_vs_writers", Cols: []string{"series", "writer_nodes", "cas_conflicts_per_push", "attempts_per_push", "pushes_per_s", "push_p50_ms", "push_p99_ms", "gave_up"}}
	type cfg struct {
		name  string
		cl    string
		open  float64 // aggregate pushes/s, 0 = closed loop
		color int
		dash  bool
	}
	cases := []cfg{
		{"standard, saturating (1 pusher per node)", "standard", 0, 0, false},
		{"express, saturating", "express", 0, 1, false},
		{"standard, 10 pushes/s offered", "standard", 10, 2, false},
		{"express, 50 pushes/s offered", "express", 50, 3, false},
	}
	var series []plot.Series
	for _, c := range cases {
		s := plot.Series{Name: c.name, Color: c.color}
		for _, n := range r.Cfg.Sweeps.WALNodeCounts {
			p := r.walParams(c.cl)
			p.Nodes, p.Routing, p.ClientsPerNode, p.MaxBatch = n, "any", 1, 1
			p.ArrivalPerSec = c.open
			if c.open > 0 {
				p.ClientsPerNode = 0
				p.Measure = r.meas(1500)
			}
			res, err := sim.RunWAL(p)
			if err != nil {
				return nil, err
			}
			t.Add(c.name, n, res.ConflictsPerPush, res.AttemptsPerPush, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.GaveUp)
			s.X, s.Y = append(s.X, float64(n)), append(s.Y, res.ConflictsPerPush)
		}
		series = append(series, s)
	}
	prim := plot.Series{Name: "primary-only writer (any load)", Color: 7, Dashed: true}
	for _, n := range r.Cfg.Sweeps.WALNodeCounts {
		p := r.walParams("standard")
		p.Nodes, p.Routing, p.ClientsPerNode, p.MaxBatch = n, "primary", 1, 1
		p.Measure = r.meas(1500)
		res, err := sim.RunWAL(p)
		if err != nil {
			return nil, err
		}
		t.Add("primary-only, standard", n, res.ConflictsPerPush, res.AttemptsPerPush, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.GaveUp)
		prim.X, prim.Y = append(prim.X, float64(n)), append(prim.Y, res.ConflictsPerPush)
	}
	series = append(series, prim)
	out.Tables = append(out.Tables, t)
	out.Charts["wal_conflicts_vs_writers"] = plot.Chart{
		Title: "SIMULATION: CAS conflicts per push versus writer nodes", XLabel: "nodes that may publish to the index (any-node writers)", YLabel: "failed conditional PUTs per acknowledged push",
		LogX: true, Series: series, XTicks: []float64{1, 2, 4, 8, 16, 32, 64},
		Caption: r.walCaption() + " Each node serializes its own publishes (local ref lock) so conflicts are only between nodes; no group commit. Different branches, so a conflict costs a retry but never a rejected push.",
	}.SVG()
	return out, nil
}

func walRouting(r *Runner) (*Output, error) {
	out := newOutput()
	t := &Table{Name: "wal_primary_vs_any_node", Cols: []string{"routing", "max_batch", "writer_nodes", "pushes_per_s", "push_p50_ms", "push_p99_ms", "conflicts_per_push", "gave_up"}}
	var series []plot.Series
	i := 0
	for _, c := range []struct {
		routing string
		b       int
	}{{"primary", 1}, {"primary", 16}, {"any", 1}, {"any", 16}} {
		s := plot.Series{Name: fmt.Sprintf("%s-only, batch %d", c.routing, c.b), Color: i, Dashed: c.routing == "any"}
		if c.routing == "any" {
			s.Name = fmt.Sprintf("any-node, batch %d", c.b)
		}
		i++
		for _, n := range r.Cfg.Sweeps.WALNodeCounts {
			p := r.walParams("standard")
			p.Nodes, p.Routing, p.TotalClients, p.MaxBatch = n, c.routing, 64, c.b
			res, err := sim.RunWAL(p)
			if err != nil {
				return nil, err
			}
			t.Add(c.routing, c.b, n, res.PushesPerSec, res.Latency.P50, res.Latency.P99, res.ConflictsPerPush, res.GaveUp)
			s.X, s.Y = append(s.X, float64(n)), append(s.Y, res.PushesPerSec)
		}
		series = append(series, s)
	}
	out.Tables = append(out.Tables, t)
	out.Charts["wal_primary_vs_any_node"] = plot.Chart{
		Title: "SIMULATION: primary-only versus any-node writers", XLabel: "gateway nodes receiving pushes", YLabel: "pushes per second",
		LogX: true, Series: series, XTicks: []float64{1, 2, 4, 8, 16, 32, 64},
		Caption: r.walCaption() + " 64 closed-loop pushers in total, attached round robin to the nodes. Primary-only: every push is processed and published by node 0 (non-primary gateways add a 0.3 ms hop each way). Any-node: each node processes and publishes its own pushes and races the others on the CAS.",
	}.SVG()
	return out, nil
}
