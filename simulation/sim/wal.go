package sim

import (
	"fmt"
	"math"
	"math/rand/v2"
)

// ObjClass is an object store latency class. All numbers are free parameters
// (assumptions), not measurements of any real service.
type ObjClass struct {
	Name   string  `json:"name"`
	Put    Dist    `json:"put_ms"`    // unconditional PUT of a small object
	PutIf  Dist    `json:"put_if_ms"` // conditional PUT (If-Match) of the index
	Get    Dist    `json:"get_ms"`    // GET of the index (200)
	Get304 Dist    `json:"get_304_ms"`
	MBps   float64 `json:"stream_mb_per_s"` // per stream transfer rate for large bodies
	// IndexGetLimitPerSec caps conditional GETs per second on the single index
	// key (0 = unlimited). Used by the read model only.
	IndexGetLimitPerSec float64 `json:"index_get_limit_per_s"`
}

// WALParams configures the WAL on object store write model.
//
// One push: local receive CPU on the node, then PUT pack and PUT entry (in
// parallel or sequentially), then the publish read-modify-write of the index:
// GET index, local index CPU, conditional PUT. A CAS failure waits a jittered
// exponential backoff and repeats the whole read-modify-write.
type WALParams struct {
	Nodes   int    `json:"writer_nodes"`
	Routing string `json:"routing"` // "primary": all index writes on node 0; "any": every node publishes
	// ClientsPerNode is the closed loop concurrency per node. If
	// ArrivalPerSec > 0 the model is open loop instead: Poisson arrivals at
	// that aggregate rate spread uniformly over the nodes.
	ClientsPerNode int `json:"clients_per_node"`
	// TotalClients, if > 0, overrides ClientsPerNode: that many closed loop
	// clients attach round robin to the nodes.
	TotalClients  int     `json:"total_clients"`
	ArrivalPerSec float64 `json:"arrival_per_s"`
	ThinkMs       Dist    `json:"think_ms"`

	Store ObjClass `json:"object_store"`

	LocalMs       Dist `json:"local_receive_cpu_ms"` // git receive-pack work per push
	NodeCores     int  `json:"node_cores"`
	SharedCores   int  `json:"shared_cores"` // >0: all nodes share one host CPU (validation)
	PackBytes     Dist `json:"pack_bytes"`
	ParallelStage bool `json:"parallel_stage"`
	ForwardMs     Dist `json:"forward_one_way_ms"` // gateway to primary hop when Routing=primary

	LocalSerialize bool    `json:"local_serialize"` // one index publish in flight per node
	BatchWindowMs  float64 `json:"batch_window_ms"`
	MaxBatch       int     `json:"max_batch"`

	IndexBaseCPUMs     float64 `json:"index_base_cpu_ms"`
	IndexPerEntryCPUUs float64 `json:"index_per_entry_cpu_us"`
	GossipSendUs       float64 `json:"gossip_send_cpu_us_per_replica"`
	Replicas           int     `json:"replicas"`

	BackoffBaseMs float64 `json:"backoff_base_ms"`
	BackoffMaxMs  float64 `json:"backoff_max_ms"`
	MaxAttempts   int     `json:"max_attempts"`

	Compaction WALCompaction `json:"compaction"`

	Warmup  int    `json:"warmup_pushes"`
	Measure int    `json:"measure_pushes"`
	Seed    uint64 `json:"seed"`
}

// WALCompaction configures background compaction on the primary (node 0).
type WALCompaction struct {
	Enabled      bool             `json:"enabled"`
	Policy       CompactionPolicy `json:"policy"`
	MergeFixedMs float64          `json:"merge_fixed_cpu_ms"`
	MergeMBps    float64          `json:"merge_cpu_mb_per_s"` // repack throughput of one core
	Shrink       float64          `json:"merge_shrink"`
}

// WALResult is the outcome of one WAL run.
type WALResult struct {
	Params           WALParams `json:"params"`
	PushesPerSec     float64   `json:"pushes_per_s"`
	Latency          Summary   `json:"push_latency"`
	ConflictsPerPush float64   `json:"cas_conflicts_per_push"` // push CAS only
	AttemptsPerPush  float64   `json:"cas_attempts_per_push"`
	GaveUp           int       `json:"gave_up"`
	MeanBatch        float64   `json:"mean_batch_size"`
	CASPerSec        float64   `json:"index_cas_per_s"`
	PointersMean     float64   `json:"index_pointers_mean"`
	PointersMax      int       `json:"index_pointers_max"`
	Compaction       struct {
		Merges       int     `json:"merges"`
		CPUCores     float64 `json:"primary_cpu_cores_used"` // mean cores busy on merges over the measured window
		BytesMerged  float64 `json:"bytes_merged"`
		BytesPushed  float64 `json:"bytes_pushed"`
		WriteAmp     float64 `json:"write_amplification"`
		CASConflicts int     `json:"cas_conflicts"`
	} `json:"compaction"`
	PrimaryCPUUtil float64 `json:"primary_cpu_utilization"`
	Failed         bool    `json:"failed"`
	SimSeconds     float64 `json:"sim_seconds"`
	Events         uint64  `json:"events"`
}

func (p *WALParams) defaults() {
	if p.Nodes == 0 {
		p.Nodes = 1
	}
	if p.Routing == "" {
		p.Routing = "primary"
	}
	if p.ClientsPerNode == 0 && p.ArrivalPerSec == 0 {
		p.ClientsPerNode = 1
	}
	if p.ThinkMs.Kind == "" {
		p.ThinkMs = Fixed(0)
	}
	if p.LocalMs.Kind == "" {
		p.LocalMs = Fixed(2)
	}
	if p.NodeCores == 0 {
		p.NodeCores = 4
	}
	if p.PackBytes.Kind == "" {
		p.PackBytes = Fixed(65536)
	}
	if p.ForwardMs.Kind == "" {
		p.ForwardMs = Fixed(0.3)
	}
	if p.MaxBatch == 0 {
		p.MaxBatch = 1
	}
	if p.BackoffBaseMs == 0 {
		p.BackoffBaseMs = 2
	}
	if p.BackoffMaxMs == 0 {
		p.BackoffMaxMs = 100
	}
	if p.MaxAttempts == 0 {
		p.MaxAttempts = 64
	}
	if p.Warmup == 0 {
		p.Warmup = 50
	}
	if p.Measure == 0 {
		p.Measure = 2000
	}
	if p.Store.MBps == 0 {
		p.Store.MBps = 100
	}
	if p.Compaction.Shrink == 0 {
		p.Compaction.Shrink = 1
	}
	if p.Compaction.MergeMBps == 0 {
		p.Compaction.MergeMBps = 100
	}
}

func (p *WALParams) validate() error {
	if p.Routing != "primary" && p.Routing != "any" {
		return fmt.Errorf("wal: routing must be primary or any")
	}
	if p.Nodes < 1 || p.MaxBatch < 1 {
		return fmt.Errorf("wal: nodes and max_batch must be >= 1")
	}
	for _, d := range []Dist{p.ThinkMs, p.LocalMs, p.PackBytes, p.ForwardMs, p.Store.Put, p.Store.PutIf, p.Store.Get} {
		if err := d.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// walObserver lets tests inspect final model state.
var walObserver func(*walSim)

type walReq struct {
	t0    float64
	node  int // client's gateway node
	size  float64
	owner *walNode
	ack   func()
}

type walNode struct {
	id         int
	cpu        *Station
	pending    []*walReq
	publishing bool
	timerSet   bool
}

type walSim struct {
	p                          WALParams
	eng                        *Engine
	rP, rG, rB, rS, rC, rA, rF *rand.Rand

	version uint64
	ptrs    []int64
	nodes   []*walNode

	// counters
	acks, warmDone int
	lat            []float64
	measuring      bool
	tStart, tEnd   float64
	finished       bool
	batches        int
	batchEntries   int
	attempts       int
	conflicts      int
	gaveUp         int
	casOK          int
	ptrSum         float64
	ptrN           int
	ptrMax         int
	bytesPushed    float64

	compacting    bool
	cMerges       int
	cCPU          float64
	cBytes        float64
	cConf         int
	cCPUAtStart   float64
	cBytesAtStart float64
	pushedAtStart float64
	snapshot      struct{ attempts, conflicts, batches, batchEntries, casOK int }
}

func (w *walSim) pushOpFinish(req *walReq) {
	now := w.eng.Now()
	w.acks++
	if w.acks == w.p.Warmup {
		w.tStart = now
		w.measuring = true
		w.snapshot.attempts, w.snapshot.conflicts = w.attempts, w.conflicts
		w.snapshot.batches, w.snapshot.batchEntries, w.snapshot.casOK = w.batches, w.batchEntries, w.casOK
		w.cCPUAtStart, w.cBytesAtStart, w.pushedAtStart = w.cCPU, w.cBytes, w.bytesPushed
	}
	if w.acks > w.p.Warmup && !w.finished {
		w.lat = append(w.lat, now-req.t0)
		if w.acks == w.p.Warmup+w.p.Measure {
			w.tEnd = now
			w.finished = true
			w.eng.Stop()
		}
	}
}

// RunWAL runs the WAL model and returns steady state metrics.
func RunWAL(p WALParams) (WALResult, error) {
	p.defaults()
	res := WALResult{Params: p}
	if err := p.validate(); err != nil {
		return res, err
	}
	w := &walSim{p: p, eng: &Engine{}}
	w.rP, w.rG, w.rB = NewRand(p.Seed, 11), NewRand(p.Seed, 12), NewRand(p.Seed, 13)
	w.rS, w.rC, w.rA, w.rF = NewRand(p.Seed, 14), NewRand(p.Seed, 15), NewRand(p.Seed, 16), NewRand(p.Seed, 17)
	var shared *Station
	if p.SharedCores > 0 {
		shared = NewStation(w.eng, "host", p.SharedCores)
	}
	for i := 0; i < p.Nodes; i++ {
		cpu := shared
		if cpu == nil {
			cpu = NewStation(w.eng, fmt.Sprintf("node%d", i), p.NodeCores)
		}
		w.nodes = append(w.nodes, &walNode{id: i, cpu: cpu})
	}

	// one push, from a client attached to gateway node g
	var doPush func(g int, done func())
	doPush = func(g int, done func()) {
		req := &walReq{t0: w.eng.Now(), node: g}
		req.size = math.Max(1, p.PackBytes.Sample(w.rS))
		exec := g
		hop := 0.0
		if p.Routing == "primary" {
			exec = 0
			if g != 0 {
				hop = p.ForwardMs.Sample(w.rF)
			}
		}
		req.owner = w.nodes[exec]
		w.bytesPushed += req.size
		w.eng.After(hop, func() {
			req.owner.cpu.Submit(p.LocalMs.Sample(w.rC), func() {
				req.ack = func() {
					back := 0.0
					if g != 0 && p.Routing == "primary" {
						back = p.ForwardMs.Sample(w.rF)
					}
					w.eng.After(back, func() {
						w.pushOpFinish(req)
						done()
					})
				}
				w.stage(req, func() { w.enqueue(req) })
			})
		})
	}

	if p.ArrivalPerSec > 0 {
		perNode := p.ArrivalPerSec / float64(p.Nodes)
		for n := 0; n < p.Nodes; n++ {
			n := n
			var arrive func()
			arrive = func() {
				doPush(n, func() {})
				w.eng.After(w.rA.ExpFloat64()*1000/perNode, arrive)
			}
			w.eng.After(w.rA.ExpFloat64()*1000/perNode, arrive)
		}
	} else {
		nc := p.Nodes * p.ClientsPerNode
		if p.TotalClients > 0 {
			nc = p.TotalClients
		}
		for c := 0; c < nc; c++ {
			n := c % p.Nodes
			var loop func()
			loop = func() {
				doPush(n, func() { w.eng.After(p.ThinkMs.Sample(w.rA), loop) })
			}
			// stagger starts so closed loop clients are not phase locked
			w.eng.After(w.rA.Float64()*p.LocalMs.MeanValue()*2, loop)
		}
	}
	// Horizon: an overloaded open loop system never completes its window
	// (FIFO CPU shared by receives and the publisher collapses), so give up
	// after a generous multiple of the ideal duration.
	horizon := 1e9
	if p.ArrivalPerSec > 0 {
		horizon = float64(p.Warmup+p.Measure)/p.ArrivalPerSec*1000*20 + 60000
	}
	w.eng.Run(horizon)
	if walObserver != nil {
		walObserver(w)
	}
	if !w.finished {
		res.Failed = true
		res.Events = w.eng.Events
		return res, nil
	}
	dur := w.tEnd - w.tStart
	res.SimSeconds = w.eng.Now() / 1000
	res.Events = w.eng.Events
	res.PushesPerSec = float64(p.Measure) / (dur / 1000)
	res.Latency = Summarize(w.lat)
	b := w.batches - w.snapshot.batches
	be := w.batchEntries - w.snapshot.batchEntries
	if be > 0 {
		res.ConflictsPerPush = float64(w.conflicts-w.snapshot.conflicts) / float64(be)
		res.AttemptsPerPush = float64(w.attempts-w.snapshot.attempts) / float64(be)
	}
	if b > 0 {
		res.MeanBatch = float64(be) / float64(b)
	}
	res.CASPerSec = float64(w.casOK-w.snapshot.casOK) / (dur / 1000)
	res.GaveUp = w.gaveUp
	if w.ptrN > 0 {
		res.PointersMean = w.ptrSum / float64(w.ptrN)
	}
	res.PointersMax = w.ptrMax
	c := &res.Compaction
	c.Merges = w.cMerges
	c.CPUCores = (w.cCPU - w.cCPUAtStart) / dur
	c.BytesMerged = w.cBytes - w.cBytesAtStart
	c.BytesPushed = w.bytesPushed - w.pushedAtStart
	if c.BytesPushed > 0 {
		c.WriteAmp = c.BytesMerged / c.BytesPushed
	}
	c.CASConflicts = w.cConf
	res.PrimaryCPUUtil = w.nodes[0].cpu.Utilization()
	return res, nil
}
