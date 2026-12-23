package chaos

import (
	"math/rand"
	"strings"
	"testing"
)

// Hand written histories. Ticks are logical; sha values are short names.

const R = "refs/heads/main"

type b struct{ ops []*Op }

func (h *b) push(id int, inv, ret int64, old, new string, res Result) *b {
	h.ops = append(h.ops, &Op{ID: id, Kind: KindPush, Node: "n1", Ref: R, Old: old, New: new, Invoke: inv, Complete: ret, Result: res})
	return h
}

func (h *b) retry(id, of int, inv, ret int64, old, new string, res Result) *b {
	h.push(id, inv, ret, old, new, res)
	h.ops[len(h.ops)-1].RetryOf = of
	return h
}

func (h *b) read(id int, inv, ret int64, val string) *b {
	h.ops = append(h.ops, &Op{ID: id, Kind: KindRead, Node: "n2", Invoke: inv, Complete: ret, Result: ResOK, Refs: map[string]string{R: val}})
	return h
}

func lin(h *b, o Options) []Violation { return CheckLinearizable(h.ops, []string{R}, o) }

func TestLinearizableAcceptsValidHistories(t *testing.T) {
	cases := map[string]*b{
		"sequential chain": (&b{}).push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "A", "B", ResOK).read(3, 5, 6, "B"),
		"concurrent writers, one wins": (&b{}).
			push(1, 1, 10, "", "A", ResOK).push(2, 2, 9, "", "B", ResRejected).read(3, 11, 12, "A"),
		"concurrent read may see old or new": (&b{}).
			push(1, 1, 10, "", "A", ResOK).read(2, 2, 3, "").read(3, 4, 5, "A").read(4, 6, 7, "A"),
		"unknown write that took effect": (&b{}).
			push(1, 1, 2, "", "A", ResError).push(2, 5, 6, "A", "B", ResOK).read(3, 7, 8, "B"),
		"unknown write that did not take effect": (&b{}).
			push(1, 1, 2, "", "A", ResError).push(2, 5, 6, "", "B", ResOK).read(3, 7, 8, "B"),
		"unknown write observed late (outcome may land after it returned)": (&b{}).
			push(1, 1, 2, "", "A", ResError).read(2, 5, 6, "").read(3, 7, 8, "A"),
		"retry acknowledged after the first attempt took effect": (&b{}).
			push(1, 1, 2, "", "A", ResError).retry(2, 1, 5, 6, "", "A", ResOK).read(3, 7, 8, "A"),
		"stale push rejected": (&b{}).
			push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "", "B", ResRejected).read(3, 5, 6, "A"),
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			if v := lin(h, Options{}); len(v) != 0 {
				t.Fatalf("valid history rejected: %v\n%s", v, Trace(h.ops))
			}
			if v := CheckReads(h.ops, []string{R}); len(v) != 0 {
				t.Fatalf("valid history rejected by read checks: %v", v)
			}
		})
	}
}

func TestLinearizableRejectsInvalidHistories(t *testing.T) {
	cases := map[string]struct {
		h    *b
		want string
	}{
		"lost update: two acked pushes from the same old": {(&b{}).
			push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "", "B", ResOK), "linearizability"},
		"acked push with an old value nobody wrote": {(&b{}).
			push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "Z", "B", ResOK), "linearizability"},
		"stale read after acknowledgement": {(&b{}).
			push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "A", "B", ResOK).read(3, 5, 6, "A"), "linearizability"},
		"read of absent after acknowledgement": {(&b{}).
			push(1, 1, 2, "", "A", ResOK).read(2, 3, 4, ""), "linearizability"},
		"reads go backwards": {(&b{}).
			push(1, 1, 20, "", "A", ResOK).push(2, 2, 21, "A", "B", ResOK).read(3, 5, 6, "B").read(4, 7, 8, "A"), "linearizability"},
		"read of a value nobody wrote": {(&b{}).
			push(1, 1, 2, "", "A", ResOK).read(2, 3, 4, "Q"), "linearizability"},
		"spurious rejection with no competing push": {(&b{}).
			push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "A", "B", ResRejected).read(3, 5, 6, "A"), "linearizability"},
		"acked retry of a push that never happened": {(&b{}).
			push(1, 1, 2, "", "A", ResError).retry(2, 1, 5, 6, "", "A", ResOK).read(3, 7, 8, "B"), "linearizability"},
		"acknowledged write vanishes from the final state": {(&b{}).
			push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "A", "B", ResOK).read(3, 10, 11, "A"), "linearizability"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v := lin(c.h, Options{})
			if len(v) == 0 {
				t.Fatalf("invalid history accepted:\n%s", Trace(c.h.ops))
			}
			if !strings.HasPrefix(v[0].Check, c.want) {
				t.Fatalf("got %v", v)
			}
			if got := Minimize(c.h.ops, R, Options{}); len(got) == 0 || len(got) > len(c.h.ops) {
				t.Fatalf("minimize returned %d ops of %d", len(got), len(c.h.ops))
			}
		})
	}
}

func TestLenientRejectsAllowsSpuriousRejection(t *testing.T) {
	h := (&b{}).push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "A", "B", ResRejected).read(3, 5, 6, "A")
	if v := lin(h, Options{LenientRejects: true}); len(v) != 0 {
		t.Fatalf("lenient mode must accept: %v", v)
	}
}

func TestReadChecksNameTheViolation(t *testing.T) {
	ryw := (&b{}).push(1, 1, 2, "", "A", ResOK).push(2, 3, 4, "A", "B", ResOK).read(3, 5, 6, "A")
	if v := CheckReads(ryw.ops, []string{R}); len(v) != 1 || v[0].Check != "read-your-writes" {
		t.Fatalf("want one read-your-writes violation, got %v", v)
	}
	mono := (&b{}).push(1, 1, 20, "", "A", ResOK).push(2, 2, 21, "A", "B", ResOK).read(3, 5, 6, "B").read(4, 7, 8, "A")
	got := CheckReads(mono.ops, []string{R})
	if len(got) == 0 || got[0].Check != "monotonic-reads" {
		t.Fatalf("want monotonic-reads, got %v", got)
	}
	// An absent value after an acknowledged first push is stale too.
	absent := (&b{}).push(1, 1, 2, "", "A", ResOK).read(2, 3, 4, "")
	if v := CheckReads(absent.ops, []string{R}); len(v) != 1 {
		t.Fatalf("want one violation, got %v", v)
	}
}

func TestMinimizeKeepsTheCulprit(t *testing.T) {
	h := &b{}
	prev := ""
	id := 1
	for i := 0; i < 20; i++ { // a long valid prefix
		nv := string(rune('A' + i))
		h.push(id, int64(10*i+1), int64(10*i+2), prev, nv, ResOK)
		h.read(id+1, int64(10*i+3), int64(10*i+4), nv)
		id += 2
		prev = nv
	}
	h.read(id, 500, 501, "C") // stale read at the very end
	min := Minimize(h.ops, R, Options{})
	// Writes are never dropped (that would change the failure), so the 20
	// acknowledged pushes stay, but the 20 valid reads must go.
	reads := 0
	for _, o := range min {
		if o.Kind == KindRead {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("expected only the culprit read to remain, got %d reads:\n%s", reads, Trace(min))
	}
	found := false
	for _, o := range min {
		if o.ID == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("the stale read is missing from the minimized trace:\n%s", Trace(min))
	}
}

func TestPackIsValidGit(t *testing.T) {
	// Covered end to end by every chaos run (the node runs git index-pack and
	// fsck on these packs); here only check determinism of the object ids.
	a := MakeCommit(newRand(5), "", "m")
	b2 := MakeCommit(newRand(5), "", "m")
	if a.SHA != b2.SHA || len(a.SHA) != 40 {
		t.Fatalf("commit ids are not deterministic: %s %s", a.SHA, b2.SHA)
	}
	c := MakeCommit(newRand(5), a.SHA, "m")
	if c.SHA == a.SHA {
		t.Fatal("parent must change the commit id")
	}
}

func newRand(seed int64) *rand.Rand { return rand.New(rand.NewSource(seed)) }
