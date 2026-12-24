package main

// Result JSON schema (schema_version 1). Every number in a result file is a
// measurement taken by this program on the machine described in Meta. See
// benchmarks/README.md for the field-by-field documentation.

const schemaVersion = 1

type Result struct {
	SchemaVersion int          `json:"schema_version"`
	Name          string       `json:"name"`
	StartedAt     string       `json:"started_at"`
	FinishedAt    string       `json:"finished_at"`
	Meta          Meta         `json:"meta"`
	Config        Config       `json:"config"`
	Workloads     []Workload   `json:"workloads"`
	Runs          []Run        `json:"runs"`
	Scenarios     Scenarios    `json:"scenarios"`
	Scaling       *Scaling     `json:"scaling,omitempty"`
	GroupCommit   *GroupCommit `json:"group_commit,omitempty"`
	Notes         []string     `json:"notes"`
	// Partial is true while a run is in progress or when it was cut short
	// (interrupt or time budget). A partial file is valid JSON and holds every
	// point finished so far; points not reached carry a skipped reason.
	Partial       bool   `json:"partial,omitempty"`
	PartialReason string `json:"partial_reason,omitempty"`
}

type Meta struct {
	GitCommit      string   `json:"git_commit"`
	GitDirty       bool     `json:"git_dirty"`
	GitDirtyPaths  []string `json:"git_dirty_paths,omitempty"`
	GoVersion      string   `json:"go_version"`
	GitVersion     string   `json:"git_version"`
	CPUModel       string   `json:"cpu_model"`
	CPUCores       int      `json:"cpu_cores"`
	RAMTotalMB     int64    `json:"ram_total_mb"`
	RAMAvailableMB int64    `json:"ram_available_mb_at_start"`
	Load1          float64  `json:"loadavg_1m_at_start"`
	Load1End       float64  `json:"loadavg_1m_at_end"`
	// Exploratory is true when the 1 minute load average at start or end exceeded 4
	// (the policy threshold for a 4 core machine): the numbers are contended.
	Exploratory       bool   `json:"exploratory_contended"`
	ExploratoryReason string `json:"exploratory_reason,omitempty"`
	Kernel            string `json:"kernel"`
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	WorkdirFS         string `json:"workdir_filesystem"`
	WorkdirDevice     string `json:"workdir_device"`
	DiskType          string `json:"disk_type"`
	DiskModel         string `json:"disk_model,omitempty"`
}

// Config records every flag and derived parameter of the run.
type Config struct {
	Profile        string            `json:"profile"`
	Flags          map[string]string `json:"flags"`
	Seed           uint64            `json:"seed"`
	Repetitions    int               `json:"repetitions"`
	WarmupReps     int               `json:"warmup_repetitions"`
	CachePolicy    string            `json:"cache_policy"`
	CachesDropped  bool              `json:"page_cache_dropped_between_reps"`
	Quorum         string            `json:"sync_replica_quorum"`
	Replicas       int               `json:"sync_replica_count"`
	ClientProtocol string            `json:"client_git_protocol"`
	Systems        []SystemSpec      `json:"systems"`
	MinIO          string            `json:"minio_status"`
}

// SystemSpec describes one system under test. Simulated latencies are model
// parameters, never measurements of a real network or object store.
type SystemSpec struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // baseline | sync-replica | halyard
	Description string `json:"description"`
	Simulated   bool   `json:"simulated"`
	// SimLatencyMS is the simulated one-way replica latency (sync-replica) or
	// the injected per-operation object store latency (halyard). 0 = none.
	SimLatencyMS float64 `json:"sim_latency_ms"`
	Backend      string  `json:"backend,omitempty"` // halyard: fs | s3
}

type Workload struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Params      map[string]any `json:"params"`
	Concurrency int            `json:"concurrency"`
}

// Stat summarises one metric across repetitions. Percentile metrics are
// computed within each repetition first and then summarised here.
type Stat struct {
	N      int      `json:"n"`
	Median float64  `json:"median"`
	Min    float64  `json:"min"`
	Max    float64  `json:"max"`
	Mean   float64  `json:"mean"`
	Stddev float64  `json:"stddev"`
	CILo   *float64 `json:"ci95_lo,omitempty"` // bootstrap CI of the median, only when n >= 5
	CIHi   *float64 `json:"ci95_hi,omitempty"`
}

// Run is one (workload, system) pair measured over several repetitions.
type Run struct {
	Workload    string          `json:"workload"`
	System      string          `json:"system"`
	Repetitions int             `json:"repetitions"`
	Failures    int             `json:"failures"`
	Summary     map[string]Stat `json:"summary"`
	Reps        []Rep           `json:"reps"`
	Skipped     string          `json:"skipped,omitempty"`
}

type Rep struct {
	Index         int                `json:"index"`
	WallMS        float64            `json:"wall_ms"`
	InitialPushMS float64            `json:"initial_push_ms"`
	PushMS        []float64          `json:"push_ms"`
	IncPushMS     []float64          `json:"incremental_push_ms,omitempty"`
	FetchMS       []float64          `json:"fetch_ms,omitempty"`
	CloneMS       []float64          `json:"clone_ms,omitempty"`
	CloneBytes    int64              `json:"clone_bytes,omitempty"`
	ConcCloneWall float64            `json:"concurrent_clone_wall_ms,omitempty"`
	Failures      int                `json:"failures"`
	StoredBytes   int64              `json:"stored_bytes_on_disk"`
	ObjStore      *ObjStoreIO        `json:"object_store,omitempty"`
	Resources     Resources          `json:"resources"`
	Metrics       map[string]float64 `json:"metrics"`
}

// ObjStoreIO counts bytes and calls through the counting Store wrapper.
type ObjStoreIO struct {
	BytesUp      int64            `json:"bytes_up"`      // Put and PutIf payloads
	BytesDown    int64            `json:"bytes_down"`    // Get and GetIfChanged payloads
	CASConflicts int64            `json:"cas_conflicts"` // PutIf calls rejected with a precondition failure (each forces a retry)
	Ops          map[string]int64 `json:"ops"`
}

// Resources are deltas over one repetition for the whole bench process tree
// (in-process servers, git children of the servers and the git clients).
type Resources struct {
	SelfReadBytes  int64   `json:"self_read_bytes"`  // /proc/self/io read_bytes (storage layer actually read)
	SelfWriteBytes int64   `json:"self_write_bytes"` // /proc/self/io write_bytes
	SelfRChar      int64   `json:"self_rchar"`
	SelfWChar      int64   `json:"self_wchar"`
	ChildBlocksIn  int64   `json:"children_block_reads"`  // RUSAGE_CHILDREN ru_inblock
	ChildBlocksOut int64   `json:"children_block_writes"` // RUSAGE_CHILDREN ru_oublock
	ChildCPUMS     float64 `json:"children_cpu_ms"`
	SelfCPUMS      float64 `json:"self_cpu_ms"`
	PeakRSSMB      float64 `json:"peak_rss_mb"`
	PeakHeapMB     float64 `json:"peak_heap_mb"`
	StartRSSMB     float64 `json:"start_rss_mb"`
	TotalAllocMB   float64 `json:"total_alloc_mb"`
	DiskWriteMBEst float64 `json:"disk_write_mb_est"` // self write_bytes + children oublock*512
	DiskReadMBEst  float64 `json:"disk_read_mb_est"`
}

type Scenarios struct {
	WAL         []ScenarioRun `json:"wal_persistence"`
	Replication []ScenarioRun `json:"replication_lag"`
	Recovery    []ScenarioRun `json:"recovery"`
	Compaction  CompactionRes `json:"compaction"`
}

// ScenarioRun is a labelled set of per-repetition metrics plus their summary.
type ScenarioRun struct {
	Label     string           `json:"label"`
	System    string           `json:"system"`
	Params    map[string]any   `json:"params"`
	Simulated bool             `json:"simulated"`
	Summary   map[string]Stat  `json:"summary"`
	Reps      []map[string]any `json:"reps"`
	Note      string           `json:"note,omitempty"`
}

type CompactionRes struct {
	Status string        `json:"status"` // skipped | measured
	Reason string        `json:"reason,omitempty"`
	Runs   []ScenarioRun `json:"runs,omitempty"`
}

// Scaling is the replica scaling study (clones and pushes per minute versus
// number of replicas). Replica counts are scaled down to what one 4 core host
// can run, and every node and client shares that host.
type Scaling struct {
	Replicas        []int           `json:"replica_counts"`
	WarmupSeconds   float64         `json:"window_warmup_seconds"`
	WindowSeconds   float64         `json:"window_seconds"`
	PushClients     int             `json:"push_clients"`
	ClonePerReplica int             `json:"clone_clients_per_replica"`
	RepoDescription string          `json:"repo"`
	Series          []ScalingSeries `json:"series"`
	Caveat          string          `json:"caveat"`
}

type ScalingSeries struct {
	System SystemSpec     `json:"system"`
	Points []ScalingPoint `json:"points"`
}

type ScalingPoint struct {
	Replicas int                  `json:"replicas"`
	Summary  map[string]Stat      `json:"summary"`
	Reps     []map[string]float64 `json:"reps"`
	Skipped  string               `json:"skipped,omitempty"`
}
