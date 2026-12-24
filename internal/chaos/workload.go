package chaos

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/compaction"
	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

// Config is one chaos run. Everything random derives from Seed.
type Config struct {
	Seed         int64
	Workers      int
	OpsPerWorker int
	Branches     int
	Repo         string
	// PushPct is the percentage of client operations that are pushes (rest are reads).
	PushPct int
	// StalePct of fresh pushes are built on a deliberately outdated old value.
	StalePct int
	// RetryPct is the chance a client re-sends a push whose outcome was unknown.
	RetryPct int
	// ReaderWorkers makes the last N workers read-only and every other worker
	// push-only (0: all workers mix pushes and reads by PushPct).
	ReaderWorkers int
	// Nemesis enables fault injection; NemesisGap is the mean pause between faults.
	Nemesis    bool
	NemesisGap time.Duration
	// Mix weights nemesis actions by kind (default DefaultMix).
	Mix map[Kind]int
	// OpTimeout bounds one client or maintenance call (default 2s).
	OpTimeout time.Duration
	// Retention is the Collect retention window (default 300ms).
	Retention time.Duration
	// QuiesceTimeout bounds how long a healed node may take to serve its final read (default 30s: a healed node may have to rebuild a long log on a machine loaded by other work).
	QuiesceTimeout time.Duration
	// MinMerge is the compaction merge threshold (default 3).
	MinMerge int

	Cluster ClusterConfig
	Check   Options
	// Setup, if set, runs once after the cluster started and before the
	// workload (mutation tests use it to install store latency).
	Setup func(*Cluster)
}

// DefaultMix is the default nemesis action distribution.
var DefaultMix = map[Kind]int{
	KindKill: 4, KindRestart: 4, KindWipe: 3, KindGossip: 4, KindFault: 8, KindHeal: 4,
	KindCompact: 8, KindCollect: 4, KindEvict: 4, KindScrub: 4,
}

func (c *Config) defaults() {
	if c.Workers == 0 {
		c.Workers = 4
	}
	if c.OpsPerWorker == 0 {
		c.OpsPerWorker = 60
	}
	if c.Branches == 0 {
		c.Branches = 3
	}
	if c.Repo == "" {
		c.Repo = "chaos/repo"
	}
	if c.PushPct == 0 {
		c.PushPct = 60
	}
	if c.StalePct == 0 {
		c.StalePct = 15
	}
	if c.RetryPct == 0 {
		c.RetryPct = 70
	}
	if c.NemesisGap == 0 {
		c.NemesisGap = 8 * time.Millisecond
	}
	if c.Mix == nil {
		c.Mix = DefaultMix
	}
	if c.OpTimeout == 0 {
		c.OpTimeout = 2 * time.Second
	}
	if c.Retention == 0 {
		c.Retention = 300 * time.Millisecond
	}
	if c.QuiesceTimeout == 0 {
		c.QuiesceTimeout = 30 * time.Second
	}
	if c.MinMerge == 0 {
		c.MinMerge = 3
	}
	if c.Cluster.Nodes == 0 {
		c.Cluster.Nodes = 3
	}
}

// planned is one pre-drawn client operation. Planning ahead (instead of
// drawing from the generator while running) keeps the operation stream a pure
// function of the seed even though results change what a worker does next.
type planned struct {
	push     bool
	branch   int
	nodeDraw float64
	stale    bool
	retry    bool
	blobSeed int64
	staleSel float64
}

func plan(cfg Config, worker int) []planned {
	rng := rand.New(rand.NewSource(cfg.Seed*7919 + int64(worker)*104729 + 1))
	out := make([]planned, cfg.OpsPerWorker)
	for i := range out {
		out[i] = planned{
			push:     rng.Intn(100) < cfg.PushPct,
			branch:   rng.Intn(cfg.Branches),
			nodeDraw: rng.Float64(),
			stale:    rng.Intn(100) < cfg.StalePct,
			retry:    rng.Intn(100) < cfg.RetryPct,
			blobSeed: rng.Int63(),
			staleSel: rng.Float64(),
		}
		if cfg.ReaderWorkers > 0 {
			out[i].push = worker < cfg.Workers-cfg.ReaderWorkers
		}
	}
	return out
}

// beliefs is what clients know about each ref: only values that were really
// acknowledged or observed, so every value a client builds on exists.
type beliefs struct {
	mu   sync.Mutex
	hist map[string][]string
}

func (b *beliefs) observe(ref, v string) {
	if v == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, x := range b.hist[ref] {
		if x == v {
			return
		}
	}
	b.hist[ref] = append(b.hist[ref], v)
}

func (b *beliefs) latest(ref string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.hist[ref]
	if len(h) == 0 {
		return ""
	}
	return h[len(h)-1]
}

// outdated picks a value that is not the latest known one (possibly absent).
func (b *beliefs) outdated(ref string, sel float64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.hist[ref]
	if len(h) == 0 {
		return ""
	}
	cands := append([]string{""}, h[:len(h)-1]...)
	return cands[int(sel*float64(len(cands)))%len(cands)]
}

type pendingPush struct {
	opID      int
	ref       string
	old, new_ string
	pack      []byte
}

type runner struct {
	cfg  Config
	cl   *Cluster
	rec  *Recorder
	bel  *beliefs
	refs []string
	t0   time.Time
	// unavailable lists nodes that could not serve a read after all faults were healed.
	unavailable []string
}

func zeroIf(s string) string {
	if s == "" {
		return wal.ZeroSHA
	}
	return s
}

func (r *runner) pickUp(draw float64) *Slot {
	ups := r.cl.Up()
	if len(ups) == 0 {
		return nil
	}
	return ups[int(draw*float64(len(ups)))%len(ups)]
}

func (r *runner) begin(kind Kind, worker int, node string) *Op {
	op := r.rec.Begin(kind, worker, node)
	op.WallNS = int64(time.Since(r.t0))
	return op
}

func (r *runner) worker(w int, wg *sync.WaitGroup) {
	defer wg.Done()
	var pending *pendingPush
	for i, p := range plan(r.cfg, w) {
		slot := r.pickUp(p.nodeDraw)
		if slot == nil {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		if p.push {
			pending = r.doPush(w, i, p, slot, pending)
		} else {
			r.doRead(w, slot, false)
		}
	}
}

func (r *runner) doPush(w, i int, p planned, slot *Slot, pending *pendingPush) *pendingPush {
	var spec pendingPush
	op := r.begin(KindPush, w, slot.Name)
	if pending != nil && p.retry {
		spec = *pending
		op.RetryOf = pending.opID
	} else {
		ref := r.refs[p.branch]
		old := r.bel.latest(ref)
		if p.stale {
			old = r.bel.outdated(ref, p.staleSel)
			op.Stale = true
		}
		c := MakeCommit(rand.New(rand.NewSource(p.blobSeed)), old, fmt.Sprintf("seed=%d w=%d i=%d", r.cfg.Seed, w, i))
		spec = pendingPush{ref: ref, old: old, new_: c.SHA, pack: c.Pack}
	}
	op.Ref, op.Old, op.New = spec.ref, spec.old, spec.new_
	n, nctx, ok := slot.Acquire()
	if !ok {
		r.rec.End(op, ResError, fmt.Errorf("node went down before the request"))
		spec.opID = op.ID
		return &spec
	}
	ctx, cancel := context.WithTimeout(nctx, r.cfg.OpTimeout)
	defer cancel()
	res, err := n.Push(ctx, r.cfg.Repo, []git.Command{{Ref: spec.ref, Old: zeroIf(spec.old), New: spec.new_}}, spec.pack)
	switch {
	case err != nil:
		r.rec.End(op, ResError, err)
		spec.opID = op.ID
		return &spec
	case res.UnpackErr != "":
		r.rec.End(op, ResUnpack, fmt.Errorf("%s", res.UnpackErr))
	case len(res.Failed) > 0:
		r.rec.End(op, ResRejected, fmt.Errorf("%v", res.Failed))
	default:
		r.rec.End(op, ResOK, nil)
		r.bel.observe(spec.ref, spec.new_)
	}
	return nil
}

// readRefs is the read path of a client: the freshness check followed by the
// ref listing, exactly what the git advertisement does.
func (r *runner) doRead(w int, slot *Slot, final bool) bool {
	op := r.begin(KindRead, w, slot.Name)
	op.Final = final
	n, nctx, ok := slot.Acquire()
	if !ok {
		r.rec.End(op, ResError, fmt.Errorf("node down"))
		return false
	}
	ctx, cancel := context.WithTimeout(nctx, r.cfg.OpTimeout)
	defer cancel()
	lr, release, err := n.Acquire(ctx, r.cfg.Repo)
	var all map[string]string
	if err == nil {
		all, err = lr.Refs(ctx)
		release()
	}
	if err != nil {
		r.rec.End(op, ResError, err)
		return false
	}
	op.Refs = map[string]string{}
	for _, ref := range r.refs {
		op.Refs[ref] = all[ref]
		r.bel.observe(ref, all[ref])
	}
	r.rec.End(op, ResOK, nil)
	return true
}

// Report is the outcome of one run.
type Report struct {
	Seed       int64
	Config     Config
	History    []*Op
	Violations []Violation
	Counts     map[string]int
	IndexSeq   uint64
	Refs       []string
	// Stats describing what happened to the system.
	Elapsed time.Duration
}

// Failed reports whether any check failed.
func (rp *Report) Failed() bool { return len(rp.Violations) > 0 }

// Run executes one chaos run and checks it.
func Run(tb TB, cfg Config) *Report {
	tb.Helper()
	cfg.defaults()
	cfg.Cluster.Nodes = max(cfg.Cluster.Nodes, 1)
	cl := NewCluster(tb, cfg.Cluster)
	if cfg.Setup != nil {
		cfg.Setup(cl)
	}
	r := &runner{cfg: cfg, cl: cl, rec: &Recorder{}, bel: &beliefs{hist: map[string][]string{}}, t0: time.Now()}
	for i := 0; i < cfg.Branches; i++ {
		r.refs = append(r.refs, fmt.Sprintf("refs/heads/b%d", i))
	}
	var wg sync.WaitGroup
	for w := 0; w < cfg.Workers; w++ {
		wg.Add(1)
		go r.worker(w, &wg)
	}
	stop := make(chan struct{})
	var nwg sync.WaitGroup
	if cfg.Nemesis {
		nwg.Add(1)
		go func() { defer nwg.Done(); r.nemesis(stop) }()
	}
	wg.Wait()
	close(stop)
	nwg.Wait()
	cl.Heal()
	r.quiesce()
	rep := r.verify()
	rep.Elapsed = time.Since(r.t0)
	return rep
}

// package be used from tests and from other tools.
type TB interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
	TempDir() string
	Cleanup(func())
}

// nemesis injects one fault at a time until stop is closed.
func (r *runner) nemesis(stop <-chan struct{}) {
	rng := rand.New(rand.NewSource(r.cfg.Seed*31 + 17))
	kinds := []Kind{KindKill, KindRestart, KindWipe, KindGossip, KindFault, KindHeal, KindCompact, KindCollect, KindEvict, KindScrub}
	total := 0
	for _, k := range kinds {
		total += r.cfg.Mix[k]
	}
	for {
		gap := time.Duration(rng.Int63n(int64(2*r.cfg.NemesisGap)) + 1)
		select {
		case <-stop:
			return
		case <-time.After(gap):
		}
		pick := rng.Intn(total)
		var kind Kind
		for _, k := range kinds {
			if pick < r.cfg.Mix[k] {
				kind = k
				break
			}
			pick -= r.cfg.Mix[k]
		}
		r.step(kind, rng)
	}
}

func (r *runner) anySlot(rng *rand.Rand) *Slot { return r.cl.Slots[rng.Intn(len(r.cl.Slots))] }

func (r *runner) step(kind Kind, rng *rand.Rand) {
	cl := r.cl
	switch kind {
	case KindKill:
		ups := cl.Up()
		if len(ups) < 2 {
			return
		}
		s := ups[rng.Intn(len(ups))]
		op := r.begin(KindKill, -1, s.Name)
		cl.Kill(s)
		r.rec.End(op, ResOK, nil)
	case KindRestart:
		downs := cl.Down()
		if len(downs) == 0 {
			return
		}
		s := downs[rng.Intn(len(downs))]
		wipe := rng.Intn(3) == 0
		op := r.begin(KindRestart, -1, s.Name)
		op.Info = fmt.Sprintf("wipe=%v", wipe)
		cl.Restart(s, wipe)
		r.rec.End(op, ResOK, nil)
	case KindWipe:
		s := r.anySlot(rng)
		op := r.begin(KindWipe, -1, s.Name)
		var err error
		viaNode := rng.Intn(2) == 0
		if n, _, ok := s.Acquire(); ok && viaNode {
			// The node's own wipe (admin fault): serialized with its requests.
			op.Info = "node.Wipe"
			err = n.Wipe()
		} else {
			op.Info = "external rename"
			err = cl.WipeDisk(s)
		}
		r.rec.End(op, resOf(err), err)
	case KindGossip:
		s := r.anySlot(rng)
		drops := []float64{0, 0, 0.3, 0.7, 1}
		drop := drops[rng.Intn(len(drops))]
		delay := time.Duration(rng.Intn(25)) * time.Millisecond
		jitter := time.Duration(rng.Intn(25)) * time.Millisecond
		op := r.begin(KindGossip, -1, s.Name)
		op.Info = fmt.Sprintf("drop=%.1f delay=%v jitter=%v", drop, delay, jitter)
		cl.SetGossipFaults(s, drop, delay, jitter)
		r.rec.End(op, ResOK, nil)
	case KindFault:
		r.storeFault(rng)
	case KindHeal:
		op := r.begin(KindHeal, -1, "")
		cl.Faulty.ClearRules()
		cl.Faulty.SetDown(false)
		for _, s := range cl.Slots {
			cl.SetGossipFaults(s, 0, 0, 0)
		}
		r.rec.End(op, ResOK, nil)
	case KindCompact, KindCollect, KindEvict, KindScrub:
		s := r.anySlot(rng)
		r.maintenance(kind, s)
	}
}

func resOf(err error) Result {
	if err != nil {
		return ResError
	}
	return ResOK
}

// storeFault installs one object store fault in front of every node.
func (r *runner) storeFault(rng *rand.Rand) {
	f := r.cl.Faulty
	op := r.begin(KindFault, -1, "")
	defer func() { r.rec.End(op, ResOK, nil) }()
	times := 1 + rng.Intn(3)
	switch rng.Intn(8) {
	case 0:
		op.Info = fmt.Sprintf("error before putif index x%d", times)
		f.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json", Times: times})
	case 1:
		op.Info = fmt.Sprintf("error after putif index (ack lost) x%d", times)
		f.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json", After: true, Times: times})
	case 2:
		op.Info = fmt.Sprintf("error before put pack x%d", times)
		f.AddRule(storage.Rule{Op: "put", KeyContains: "/packs/", Times: times})
	case 3:
		op.Info = fmt.Sprintf("error after put wal entry x%d", times)
		f.AddRule(storage.Rule{Op: "put", KeyContains: "/wal/", After: true, Times: times})
	case 4:
		d := time.Duration(1+rng.Intn(8)) * time.Millisecond
		op.Info = fmt.Sprintf("delay all store ops %v", d)
		f.AddRule(storage.Rule{Op: "*", Delay: d})
	case 5:
		d := time.Duration(5+rng.Intn(25)) * time.Millisecond
		op.Info = fmt.Sprintf("delay index reads %v", d)
		f.AddRule(storage.Rule{Op: "getifchanged", KeyContains: "index.json", Delay: d})
	case 6:
		op.Info = fmt.Sprintf("error on get x%d", times)
		f.AddRule(storage.Rule{Op: "get", Times: times})
	case 7:
		d := time.Duration(10+rng.Intn(50)) * time.Millisecond
		op.Info = fmt.Sprintf("full outage %v", d)
		f.SetDown(true)
		time.Sleep(d)
		f.SetDown(false)
	}
}

func (r *runner) maintenance(kind Kind, s *Slot) {
	op := r.begin(kind, -1, s.Name)
	n, nctx, ok := s.Acquire()
	if !ok {
		r.rec.End(op, ResError, fmt.Errorf("node down"))
		return
	}
	ctx, cancel := context.WithTimeout(nctx, r.cfg.OpTimeout)
	defer cancel()
	var err error
	switch kind {
	case KindCompact:
		c := &compaction.Compactor{Store: n.Cfg.Store, Replica: n.Replica, Node: s.Name, Log: testkit.Quiet, MinMerge: r.cfg.MinMerge, RepackLocal: true, Unsafe: true}
		var res *compaction.Result
		if res, err = c.Compact(ctx, r.cfg.Repo); err == nil {
			op.Info = fmt.Sprintf("merges=%d", res.Merges)
		}
	case KindCollect:
		c := &compaction.Compactor{Store: n.Cfg.Store, Replica: n.Replica, Node: s.Name, Log: testkit.Quiet, Unsafe: true}
		var del int
		if del, err = c.Collect(ctx, r.cfg.Repo, r.cfg.Retention); err == nil {
			op.Info = fmt.Sprintf("deleted=%d", del)
		}
	case KindEvict:
		op.Info = fmt.Sprintf("evicted=%d", n.EvictIdle(0))
	case KindScrub:
		var rebuilt bool
		if rebuilt, err = n.Scrub(ctx, r.cfg.Repo); err == nil {
			op.Info = fmt.Sprintf("rebuilt=%v", rebuilt)
		}
	}
	r.rec.End(op, resOf(err), err)
}

// quiesce lets every node settle and records one final read per node. The
// faults are healed by now, so a failing final read is retried.
func (r *runner) quiesce() {
	for _, s := range r.cl.Slots {
		deadline := time.Now().Add(r.cfg.QuiesceTimeout)
		ok := r.doRead(-1, s, true)
		for !ok && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			ok = r.doRead(-1, s, true)
		}
		if !ok {
			r.unavailable = append(r.unavailable, s.Name)
		}
	}
}
