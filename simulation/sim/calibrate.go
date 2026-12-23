package sim

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Calibration holds the few service time inputs the simulator takes from real
// benchmark output (benchmarks/results/*.json). Nothing here is invented: every
// field is copied from a result file, whose path and git commit are recorded.
type Calibration struct {
	Source       string  `json:"source_file"`
	GitCommit    string  `json:"git_commit"`
	GitDirty     bool    `json:"git_dirty"`
	CPU          string  `json:"cpu_model"`
	Cores        int     `json:"cpu_cores"`
	LoadAvgStart float64 `json:"loadavg_1m_at_start"`
	Note         string  `json:"note,omitempty"`

	// PushBaselineMs is the median incremental push of the baseline system
	// (one bare repo, no replication) on the many-small-commits workload: the
	// cost of one git receive-pack through HTTP including the git client
	// process on the same host. It is an upper bound for pure server CPU.
	PushBaselineMs    float64 `json:"push_baseline_p50_ms"`
	PushSyncReplicaMs float64 `json:"push_sync_replica_p50_ms"`
	PushSyncSimMs     float64 `json:"push_sync_replica_sim_p50_ms"`
	SyncSimOneWayMs   float64 `json:"sync_replica_sim_one_way_ms"`
	SyncReplicaCount  int     `json:"sync_replica_count"`
	// CloneBaselineMs is the median clone of the baseline system on the
	// concurrent-clone workload (medium repo).
	CloneBaselineMs float64 `json:"clone_baseline_p50_ms"`

	// wal_persistence scenario, keyed by payload KiB.
	WALTotalMs    map[int]float64 `json:"wal_total_p50_ms"`     // no injected latency
	WALTotalSimMs map[int]float64 `json:"wal_total_sim_p50_ms"` // with injected latency
	WALSimStoreMs float64         `json:"wal_injected_store_ms"`

	// replication_lag scenario.
	LagGossipP50Ms  float64 `json:"lag_gossip_p50_ms"`
	LagGossipMaxMs  float64 `json:"lag_gossip_max_ms"`
	LagAEP50Ms      float64 `json:"lag_anti_entropy_only_p50_ms"`
	LagAEMaxMs      float64 `json:"lag_anti_entropy_only_max_ms"`
	LagAEIntervalMs float64 `json:"anti_entropy_interval_ms"`

	// Scaling study (R from 1 up), when present.
	Scaling *CalScaling `json:"scaling,omitempty"`
}

// CalScaling is the subset of the replica scaling study needed for validation.
type CalScaling struct {
	Source        string           `json:"source_file"`
	WindowSeconds float64          `json:"window_seconds"`
	PushClients   int              `json:"push_clients"`
	ClonePerRep   int              `json:"clone_clients_per_replica"`
	Series        []CalScaleSeries `json:"series"`
}

// CalScaleSeries is one system's points.
type CalScaleSeries struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	Simulated    bool            `json:"simulated"`
	SimLatencyMs float64         `json:"sim_latency_ms"`
	Points       []CalScalePoint `json:"points"`
}

// CalScalePoint holds medians over repetitions.
type CalScalePoint struct {
	Replicas     int     `json:"replicas"`
	ClonesPerMin float64 `json:"clones_per_min"`
	PushesPerMin float64 `json:"pushes_per_min"`
	CPUCloneUtil float64 `json:"cpu_util_clone_pct"`
	CPUPushUtil  float64 `json:"cpu_util_push_pct"`
	CASPerPush   float64 `json:"cas_conflicts_per_push"`
}

type rawStat struct {
	Median float64 `json:"median"`
}

type rawResult struct {
	Meta struct {
		GitCommit string  `json:"git_commit"`
		GitDirty  bool    `json:"git_dirty"`
		CPUModel  string  `json:"cpu_model"`
		CPUCores  int     `json:"cpu_cores"`
		LoadAvg   float64 `json:"loadavg_1m_at_start"`
	} `json:"meta"`
	Config struct {
		Profile string         `json:"profile"`
		Flags   map[string]any `json:"flags"`
	} `json:"config"`
	Runs []struct {
		Workload string             `json:"workload"`
		System   string             `json:"system"`
		Summary  map[string]rawStat `json:"summary"`
	} `json:"runs"`
	Scenarios struct {
		WAL []struct {
			Label  string `json:"label"`
			Params struct {
				Payload int     `json:"payload_bytes"`
				SimMs   float64 `json:"sim_store_latency_ms"`
			} `json:"params"`
			Summary map[string]rawStat `json:"summary"`
		} `json:"wal_persistence"`
		Lag []struct {
			Label  string `json:"label"`
			Params struct {
				AE     float64 `json:"anti_entropy_ms"`
				Gossip bool    `json:"gossip"`
			} `json:"params"`
			Summary map[string]rawStat `json:"summary"`
		} `json:"replication_lag"`
	} `json:"scenarios"`
	Scaling *struct {
		Window float64 `json:"window_seconds"`
		Push   int     `json:"push_clients"`
		Clone  int     `json:"clone_clients_per_replica"`
		Series []struct {
			System struct {
				ID        string  `json:"id"`
				Kind      string  `json:"kind"`
				Simulated bool    `json:"simulated"`
				SimMs     float64 `json:"sim_latency_ms"`
			} `json:"system"`
			Points []struct {
				Replicas int                `json:"replicas"`
				Summary  map[string]rawStat `json:"summary"`
				Skipped  string             `json:"skipped"`
			} `json:"points"`
		} `json:"series"`
	} `json:"scaling"`
}

// LoadCalibration reads the newest usable result in dir (a benchmarks/results
// directory). A file is usable if it has runs or scaling data. When nothing is
// found it reads fallback (a calibration.json written earlier by SaveCalibration).
// Scaling data are merged from the newest file that has them.
func LoadCalibration(dir, fallback string) (*Calibration, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	sort.Strings(files) // names embed a UTC timestamp
	var cal *Calibration
	var scaling *CalScaling
	for i := len(files) - 1; i >= 0; i-- {
		b, err := os.ReadFile(files[i])
		if err != nil {
			continue
		}
		var rr rawResult
		if json.Unmarshal(b, &rr) != nil {
			continue
		}
		if cal == nil && len(rr.Runs) > 0 {
			c := fromRaw(&rr, files[i])
			cal = &c
		}
		if scaling == nil && rr.Scaling != nil && len(rr.Scaling.Series) > 0 {
			scaling = scalingFromRaw(&rr, files[i])
		}
		if cal != nil && scaling != nil {
			break
		}
	}
	if cal == nil && fallback != "" {
		b, err := os.ReadFile(fallback)
		if err != nil {
			return nil, fmt.Errorf("no benchmark results in %s and no fallback: %w", dir, err)
		}
		cal = &Calibration{}
		if err := json.Unmarshal(b, cal); err != nil {
			return nil, err
		}
		cal.Note = strings.TrimSpace(cal.Note + " (loaded from fallback " + filepath.Base(fallback) + ")")
	}
	if cal == nil {
		return nil, fmt.Errorf("no usable benchmark results in %s", dir)
	}
	if scaling != nil {
		cal.Scaling = scaling
	}
	return cal, nil
}

// LoadCalibrationFile reads one file, either a raw benchmark result or a
// calibration snapshot previously written by SaveCalibration.
func LoadCalibrationFile(path string) (*Calibration, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rr rawResult
	if json.Unmarshal(b, &rr) == nil && len(rr.Runs) > 0 {
		c := fromRaw(&rr, path)
		if rr.Scaling != nil && len(rr.Scaling.Series) > 0 {
			c.Scaling = scalingFromRaw(&rr, path)
		}
		return &c, nil
	}
	c := &Calibration{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// SaveCalibration writes c as indented JSON.
func SaveCalibration(path string, c *Calibration) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func get(m map[string]rawStat, k string) float64 { return m[k].Median }

func fromRaw(rr *rawResult, file string) Calibration {
	c := Calibration{
		Source: filepath.Base(file), GitCommit: rr.Meta.GitCommit, GitDirty: rr.Meta.GitDirty,
		CPU: rr.Meta.CPUModel, Cores: rr.Meta.CPUCores, LoadAvgStart: rr.Meta.LoadAvg,
		WALTotalMs: map[int]float64{}, WALTotalSimMs: map[int]float64{},
	}
	for _, r := range rr.Runs {
		switch {
		case r.Workload == "many-small-commits" && r.System == "baseline":
			c.PushBaselineMs = get(r.Summary, "inc_push_p50_ms")
		case r.Workload == "many-small-commits" && r.System == "sync-replica":
			c.PushSyncReplicaMs = get(r.Summary, "inc_push_p50_ms")
		case r.Workload == "many-small-commits" && strings.HasPrefix(r.System, "sync-replica-sim"):
			c.PushSyncSimMs = get(r.Summary, "inc_push_p50_ms")
			fmt.Sscanf(strings.TrimSuffix(strings.TrimPrefix(r.System, "sync-replica-sim"), "ms"), "%f", &c.SyncSimOneWayMs)
		case r.Workload == "concurrent-clone" && r.System == "baseline":
			c.CloneBaselineMs = get(r.Summary, "clone_ms")
		}
	}
	if v, ok := rr.Config.Flags["replicas"]; ok {
		fmt.Sscanf(fmt.Sprint(v), "%d", &c.SyncReplicaCount)
	}
	for _, s := range rr.Scenarios.WAL {
		kib := s.Params.Payload / 1024
		if s.Params.SimMs == 0 {
			c.WALTotalMs[kib] = get(s.Summary, "total_p50_ms")
		} else {
			c.WALTotalSimMs[kib] = get(s.Summary, "total_p50_ms")
			c.WALSimStoreMs = s.Params.SimMs
		}
	}
	for _, s := range rr.Scenarios.Lag {
		if s.Params.Gossip {
			c.LagGossipP50Ms, c.LagGossipMaxMs = get(s.Summary, "lag_p50_ms"), get(s.Summary, "lag_max_ms")
		} else {
			c.LagAEP50Ms, c.LagAEMaxMs, c.LagAEIntervalMs = get(s.Summary, "lag_p50_ms"), get(s.Summary, "lag_max_ms"), s.Params.AE
		}
	}
	return c
}

func scalingFromRaw(rr *rawResult, file string) *CalScaling {
	s := &CalScaling{Source: filepath.Base(file), WindowSeconds: rr.Scaling.Window, PushClients: rr.Scaling.Push, ClonePerRep: rr.Scaling.Clone}
	for _, ser := range rr.Scaling.Series {
		cs := CalScaleSeries{ID: ser.System.ID, Kind: ser.System.Kind, Simulated: ser.System.Simulated, SimLatencyMs: ser.System.SimMs}
		for _, pt := range ser.Points {
			if pt.Skipped != "" {
				continue
			}
			cs.Points = append(cs.Points, CalScalePoint{
				Replicas: pt.Replicas, ClonesPerMin: get(pt.Summary, "clones_per_min"), PushesPerMin: get(pt.Summary, "pushes_per_min"),
				CPUCloneUtil: get(pt.Summary, "cpu_util_clone_pct"), CPUPushUtil: get(pt.Summary, "cpu_util_push_pct"),
				CASPerPush: get(pt.Summary, "cas_conflicts_per_push"),
			})
		}
		s.Series = append(s.Series, cs)
	}
	return s
}
