package index

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

func entry(id string, ups ...wal.RefUpdate) *wal.Entry {
	return &wal.Entry{Repo: "o/r", ID: id, Kind: wal.KindPush, RefUpdates: ups}
}

func up(ref, old, new string) wal.RefUpdate { return wal.RefUpdate{Ref: ref, Old: old, New: new} }

func TestPublishSequenceAndRefs(t *testing.T) {
	st, ctx := storage.NewMemory(), context.Background()
	r, err := Publish(ctx, st, entry("a", up("refs/heads/main", wal.ZeroSHA, "A")), Options{})
	if err != nil || r.Seq != 1 {
		t.Fatal(r, err)
	}
	r, err = Publish(ctx, st, entry("b", up("refs/heads/main", "A", "B")), Options{})
	if err != nil || r.Seq != 2 || r.Index.Refs["refs/heads/main"] != "B" {
		t.Fatal(r, err)
	}
}

func TestSameBranchRaceExactlyOneWins(t *testing.T) {
	for round := 0; round < 50; round++ {
		st, ctx := storage.NewMemory(), context.Background()
		if _, err := Publish(ctx, st, entry("seed", up("refs/heads/main", wal.ZeroSHA, "A")), Options{}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, errs[i] = Publish(ctx, st, entry(fmt.Sprint("c", i), up("refs/heads/main", "A", fmt.Sprint("N", i))), Options{})
			}(i)
		}
		wg.Wait()
		wins := 0
		for _, e := range errs {
			var rc *RefConflict
			switch {
			case e == nil:
				wins++
			case !errors.As(e, &rc):
				t.Fatalf("unexpected error %v", e)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: want exactly 1 winner, got %d", round, wins)
		}
	}
}

func TestDisjointRefsAllSucceedWithDenseSeq(t *testing.T) {
	st, ctx := storage.NewMemory(), context.Background()
	const n = 24
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ref := fmt.Sprint("refs/heads/b", i)
			if _, err := Publish(ctx, st, entry(fmt.Sprint("e", i), up(ref, wal.ZeroSHA, "X")), Options{}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	idx, _, _ := Load(ctx, st, "o/r")
	if idx.LastSeq != n || len(idx.Entries) != n || len(idx.Refs) != n {
		t.Fatalf("seq=%d entries=%d refs=%d", idx.LastSeq, len(idx.Entries), len(idx.Refs))
	}
	for i, p := range idx.Entries {
		if p.Seq != uint64(i+1) {
			t.Fatalf("gap at %d: %d", i, p.Seq)
		}
	}
}

func TestDuplicateAfterLostAck(t *testing.T) {
	mem := storage.NewMemory()
	f := storage.NewFaulty(mem)
	ctx := context.Background()
	// The CAS lands but the caller sees an error: the classic lost ack.
	f.AddRule(storage.Rule{Op: "putif", After: true, Times: 1})
	e := entry("p1", up("refs/heads/main", wal.ZeroSHA, "A"))
	r, err := Publish(ctx, f, e, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Duplicate {
		t.Fatal("retry should detect that the entry was already published")
	}
	idx, _, _ := Load(ctx, mem, "o/r")
	if idx.LastSeq != 1 {
		t.Fatalf("entry applied twice: last_seq=%d", idx.LastSeq)
	}
}

func TestLoadIfChanged(t *testing.T) {
	st, ctx := storage.NewMemory(), context.Background()
	r, _ := Publish(ctx, st, entry("a", up("refs/heads/m", wal.ZeroSHA, "A")), Options{})
	_, _, nm, err := LoadIfChanged(ctx, st, "o/r", r.Version)
	if err != nil || !nm {
		t.Fatalf("want not modified: %v %v", nm, err)
	}
	Publish(ctx, st, entry("b", up("refs/heads/m", "A", "B")), Options{})
	idx, _, nm, _ := LoadIfChanged(ctx, st, "o/r", r.Version)
	if nm || idx.LastSeq != 2 {
		t.Fatal("expected fresh index")
	}
}

func TestOutageIsRetriedThenSurfaced(t *testing.T) {
	f := storage.NewFaulty(storage.NewMemory())
	f.SetDown(true)
	_, err := Publish(context.Background(), f, entry("a"), Options{MaxAttempts: 3})
	if !errors.Is(err, ErrTooManyRetries) {
		t.Fatalf("got %v", err)
	}
}

func TestPublishBatchSemantics(t *testing.T) {
	st, ctx := storage.NewMemory(), context.Background()
	Publish(ctx, st, entry("seed", up("refs/heads/main", wal.ZeroSHA, "A")), Options{})
	es := []*wal.Entry{
		entry("b1", up("refs/heads/main", "A", "B")),           // wins
		entry("b2", up("refs/heads/main", "A", "C")),           // same old value: conflicts with b1 in the same batch
		entry("b3", up("refs/heads/dev", wal.ZeroSHA, "D")),    // independent
		entry("seed", up("refs/heads/main", wal.ZeroSHA, "A")), // duplicate id
	}
	rs, err := PublishBatch(ctx, st, es, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var rc *RefConflict
	switch {
	case rs[0].Err != nil || rs[0].Seq != 2:
		t.Fatalf("b1: %+v", rs[0])
	case !errors.As(rs[1].Err, &rc):
		t.Fatalf("b2 should conflict, got %+v", rs[1])
	case rs[2].Err != nil || rs[2].Seq != 3:
		t.Fatalf("b3: %+v", rs[2])
	case rs[3].Err != nil || !rs[3].Duplicate:
		t.Fatalf("dup: %+v", rs[3])
	}
	idx, _, _ := Load(ctx, st, "o/r")
	if idx.LastSeq != 3 || idx.Refs["refs/heads/main"] != "B" || idx.Refs["refs/heads/dev"] != "D" {
		t.Fatalf("%+v", idx)
	}
	// All rejected: no write happens.
	f := storage.NewFaulty(st)
	rs, err = PublishBatch(ctx, f, []*wal.Entry{entry("x", up("refs/heads/main", "A", "Z"))}, Options{})
	if err != nil || rs[0].Err == nil || f.Calls("putif") != 0 {
		t.Fatalf("rejected batch must not write: %v %v calls=%d", rs[0].Err, err, f.Calls("putif"))
	}
}
