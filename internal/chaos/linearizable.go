package chaos

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Violation is one failed check with the operations that witness it.
type Violation struct {
	Check string // "linearizability", "read-your-writes", "monotonic-reads", "durability", "index"
	Ref   string
	Msg   string
	Ops   []*Op
}

func (v Violation) String() string {
	ref := ""
	if v.Ref != "" {
		ref = " [" + v.Ref + "]"
	}
	return fmt.Sprintf("%s%s: %s", v.Check, ref, v.Msg)
}

// Options tunes the checker.
type Options struct {
	// LenientRejects accepts a rejected push even when the register held the
	// push's old value and no other push to that ref overlapped it. By default
	// that is a violation ("spurious rejection").
	LenientRejects bool
	// MaxStates bounds the linearizability search per ref (default 4M).
	MaxStates int
}

// Model of one ref: a compare-and-swap register over object ids.
//
//	push ok       (old,new): linearizes where value == old, sets value = new.
//	                         A retry of an earlier attempt (RetryOf != 0) is also
//	                         accepted where value == new (already applied).
//	push error    (old,new): outcome unknown: optional. If linearized it behaves
//	                         like ok. It never completes (Jepsen "info"), so it
//	                         may take effect at any point after its invoke.
//	push rejected (old,new): linearizes where value != old (or is spurious, see
//	                         Options.LenientRejects), no state change.
//	read          (value):   linearizes where value == the returned value.
//
// The check is the Wing and Gong search with Lowe's memoization of
// (linearized set, state) configurations, run independently per ref (a
// register is a local object, so per-ref linearizability is equivalent to
// linearizability of the whole key space).
type lop struct {
	inv, ret int64
	kind     lkind
	old, new string
	val      string
	retry    bool
	spurious bool
	src      *Op
}

type lkind int

const (
	lWrite lkind = iota
	lMaybe
	lReject
	lRead
)

func buildLops(ops []*Op, ref string, o Options) []lop {
	var pushes []*Op
	for _, op := range ops {
		if op.Kind == KindPush && op.Ref == ref {
			pushes = append(pushes, op)
		}
	}
	var out []lop
	for _, op := range pushes {
		switch op.Result {
		case ResOK:
			out = append(out, lop{inv: op.Invoke, ret: op.Complete, kind: lWrite, old: op.Old, new: op.New, retry: op.RetryOf != 0, src: op})
		case ResError:
			out = append(out, lop{inv: op.Invoke, ret: math.MaxInt64, kind: lMaybe, old: op.Old, new: op.New, src: op})
		case ResRejected:
			sp := o.LenientRejects
			if !sp {
				for _, p := range pushes {
					if p != op && p.Result != ResUnpack && p.Invoke < op.Complete && op.Invoke < p.Complete {
						sp = true
						break
					}
				}
			}
			out = append(out, lop{inv: op.Invoke, ret: op.Complete, kind: lReject, old: op.Old, new: op.New, spurious: sp, src: op})
		}
	}
	for _, op := range ops {
		if op.Kind == KindRead && op.Result == ResOK {
			out = append(out, lop{inv: op.Invoke, ret: op.Complete, kind: lRead, val: op.Refs[ref], src: op})
		}
	}
	// Prune maybe-writes whose value nobody could have observed: linearizing
	// them can never help, so leaving them out is equivalent.
	needed, leaves := map[string]bool{}, map[string]bool{}
	for _, l := range out {
		switch l.kind {
		case lRead:
			needed[l.val] = true
		case lWrite:
			needed[l.old] = true
			needed[l.new] = true
		case lReject:
			// A rejection needs the register to have left its old value, which
			// an unknown write starting from that value can explain.
			if !l.spurious {
				leaves[l.old] = true
			}
		}
	}
	pruned := out[:0]
	for _, l := range out {
		if l.kind == lMaybe && !needed[l.new] && !leaves[l.old] {
			continue
		}
		pruned = append(pruned, l)
	}
	sort.SliceStable(pruned, func(i, j int) bool { return pruned[i].inv < pruned[j].inv })
	return pruned
}

type search struct {
	ops       []lop
	memo      map[string]struct{}
	max, step int
	over      bool
	path      []int
	best      []int
}

func (s *search) key(done []uint64, state string) string {
	var b strings.Builder
	for _, w := range done {
		fmt.Fprintf(&b, "%x,", w)
	}
	b.WriteString(state)
	return b.String()
}

func (s *search) dfs(done []uint64, remaining int, state string) bool {
	if remaining == 0 {
		return true
	}
	if len(s.path) > len(s.best) {
		s.best = append(s.best[:0], s.path...)
	}
	k := s.key(done, state)
	if _, bad := s.memo[k]; bad {
		return false
	}
	s.step++
	if s.step > s.max {
		s.over = true
		return false
	}
	minRet := int64(math.MaxInt64)
	for i, l := range s.ops {
		if done[i/64]&(1<<(i%64)) == 0 && l.kind != lMaybe && l.ret < minRet {
			minRet = l.ret
		}
	}
	for i, l := range s.ops {
		if l.inv >= minRet {
			break // sorted by invoke: nothing later can be minimal either
		}
		if done[i/64]&(1<<(i%64)) != 0 {
			continue
		}
		ns := state
		switch l.kind {
		case lWrite:
			switch {
			case state == l.old:
				ns = l.new
			case l.retry && state == l.new:
			default:
				continue
			}
		case lMaybe:
			if state != l.old {
				continue
			}
			ns = l.new
		case lReject:
			if state == l.old && !l.spurious {
				continue
			}
		case lRead:
			if l.val != state {
				continue
			}
		}
		done[i/64] |= 1 << (i % 64)
		rem := remaining
		if l.kind != lMaybe {
			rem--
		}
		s.path = append(s.path, i)
		if s.dfs(done, rem, ns) {
			return true
		}
		s.path = s.path[:len(s.path)-1]
		done[i/64] &^= 1 << (i % 64)
		if s.over {
			return false
		}
	}
	s.memo[k] = struct{}{}
	return false
}

// linearizable reports whether the single-register history has a valid
// linearization. exhausted is true if the search budget ran out (result unknown).
func linearizable(ops []lop, maxStates int) (ok, exhausted bool, s *search) {
	if maxStates == 0 {
		maxStates = 4_000_000
	}
	s = &search{ops: ops, memo: map[string]struct{}{}, max: maxStates}
	req := 0
	for _, l := range ops {
		if l.kind != lMaybe {
			req++
		}
	}
	ok = s.dfs(make([]uint64, len(ops)/64+1), req, "")
	return ok, s.over, s
}

// CheckLinearizable checks every ref's history. Ops other than pushes and reads are ignored.
func CheckLinearizable(ops []*Op, refs []string, o Options) []Violation {
	var out []Violation
	for _, ref := range refs {
		ls := buildLops(ops, ref, o)
		ok, exhausted, s := linearizable(ls, o.MaxStates)
		if ok {
			continue
		}
		v := Violation{Check: "linearizability", Ref: ref}
		if exhausted {
			v.Msg = fmt.Sprintf("search budget exhausted after %d states (history of %d ops is too concurrent to decide)", s.step, len(ls))
			v.Check = "linearizability-inconclusive"
		} else {
			v.Msg = describeStuck(ls, s)
		}
		v.Ops = opsOf(ls)
		out = append(out, v)
	}
	return out
}

func opsOf(ls []lop) []*Op {
	var out []*Op
	for _, l := range ls {
		out = append(out, l.src)
	}
	return out
}

// describeStuck explains where the deepest partial linearization got stuck.
func describeStuck(ls []lop, s *search) string {
	state := ""
	for _, i := range s.best {
		l := ls[i]
		switch l.kind {
		case lWrite, lMaybe:
			if state == l.old {
				state = l.new
			}
		}
	}
	// Report the earliest-completing required op that was never linearized.
	done := map[int]bool{}
	for _, i := range s.best {
		done[i] = true
	}
	stuck := -1
	for i, l := range ls {
		if done[i] || l.kind == lMaybe {
			continue
		}
		if stuck < 0 || l.ret < ls[stuck].ret {
			stuck = i
		}
	}
	if stuck < 0 {
		return "no valid linearization"
	}
	l := ls[stuck]
	what := ""
	switch l.kind {
	case lWrite:
		what = fmt.Sprintf("acknowledged push #%d expected old=%s", l.src.ID, short(l.old))
	case lRead:
		what = fmt.Sprintf("read #%d returned %s", l.src.ID, short(l.val))
	case lReject:
		what = fmt.Sprintf("push #%d was rejected as stale although old=%s matched (spurious rejection)", l.src.ID, short(l.old))
	}
	return fmt.Sprintf("no valid linearization: the longest consistent order (%d of %d ops) leaves the register at %s, but %s", len(s.best), len(ls), short(state), what)
}
