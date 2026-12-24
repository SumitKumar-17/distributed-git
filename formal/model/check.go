package model

import (
	"fmt"
	"strings"
	"time"
)

// Result summarises one exhaustive search.
type Result struct {
	Config    Config
	States    int // distinct states reached
	Edges     int // transitions explored
	Depth     int // BFS depth of the deepest state
	Complete  bool
	Violation string // name of the violated invariant, empty if none
	Trace     []Step // counterexample, shortest by BFS
	Elapsed   time.Duration
}

// Step is one transition of a trace and the state it leads to.
type Step struct {
	Act   Act
	State State
}

type node struct {
	parent int32
	ord    int32 // ordinal of this state among the parent's successors
}

// Run explores the whole state space of cfg breadth first and stops at the
// first violation, returning a shortest counterexample.
func Run(cfg Config) *Result {
	start := time.Now()
	cfg.validate()
	res := &Result{Config: cfg, Complete: true}
	invs := cfg.invs()
	seen := map[[2]uint64]int32{}
	nodes := []node{{-1, 0}}
	st0 := initial(&cfg)
	seen[st0.hash()] = 0
	level := []State{st0}
	ids := []int32{0}
	violation := func(parent int32, ord int32, name string) {
		res.Violation = name
		res.Trace = rebuild(&cfg, nodes, parent, ord)
	}
	for depth := 0; len(level) > 0 && res.Violation == ""; depth++ {
		res.Depth = depth
		var next []State
		var nextIDs []int32
	outer:
		for li := range level {
			s := &level[li]
			pid := ids[li]
			ord := int32(-1)
			stop := false
			cfg.Succ(s, func(a Act, ns State, bad string) {
				if stop {
					return
				}
				ord++
				res.Edges++
				if bad != "" && contains(invs, bad) {
					violation(pid, ord, bad)
					stop = true
					return
				}
				h := ns.hash()
				if _, ok := seen[h]; ok {
					return
				}
				id := int32(len(nodes))
				seen[h] = id
				nodes = append(nodes, node{pid, ord})
				for _, name := range invs {
					if !cfg.holds(name, &ns) {
						violation(pid, ord, name)
						stop = true
						return
					}
				}
				next = append(next, ns)
				nextIDs = append(nextIDs, id)
			})
			if stop {
				break outer
			}
			if cfg.MaxStates > 0 && len(nodes) > cfg.MaxStates {
				res.Complete = false
				break outer
			}
		}
		level, ids = next, nextIDs
		if !res.Complete {
			break
		}
	}
	res.States = len(nodes)
	res.Elapsed = time.Since(start)
	return res
}

func contains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

// rebuild reconstructs the path to (parent, ord) by deterministic replay.
func rebuild(cfg *Config, nodes []node, parent, ord int32) []Step {
	var path []int32 // ordinals from the root
	var ids []int32
	for id := parent; id > 0; id = nodes[id].parent {
		path = append([]int32{nodes[id].ord}, path...)
		ids = append(ids, id)
	}
	path = append(path, ord)
	s := initial(cfg)
	var steps []Step
	for _, o := range path {
		var chosen *Step
		i := int32(-1)
		cfg.Succ(&s, func(a Act, ns State, bad string) {
			i++
			if i == o {
				chosen = &Step{Act: a, State: ns}
			}
		})
		steps = append(steps, *chosen)
		s = chosen.State
	}
	return steps
}

// FormatTrace renders a counterexample in readable form.
func FormatTrace(cfg *Config, steps []Step) string {
	var b strings.Builder
	prev := initial(cfg)
	fmt.Fprintf(&b, "  0. init\n")
	for i, st := range steps {
		fmt.Fprintf(&b, "  %d. %s\n", i+1, cfg.describeAct(&prev, st.Act))
		prev = st.State
	}
	fmt.Fprintf(&b, "  final state:\n%s", describeState(cfg, &prev))
	return b.String()
}

func (r *Result) String() string {
	var b strings.Builder
	st := "complete"
	if !r.Complete {
		st = "INCOMPLETE (state limit)"
	}
	fmt.Fprintf(&b, "%-34s states=%-9d edges=%-10d depth=%-3d %s %.1fs", r.Config.Name, r.States, r.Edges, r.Depth, st, r.Elapsed.Seconds())
	if r.Violation != "" {
		fmt.Fprintf(&b, "  VIOLATION %s in %d steps", r.Violation, len(r.Trace))
	} else if r.Complete {
		b.WriteString("  all invariants hold")
	}
	return b.String()
}
