package chaos

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
)

// verify runs every check against the finished run. The object store is read
// directly (not through the fault injector): faults are a property of the
// nodes, the verifier reads the truth.
func (r *runner) verify() *Report {
	cl := r.cl
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rep := &Report{Seed: r.cfg.Seed, Config: r.cfg, Refs: r.refs, Counts: map[string]int{}}

	idx, _, err := index.Load(ctx, cl.Mem, r.cfg.Repo)
	if err != nil {
		rep.Violations = append(rep.Violations, Violation{Check: "index", Msg: "cannot load final index: " + err.Error()})
		rep.History = r.rec.History()
		return rep
	}
	rep.IndexSeq = idx.LastSeq

	// The durable index is the last, authoritative read of every ref.
	op := &Op{ID: -1, Worker: -1, Kind: KindRead, Node: "index", Final: true, Refs: map[string]string{}, Result: ResOK}
	for _, ref := range r.refs {
		op.Refs[ref] = idx.Refs[ref]
	}
	op.Invoke = r.rec.Tick()
	op.Complete = r.rec.Tick()
	hist := append(r.rec.History(), op)
	rep.History = hist

	for _, o := range hist {
		switch o.Kind {
		case KindPush:
			rep.Counts["push_"+string(o.Result)]++
		case KindRead:
			rep.Counts["read_"+string(o.Result)]++
		default:
			rep.Counts["nemesis_"+string(o.Kind)]++
		}
	}

	add := func(v []Violation) { rep.Violations = append(rep.Violations, v...) }
	add(CheckReads(hist, r.refs))
	add(CheckLinearizable(hist, r.refs, r.cfg.Check))
	add(CheckIndex(ctx, cl.Mem, r.cfg.Repo))

	// Every node must converge on the durable state.
	for _, o := range hist {
		if o.Kind == KindRead && o.Final && o.Result == ResOK && o.Node != "index" {
			for _, ref := range r.refs {
				if o.Refs[ref] != idx.Refs[ref] {
					add([]Violation{{Check: "convergence", Ref: ref, Ops: []*Op{o},
						Msg: fmt.Sprintf("after healing, %s reads %s but the durable index holds %s", o.Node, short(o.Refs[ref]), short(idx.Refs[ref]))}})
				}
			}
		}
	}

	for _, name := range r.unavailable {
		add([]Violation{{Check: "convergence", Msg: fmt.Sprintf("node %s could not serve a read within %v after every fault was healed", name, r.cfg.QuiesceTimeout)}})
	}

	// A brand new node materializes the repository from object storage only.
	v, err := node.New(node.Config{Name: "verifier", Store: cl.Mem, DataDir: cl.tb.TempDir(), Log: testkit.Quiet})
	if err != nil {
		cl.tb.Fatal(err)
	}
	// A log that already failed the index checks may never materialize; do not
	// spend a minute finding that out.
	fctx, fcancel := context.WithTimeout(ctx, 30*time.Second)
	if len(rep.Violations) > 0 {
		fcancel()
		fctx, fcancel = context.WithTimeout(ctx, 3*time.Second)
	}
	defer fcancel()
	lr, err := v.Fresh(fctx, r.cfg.Repo)
	if err != nil {
		add([]Violation{{Check: "durability", Msg: "a fresh node cannot materialize the repository from object storage: " + err.Error()}})
		return rep
	}
	if err := lr.Fsck(ctx); err != nil {
		add([]Violation{{Check: "durability", Msg: "fsck of the rebuilt repository failed: " + err.Error()}})
	}
	add(CheckDurability(ctx, lr.Dir, hist))
	return rep
}

// Describe renders the report for a failed run: seed, reproduction command,
// each violation with a minimized trace of the operations involved.
func (rp *Report) Describe(repro string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "chaos run FAILED, seed=%d\n", rp.Seed)
	if repro != "" {
		fmt.Fprintf(&b, "reproduce: %s\n", strings.ReplaceAll(repro, "<seed>", fmt.Sprint(rp.Seed)))
	}
	fmt.Fprintf(&b, "counts: %s\n", rp.CountString())
	shown := 0
	for _, v := range rp.Violations {
		if shown == 5 {
			fmt.Fprintf(&b, "... and %d more violations\n", len(rp.Violations)-shown)
			break
		}
		shown++
		fmt.Fprintf(&b, "\nVIOLATION %s\n", v)
		ops := v.Ops
		if v.Check == "linearizability" {
			ops = Minimize(rp.History, v.Ref, rp.Config.Check)
			fmt.Fprintf(&b, "minimized history of %s (%d of %d ops; invoke..complete are logical ticks):\n", v.Ref, len(ops), len(v.Ops))
		} else {
			fmt.Fprintf(&b, "witness operations:\n")
		}
		b.WriteString(Trace(ops))
		if nem := nemesisAround(rp.History, ops); len(nem) > 0 {
			b.WriteString("nemesis activity during that window:\n")
			b.WriteString(Trace(nem))
		}
	}
	return b.String()
}

func (rp *Report) CountString() string {
	keys := make([]string, 0, len(rp.Counts))
	for k := range rp.Counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, rp.Counts[k]))
	}
	return strings.Join(parts, " ")
}

// nemesisAround returns the (at most 12) nemesis steps overlapping the time window of ops.
func nemesisAround(hist, ops []*Op) []*Op {
	if len(ops) == 0 {
		return nil
	}
	lo, hi := ops[0].Invoke, ops[0].Complete
	for _, o := range ops {
		lo, hi = min(lo, o.Invoke), max(hi, o.Complete)
	}
	var out []*Op
	for _, o := range hist {
		if o.Worker == -1 && o.Kind != KindRead && o.Invoke <= hi && o.Complete >= lo {
			out = append(out, o)
		}
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

// Minimize shrinks a non-linearizable single ref history. It first finds the
// shortest failing prefix (ops still in flight at the cut become unknown
// writes), then drops reads and rejections that are not needed for the
// failure. Acknowledged and unknown pushes are never dropped, so the result
// fails for the same reason as the original rather than because a write was
// removed. It is a reduction aid, not a proof of minimality.
func Minimize(hist []*Op, ref string, o Options) []*Op {
	var ops []*Op
	for _, op := range hist {
		if (op.Kind == KindPush && op.Ref == ref) || (op.Kind == KindRead && op.Result == ResOK) {
			ops = append(ops, op)
		}
	}
	fails := func(ops []*Op) bool {
		budget := 200_000
		if o.MaxStates > 0 && o.MaxStates < budget {
			budget = o.MaxStates
		}
		ok, ex, _ := linearizable(buildLops(ops, ref, o), budget)
		return !ok && !ex
	}
	if !fails(ops) {
		return ops
	}
	// Shortest failing prefix by completion tick.
	ticks := map[int64]bool{}
	for _, op := range ops {
		ticks[op.Complete] = true
	}
	var cuts []int64
	for t := range ticks {
		cuts = append(cuts, t)
	}
	sort.Slice(cuts, func(i, j int) bool { return cuts[i] < cuts[j] })
	prefix := func(cut int64) []*Op {
		var out []*Op
		for _, op := range ops {
			switch {
			case op.Invoke > cut:
			case op.Complete <= cut:
				out = append(out, op)
			case op.Kind == KindPush:
				c := *op
				c.Result = ResError // still in flight at the cut: outcome unknown
				out = append(out, &c)
			}
		}
		return out
	}
	lo, hi := 0, len(cuts)-1
	for lo < hi {
		mid := (lo + hi) / 2
		if fails(prefix(cuts[mid])) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	cur := prefix(cuts[lo])
	// Drop witnesses that are not needed.
	for changed := true; changed; {
		changed = false
		for i := 0; i < len(cur); i++ {
			if cur[i].Kind == KindPush && cur[i].Result != ResRejected {
				continue
			}
			try := append(append([]*Op(nil), cur[:i]...), cur[i+1:]...)
			if fails(try) {
				cur, changed = try, true
				i--
			}
		}
	}
	return cur
}
