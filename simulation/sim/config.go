package sim

import (
	"encoding/json"
	"fmt"
	"os"
)

// Config holds every default parameter and the sweep grids. All values are
// ASSUMPTIONS unless Calibration.Apply overrides them from a benchmark result.
type Config struct {
	Note     string              `json:"_note"`
	Seed     uint64              `json:"seed"`
	Classes  map[string]ObjClass `json:"object_store_classes"`
	TPC      TPCParams           `json:"spokes_3pc"`
	WAL      WALParams           `json:"wal"`
	WALClass string              `json:"wal_default_class"`
	Read     ReadParams          `json:"reads"`
	Lag      LagParams           `json:"replication_lag"`
	Sweeps   Sweeps              `json:"sweeps"`
}

// Sweeps lists the grids explored by `hsim run`.
type Sweeps struct {
	TPCSigma      float64   `json:"tpc_lognormal_sigma"`
	TPCTailProb   float64   `json:"tpc_bimodal_tail_prob"`
	TPCTailMult   float64   `json:"tpc_bimodal_tail_mult"`
	TPCReplicas   []int     `json:"tpc_replicas"`
	TPCOneWayMs   []float64 `json:"tpc_one_way_ms"`
	TPCLatSweepR  []int     `json:"tpc_latency_sweep_replicas"`
	TPCLatSweepMs []float64 `json:"tpc_latency_sweep_ms"`
	WALPutMedians []float64 `json:"wal_put_median_ms"`
	WALWriters    []int     `json:"wal_writer_counts"`
	WALBatches    []int     `json:"wal_batch_sizes"`
	WALNodeCounts []int     `json:"wal_writer_node_counts"`
	WALReplicas   []int     `json:"wal_replica_counts"`
	ReadReplicas  []int     `json:"read_replica_counts"`
	LagLoss       []float64 `json:"lag_loss_probs"`
	LagIntervals  []float64 `json:"lag_intervals_ms"`
	CompactPushes []int     `json:"compaction_push_counts"`
}

// DefaultConfig returns the assumptions used when no calibration is applied.
func DefaultConfig() Config {
	std := ObjClass{
		Name: "standard", Put: Bimodal(25, 0.40, 0.01, 4), PutIf: Bimodal(28, 0.40, 0.01, 4),
		Get: Lognormal(15, 0.35), Get304: Lognormal(12, 0.35), MBps: 80,
	}
	exp := ObjClass{
		Name: "express", Put: Bimodal(6, 0.30, 0.01, 4), PutIf: Bimodal(7, 0.30, 0.01, 4),
		Get: Lognormal(4, 0.30), Get304: Lognormal(3.5, 0.30), MBps: 300,
	}
	return Config{
		Note:    "SIMULATION PARAMETERS. Every value is an assumption (a free parameter), not a measurement of S3 or any other service, unless overridden by hsim -calibrate from benchmarks/results. See docs/simulation.md.",
		Seed:    1,
		Classes: map[string]ObjClass{"standard": std, "express": exp},
		TPC: TPCParams{
			R: 5, OneWay: Fixed(5), Phases: 3,
			PhaseSvcMs: []Dist{Fixed(1)}, PackApplyMs: Fixed(5), PackKiB: 64, EgressGbps: 10,
			Ack: "all", TimeoutMs: 1000, Clients: 64, Warmup: 20, Measure: 300, Seed: 1,
		},
		WALClass: "standard",
		WAL: WALParams{
			Nodes: 1, Routing: "primary", ClientsPerNode: 64,
			LocalMs: Lognormal(8, 0.3), NodeCores: 16,
			PackBytes: Fixed(65536), ParallelStage: true, ForwardMs: Fixed(0.3),
			LocalSerialize: true, MaxBatch: 1,
			IndexBaseCPUMs: 0.3, IndexPerEntryCPUUs: 6, GossipSendUs: 3, Replicas: 10,
			BackoffBaseMs: 2, BackoffMaxMs: 100, MaxAttempts: 64,
			Compaction: WALCompaction{Enabled: true, Policy: DefaultPolicy(), MergeFixedMs: 20, MergeMBps: 100, Shrink: 1},
			Warmup:     100, Measure: 3000, Seed: 1,
		},
		Read: ReadParams{
			R: 10, CoresPerReplica: 4, CloneMs: Lognormal(60, 0.35), CheckCPUMs: 0.2,
			ApplyMs: Lognormal(3, 0.3), Seed: 1,
		},
		Lag: LagParams{
			Replicas: 10, GossipDelay: Lognormal(1, 0.5), AntiEntropyMs: 1000,
			PackBytes: 65536, ApplyMs: Lognormal(3, 0.3), Pushes: 3000, Seed: 1,
		},
		Sweeps: Sweeps{
			TPCSigma: 0.3, TPCTailProb: 0.02, TPCTailMult: 8,
			TPCReplicas:   []int{1, 2, 3, 5, 8, 12, 25, 50, 75, 100, 250, 500, 1000},
			TPCOneWayMs:   []float64{1, 5, 20},
			TPCLatSweepR:  []int{3, 10, 50},
			TPCLatSweepMs: []float64{0.25, 0.5, 1, 2, 5, 10, 20, 50},
			WALPutMedians: []float64{2, 3, 5, 8, 12, 20, 30, 50, 80, 120},
			WALWriters:    []int{1, 2, 4, 8, 16, 32, 64, 128, 256},
			WALBatches:    []int{1, 2, 4, 8, 16, 32, 64},
			WALNodeCounts: []int{1, 2, 3, 4, 6, 8, 12, 16, 24, 32, 48, 64},
			WALReplicas:   []int{1, 3, 10, 25, 50, 75, 100, 250, 500, 1000},
			ReadReplicas:  []int{1, 2, 3, 5, 8, 10, 25, 50, 75, 100, 250, 500, 1000},
			LagLoss:       []float64{0, 0.01, 0.1, 0.5, 0.9, 1},
			LagIntervals:  []float64{100, 250, 500, 1000, 2000, 5000},
			CompactPushes: []int{16, 64, 256, 1024, 4096, 16384, 65536},
		},
	}
}

// Class returns the named object store class.
func (c *Config) Class(name string) (ObjClass, error) {
	o, ok := c.Classes[name]
	if !ok {
		return o, fmt.Errorf("unknown object store class %q", name)
	}
	return o, nil
}

// LoadConfig reads a JSON config; unset fields keep the defaults.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// MarshalConfig returns the indented JSON of cfg.
func MarshalConfig(cfg Config) ([]byte, error) {
	b, err := json.MarshalIndent(cfg, "", "  ")
	return append(b, '\n'), err
}

// Apply overrides service times from a calibration. It returns human readable
// lines describing each override, so reports can state exactly what was
// calibrated.
//
//	WAL.LocalMs        <- baseline push p50 (git receive-pack plus the git client
//	                      process on a loaded benchmark host), an upper bound for
//	                      server CPU; only applied when includeLocal is set
//	Read.CloneMs       <- baseline clone p50 (concurrent-clone workload)
func (cal *Calibration) Apply(cfg *Config, includeLocal bool) []string {
	var notes []string
	if includeLocal && cal.PushBaselineMs > 0 {
		cfg.WAL.LocalMs = Lognormal(cal.PushBaselineMs, 0.3)
		notes = append(notes, fmt.Sprintf("WAL local receive cost median = %.1f ms (baseline push p50, %s)", cal.PushBaselineMs, cal.Source))
	}
	if cal.CloneBaselineMs > 0 {
		cfg.Read.CloneMs = Lognormal(cal.CloneBaselineMs, 0.35)
		notes = append(notes, fmt.Sprintf("replica clone service median = %.1f ms (baseline concurrent-clone p50, %s)", cal.CloneBaselineMs, cal.Source))
	}
	return notes
}
