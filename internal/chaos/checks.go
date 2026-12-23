package chaos

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

// order answers "was value a replaced by value b" from acknowledged pushes
// only. Every ref value in a run is a unique commit id and refs are never
// deleted, so a CAS chain old -> new is a strict version order, and the
// initial absent value ("") precedes every other value.
type order struct {
	parents map[string][]string // value -> values it directly replaced
	cache   map[string]map[string]bool
}

func newOrder(ops []*Op, ref string) *order {
	o := &order{parents: map[string][]string{}, cache: map[string]map[string]bool{}}
	for _, op := range ops {
		if op.Kind == KindPush && op.Ref == ref && op.Result == ResOK && op.Old != op.New {
			o.parents[op.New] = append(o.parents[op.New], op.Old)
		}
	}
	return o
}

func (o *order) ancestors(v string) map[string]bool {
	if a, ok := o.cache[v]; ok {
		return a
	}
	a := map[string]bool{}
	stack := append([]string(nil), o.parents[v]...)
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if a[x] {
			continue
		}
		a[x] = true
		stack = append(stack, o.parents[x]...)
	}
	o.cache[v] = a
	return a
}

// older reports whether a is known to have been superseded on the way to b.
func (o *order) older(a, b string) bool {
	if a == b {
		return false
	}
	if a == "" {
		return true
	}
	return o.ancestors(b)[a]
}

// CheckReads verifies (b): a read that starts after a push was acknowledged
// never returns a value older than that push's (read-your-writes across all
// nodes), and a read that starts after another read finished never returns an
// older value than it (monotonic reads). These are implied by linearizability
// but are checked separately because they give a sharper diagnosis.
func CheckReads(ops []*Op, refs []string) []Violation {
	var out []Violation
	var reads []*Op
	for _, op := range ops {
		if op.Kind == KindRead && op.Result == ResOK {
			reads = append(reads, op)
		}
	}
	for _, ref := range refs {
		ord := newOrder(ops, ref)
		var acked []*Op
		for _, op := range ops {
			if op.Kind == KindPush && op.Ref == ref && op.Result == ResOK {
				acked = append(acked, op)
			}
		}
		for _, r := range reads {
			v := r.Refs[ref]
			for _, w := range acked {
				if w.Complete < r.Invoke && ord.older(v, w.New) {
					out = append(out, Violation{Check: "read-your-writes", Ref: ref, Ops: []*Op{w, r},
						Msg: fmt.Sprintf("read #%d on %s started after push #%d was acknowledged (%s) but returned the older value %s", r.ID, r.Node, w.ID, short(w.New), short(v))})
					break
				}
			}
			for _, r1 := range reads {
				if r1.Complete < r.Invoke && ord.older(v, r1.Refs[ref]) {
					out = append(out, Violation{Check: "monotonic-reads", Ref: ref, Ops: []*Op{r1, r},
						Msg: fmt.Sprintf("read #%d on %s returned %s after read #%d on %s had already returned the newer %s", r.ID, r.Node, short(v), r1.ID, r1.Node, short(r1.Refs[ref]))})
					break
				}
			}
		}
	}
	return out
}

// CheckIndex verifies (d) on the durable index: pointers tile [1,last_seq]
// with no gaps or overlaps, no duplicate entry ids, every pointed-to WAL entry
// exists and is intact, the log is itself a valid CAS chain, and the refs map
// equals the replay of the log (push entries applied in order, compaction
// entries resetting to their absolute ref state).
func CheckIndex(ctx context.Context, st storage.Store, repo string) []Violation {
	var out []Violation
	bad := func(format string, a ...any) {
		out = append(out, Violation{Check: "index", Msg: fmt.Sprintf(format, a...)})
	}
	idx, _, err := index.Load(ctx, st, repo)
	if err != nil {
		bad("cannot load index: %v", err)
		return out
	}
	next := uint64(1)
	ids := map[string]bool{}
	var frontier uint64
	state := map[string]string{}
	for _, p := range idx.Entries {
		if p.Start() != next {
			bad("pointers do not tile the sequence: pointer seq=%d starts at %d, expected %d", p.Seq, p.Start(), next)
		}
		if p.Seq < p.Start() {
			bad("pointer %s has seq %d below its start %d", p.ID, p.Seq, p.Start())
		}
		next = p.Seq + 1
		if ids[p.ID] {
			bad("duplicate entry id %s in index", p.ID)
		}
		ids[p.ID] = true
		if p.Kind == string(wal.KindCompaction) && p.Seq > frontier {
			frontier = p.Seq
		}
		e, err := wal.Load(ctx, st, p.Key)
		if err != nil {
			bad("seq %d: entry %s unreadable: %v", p.Seq, p.Key, err)
			continue
		}
		if e.ID != p.ID {
			bad("seq %d: pointer id %s but entry id %s", p.Seq, p.ID, e.ID)
		}
		if e.Pack != nil {
			if _, _, err := st.Get(ctx, e.Pack.Key); err != nil {
				bad("seq %d: pack %s missing: %v", p.Seq, e.Pack.Key, err)
			}
		}
		if e.Kind == wal.KindCompaction {
			if e.Range == nil || e.Range.From != p.Start() || e.Range.To != p.Seq {
				bad("seq %d: compaction range %+v does not match pointer [%d,%d]", p.Seq, e.Range, p.Start(), p.Seq)
			}
			state = map[string]string{}
			for k, v := range e.RefsAfter {
				state[k] = v
			}
			continue
		}
		for _, u := range e.RefUpdates {
			if cur := state[u.Ref]; cur != u.Old && !(wal.IsZero(cur) && wal.IsZero(u.Old)) {
				bad("seq %d: log is not a CAS chain: %s was %s but entry expected old=%s", p.Seq, u.Ref, short(cur), short(u.Old))
			}
			if wal.IsZero(u.New) {
				delete(state, u.Ref)
			} else {
				state[u.Ref] = u.New
			}
		}
	}
	if len(idx.Entries) > 0 && next-1 != idx.LastSeq {
		bad("pointers cover [1,%d] but last_seq is %d", next-1, idx.LastSeq)
	}
	if len(idx.Entries) == 0 && idx.LastSeq != 0 {
		bad("no pointers but last_seq is %d", idx.LastSeq)
	}
	if idx.Frontier != frontier {
		bad("frontier is %d but the highest compaction pointer ends at %d", idx.Frontier, frontier)
	}
	if !sameRefs(state, idx.Refs) {
		bad("refs map %v differs from the replay of the log %v", fmtRefs(idx.Refs), fmtRefs(state))
	}
	return out
}

func sameRefs(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func fmtRefs(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, strings.TrimPrefix(k, "refs/heads/")+"="+short(m[k]))
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// CheckDurability verifies (c): every acknowledged commit is reachable from
// some ref of a repository materialized from object storage alone. dir is the
// bare repository of a fresh node; ops is the history.
func CheckDurability(ctx context.Context, dir string, ops []*Op) []Violation {
	acked := map[string]*Op{}
	for _, op := range ops {
		if op.Kind == KindPush && op.Result == ResOK && op.New != "" {
			acked[op.New] = op
		}
	}
	reach, err := reachable(ctx, dir)
	if err != nil {
		return []Violation{{Check: "durability", Msg: "cannot list commits of the verifier repository: " + err.Error()}}
	}
	var out []Violation
	for sha, op := range acked {
		if !reach[sha] {
			out = append(out, Violation{Check: "durability", Ref: op.Ref, Ops: []*Op{op},
				Msg: fmt.Sprintf("acknowledged commit %s (push #%d) is missing from a repository rebuilt from object storage", short(sha), op.ID)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ops[0].ID < out[j].Ops[0].ID })
	return out
}

func reachable(ctx context.Context, dir string) (map[string]bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-list", "--all")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	sc := bufio.NewScanner(pipe)
	for sc.Scan() {
		set[strings.TrimSpace(sc.Text())] = true
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return set, nil
}
