package sim

import (
	"fmt"
	"math"
	"sort"
)

// ValidationRow compares one simulated prediction with one real measurement.
type ValidationRow struct {
	Group     string  `json:"group"`
	Case      string  `json:"case"`
	Metric    string  `json:"metric"`
	Measured  float64 `json:"measured"`
	Predicted float64 `json:"predicted"`
	ErrPct    float64 `json:"error_pct"` // (predicted - measured) / measured * 100
	Kind      string  `json:"kind"`      // "prediction" or "calibration" (the model was fitted to this number)
	Note      string  `json:"note,omitempty"`
}

func row(group, cs, metric, kind string, measured, predicted float64, note string) ValidationRow {
	e := math.NaN()
	if measured != 0 {
		e = (predicted - measured) / measured * 100
	}
	return ValidationRow{Group: group, Case: cs, Metric: metric, Kind: kind, Measured: measured, Predicted: predicted, ErrPct: e, Note: note}
}

// Validate runs the simulator on the small scale benchmark configurations and
// reports the discrepancies. Rows of Kind "calibration" reproduce a number the
// model was fitted to and say nothing about accuracy; rows of Kind
// "prediction" are held out.
func Validate(cal *Calibration, seed uint64) []ValidationRow {
	var out []ValidationRow

	// A. WAL persistence: fit the local cost on the run without injected
	// latency, predict the run with injected latency.
	kibs := make([]int, 0)
	for k := range cal.WALTotalMs {
		kibs = append(kibs, k)
	}
	sort.Ints(kibs)
	for _, k := range kibs {
		sim5, ok := cal.WALTotalSimMs[k]
		if !ok || cal.WALSimStoreMs == 0 {
			continue
		}
		p := WALParams{
			Nodes: 1, Routing: "primary", ClientsPerNode: 1,
			Store:   ObjClass{Put: Fixed(cal.WALSimStoreMs), PutIf: Fixed(cal.WALSimStoreMs), Get: Fixed(cal.WALSimStoreMs), MBps: 1e9},
			LocalMs: Fixed(cal.WALTotalMs[k]), NodeCores: 4, PackBytes: Fixed(1),
			ParallelStage: false, LocalSerialize: true, MaxBatch: 1, Warmup: 5, Measure: 100, Seed: seed,
		}
		r, _ := RunWAL(p)
		out = append(out, row("wal_persistence", fmt.Sprintf("%d KiB payload, %.0f ms injected per store op", k, cal.WALSimStoreMs), "push persistence p50 (ms)", "prediction",
			sim5, r.Latency.P50, "local cost fitted without injected latency; model adds 2 sequential PUTs, 1 GET, 1 conditional PUT (the implementation stages sequentially)"))
	}

	// B. Synchronous replication, one round trip model of the benchmark.
	if cal.PushBaselineMs > 0 && cal.PushSyncReplicaMs > 0 && cal.SyncReplicaCount > 0 {
		for _, ow := range []float64{0, cal.SyncSimOneWayMs} {
			measured := cal.PushSyncReplicaMs
			label := "no injected latency"
			if ow > 0 {
				if cal.PushSyncSimMs == 0 {
					continue
				}
				measured = cal.PushSyncSimMs
				label = fmt.Sprintf("%.0f ms one-way to remote replicas", ow)
			}
			p := TPCParams{
				R: cal.SyncReplicaCount, OneWay: Fixed(ow), Phases: 1, LocalFirst: true, Ack: "all",
				PhaseSvcMs: []Dist{Fixed(cal.PushBaselineMs)}, Clients: 1, Warmup: 3, Measure: 100, Seed: seed,
			}
			r, _ := RunTPC(p)
			out = append(out, row("sync_replica", fmt.Sprintf("R=%d, %s", cal.SyncReplicaCount, label), "push p50 (ms)", "prediction", measured, r.Latency.P50,
				"service time = measured baseline push p50 on every replica, fixed (no variance); measured many-small-commits workload, single client"))
		}
	}

	// C. Replication lag. The gossip run calibrates the catch-up cost; the
	// anti-entropy only run is a held-out prediction.
	if cal.LagGossipP50Ms > 0 && cal.LagAEIntervalMs > 0 {
		gd := 0.3
		base := LagParams{
			Replicas: 2, GossipDelay: Fixed(gd), AntiEntropyMs: cal.LagAEIntervalMs,
			Store: ObjClass{Get: Fixed(0), MBps: 1e9}, ApplyMs: Fixed(cal.LagGossipP50Ms - gd), Pushes: 20000, Seed: seed,
		}
		g, _ := RunLag(base)
		out = append(out, row("replication_lag", "gossip, no loss", "lag p50 (ms)", "calibration", cal.LagGossipP50Ms, g.PerReplica.P50, "apply cost fitted so that this matches"))
		base.LossProb = 1
		a, _ := RunLag(base)
		out = append(out, row("replication_lag", fmt.Sprintf("anti-entropy only, %.0f ms interval", cal.LagAEIntervalMs), "lag p50 (ms)", "prediction", cal.LagAEP50Ms, a.PerReplica.P50, ""))
		out = append(out, row("replication_lag", fmt.Sprintf("anti-entropy only, %.0f ms interval", cal.LagAEIntervalMs), "lag max (ms)", "prediction", cal.LagAEMaxMs, a.PerReplica.Max,
			"the measured maximum comes from a handful of samples, the simulated one from 40000"))
	}

	// D. Replica scaling study, R from 1 upward, if present.
	if cal.Scaling != nil {
		out = append(out, validateScaling(cal, seed)...)
	}
	return out
}

func validateScaling(cal *Calibration, seed uint64) []ValidationRow {
	var out []ValidationRow
	cores := cal.Cores
	if cores == 0 {
		cores = 4
	}
	sc := cal.Scaling
	for _, ser := range sc.Series {
		for _, pt := range ser.Points {
			cs := fmt.Sprintf("%s R=%d", ser.ID, pt.Replicas)
			// Reads: CPU bound on the shared host.
			if pt.ClonesPerMin > 0 && cal.CloneBaselineMs > 0 {
				clients := max(1, sc.ClonePerRep)
				p := ReadParams{
					R: pt.Replicas, SharedCores: cores, CloneMs: Fixed(cal.CloneBaselineMs), NoCheck: true,
					ClientsPerRep: clients, Warmup: 20 * pt.Replicas, Measure: 100 * pt.Replicas, Seed: seed,
				}
				r, _ := RunReads(p)
				out = append(out, row("scaling_clones", cs, "clones per minute", "prediction", pt.ClonesPerMin, r.ClonesPerMin,
					"every clone costs the measured baseline clone time on a shared host CPU; freshness checks and store latency ignored"))
			}
			if pt.PushesPerMin <= 0 {
				continue
			}
			clients := max(1, sc.PushClients)
			switch ser.Kind {
			case "sync-replica":
				p := TPCParams{
					R: pt.Replicas, OneWay: Fixed(ser.SimLatencyMs), Phases: 1, LocalFirst: true, Ack: "all",
					PhaseSvcMs: []Dist{Fixed(cal.PushBaselineMs / 2)}, ClientCPUMs: Fixed(cal.PushBaselineMs / 2), SharedCores: cores,
					Clients: clients, Warmup: 10, Measure: 150, Seed: seed,
				}
				r, _ := RunTPC(p)
				out = append(out, row("scaling_pushes", cs, "pushes per minute", "prediction", pt.PushesPerMin, r.PushesPerSec*60,
					"the measured push p50 is split half client CPU, half server apply CPU on every replica (an assumption)"))
			case "halyard":
				put := ser.SimLatencyMs
				p := WALParams{
					Nodes: pt.Replicas, Routing: "any", TotalClients: clients,
					Store:   ObjClass{Put: Fixed(put), PutIf: Fixed(put), Get: Fixed(0.5), MBps: 1e9},
					LocalMs: Fixed(cal.PushBaselineMs), SharedCores: cores, NodeCores: cores, PackBytes: Fixed(1),
					ParallelStage: false, LocalSerialize: true, MaxBatch: 1, Warmup: 20, Measure: 400, Seed: seed,
				}
				r, _ := RunWAL(p)
				out = append(out, row("scaling_pushes", cs, "pushes per minute", "prediction", pt.PushesPerMin, r.PushesPerSec*60,
					fmt.Sprintf("conditional PUT and PUT delayed %.0f ms, GET assumed 0.5 ms; model conflicts/push %.2f vs measured %.2f", put, r.ConflictsPerPush, pt.CASPerPush)))
			}
		}
	}
	return out
}
