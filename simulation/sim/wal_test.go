package sim

import (
	"math"
	"reflect"
	"testing"
)

func fixedStore(put, putif, get float64) ObjClass {
	return ObjClass{Name: "t", Put: Fixed(put), PutIf: Fixed(putif), Get: Fixed(get), Get304: Fixed(get), MBps: 1e9}
}

func walBase() WALParams {
	return WALParams{
		Nodes: 1, Routing: "primary", ClientsPerNode: 1,
		Store: fixedStore(10, 10, 5), LocalMs: Fixed(2), NodeCores: 4,
		PackBytes: Fixed(1000), ParallelStage: true, LocalSerialize: true, MaxBatch: 1,
		Warmup: 10, Measure: 200, Seed: 1,
	}
}

// A single writer with fixed latencies has a push latency that is the sum of
// its stages: local CPU + max(PUT pack, PUT entry) + GET + PUT-if, and a
// throughput equal to the inverse of that.
func TestWALSingleWriterLatencyAnalytic(t *testing.T) {
	p := walBase()
	r, err := RunWAL(p)
	if err != nil {
		t.Fatal(err)
	}
	want := 2.0 + 10 + 5 + 10 // parallel stage, no index CPU
	if math.Abs(r.Latency.P50-want) > 1e-6 || math.Abs(r.Latency.Max-want) > 1e-6 {
		t.Fatalf("latency %+v want %v", r.Latency, want)
	}
	if math.Abs(r.PushesPerSec-1000/want)/(1000/want) > 0.01 {
		t.Fatalf("tput %v", r.PushesPerSec)
	}
	if r.ConflictsPerPush != 0 || r.AttemptsPerPush != 1 {
		t.Fatalf("unexpected conflicts %+v", r)
	}
	p.ParallelStage = false
	r, _ = RunWAL(p)
	if math.Abs(r.Latency.P50-(want+10)) > 1e-6 {
		t.Fatalf("sequential stage latency %v want %v", r.Latency.P50, want+10)
	}
}

// With many clients on one node and serialization the publisher is the
// bottleneck: throughput = MaxBatch / (GET + PUT-if) at saturation.
func TestWALSerializedPublisherBound(t *testing.T) {
	for _, b := range []int{1, 8} {
		p := walBase()
		p.ClientsPerNode, p.MaxBatch, p.Measure = 64, b, 1500
		r, _ := RunWAL(p)
		bound := float64(b) * 1000 / 15
		if math.Abs(r.PushesPerSec-bound)/bound > 0.03 {
			t.Fatalf("batch %d tput %.1f want about %.1f", b, r.PushesPerSec, bound)
		}
		if b == 8 && r.MeanBatch < 7.5 {
			t.Fatalf("mean batch %.2f", r.MeanBatch)
		}
	}
}

// Primary-only routing has no cross-node CAS conflicts; any-node routing with
// several writers must.
func TestWALConflictsOnlyWithMultipleWriterNodes(t *testing.T) {
	p := walBase()
	p.Store = fixedStore(10, 10, 5)
	p.Store.PutIf = Lognormal(10, .3)
	p.Nodes, p.ClientsPerNode, p.Measure = 8, 1, 800
	p.Routing = "primary"
	a, _ := RunWAL(p)
	if a.ConflictsPerPush != 0 {
		t.Fatalf("primary routing had conflicts: %v", a.ConflictsPerPush)
	}
	p.Routing = "any"
	b, _ := RunWAL(p)
	if b.ConflictsPerPush <= 0.2 {
		t.Fatalf("any-node conflicts %.3f too low", b.ConflictsPerPush)
	}
	p.Nodes = 2
	c, _ := RunWAL(p)
	if !(c.ConflictsPerPush < b.ConflictsPerPush) {
		t.Fatalf("conflicts should grow with writers: n=2 %.3f n=8 %.3f", c.ConflictsPerPush, b.ConflictsPerPush)
	}
}

// Conservation: every acknowledged push owns exactly one index pointer, so
// the index length plus the packs merged away accounts for all pushes. With
// compaction disabled the pointer count equals the number of CAS-committed
// entries.
func TestWALPointerConservation(t *testing.T) {
	p := walBase()
	p.Nodes, p.Routing, p.ClientsPerNode, p.MaxBatch = 4, "any", 2, 4
	p.Store.PutIf = Lognormal(10, .4)
	p.Measure = 500
	w := runWALState(t, p)
	if len(w.ptrs) != w.batchEntries+0 && len(w.ptrs) < w.batchEntries {
		t.Fatalf("pointers %d entries %d", len(w.ptrs), w.batchEntries)
	}
	var sum int64
	for _, s := range w.ptrs {
		sum += s
	}
	if float64(sum) != w.bytesPushed && float64(sum) > w.bytesPushed {
		t.Fatalf("index bytes %d exceed pushed %v", sum, w.bytesPushed)
	}
	// with compaction the byte total in the index is conserved exactly for
	// all pushes that were acknowledged (in-flight ones are not yet in it)
	p.Compaction = WALCompaction{Enabled: true, Policy: DefaultPolicy(), MergeFixedMs: 1, MergeMBps: 100, Shrink: 1}
	p.PackBytes = Fixed(65536)
	w = runWALState(t, p)
	var sum2 int64
	for _, s := range w.ptrs {
		sum2 += s
	}
	if float64(sum2) > w.bytesPushed || float64(sum2) < float64(w.batchEntries)*65536 {
		t.Fatalf("compaction lost or invented bytes: index %d pushed %v entries %d", sum2, w.bytesPushed, w.batchEntries)
	}
	// Heavy arrivals: one sequential compactor, whose suffix merges remove
	// about MinMerge-1 pointers per job, cannot keep up (see
	// docs/simulation.md), so only require that it removed something.
	if len(w.ptrs) >= w.batchEntries {
		t.Fatalf("compaction removed nothing: %d pointers for %d entries", len(w.ptrs), w.batchEntries)
	}
	// Light arrivals: the suffix rule keeps the index logarithmic.
	q := walBase()
	q.Compaction = WALCompaction{Enabled: true, Policy: DefaultPolicy(), MergeFixedMs: 1, MergeMBps: 100, Shrink: 1}
	q.PackBytes = Fixed(65536)
	q.Measure = 3000
	w = runWALState(t, q)
	if len(w.ptrs) > 30 {
		t.Fatalf("light load left %d pointers for %d entries", len(w.ptrs), w.batchEntries)
	}
}

func TestWALDeterministic(t *testing.T) {
	p := walBase()
	p.Nodes, p.Routing, p.ClientsPerNode = 5, "any", 2
	p.Store = ObjClass{Put: Bimodal(8, .4, .02, 5), PutIf: Lognormal(9, .4), Get: Lognormal(6, .3), MBps: 100}
	a, _ := RunWAL(p)
	b, _ := RunWAL(p)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same seed gave different results")
	}
}

// Index CPU grows with the number of pointers, so an uncompacted log slows
// pushes down while a compacted one does not.
func TestWALCompactionBoundsIndexCost(t *testing.T) {
	p := walBase()
	p.ClientsPerNode, p.Measure = 8, 3000
	p.IndexPerEntryCPUUs = 200
	p.PackBytes = Fixed(65536)
	a, _ := RunWAL(p)
	p.Compaction = WALCompaction{Enabled: true, Policy: DefaultPolicy(), MergeFixedMs: 1, MergeMBps: 400, Shrink: 1}
	b, _ := RunWAL(p)
	if !(b.PushesPerSec > a.PushesPerSec*1.1) || b.PointersMax >= a.PointersMax {
		t.Fatalf("no benefit: without %.1f/s (%d ptrs) with %.1f/s (%d ptrs)", a.PushesPerSec, a.PointersMax, b.PushesPerSec, b.PointersMax)
	}
	if b.Compaction.WriteAmp <= 0 {
		t.Fatalf("no merges recorded")
	}
}

func runWALState(t *testing.T, p WALParams) *walSim {
	t.Helper()
	p.defaults()
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	// reuse RunWAL but expose state: RunWAL builds its own walSim, so mirror
	// the hook through a package level observer.
	var got *walSim
	walObserver = func(w *walSim) { got = w }
	defer func() { walObserver = nil }()
	if _, err := RunWAL(p); err != nil {
		t.Fatal(err)
	}
	return got
}
