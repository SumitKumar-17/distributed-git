package index

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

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

func staged(t *testing.T, st storage.Store, id string, age time.Duration) *wal.Entry {
	t.Helper()
	e, err := wal.Stage(context.Background(), st, "o/r", id, "n", []byte("pack-"+id), []wal.RefUpdate{up("refs/heads/"+id, wal.ZeroSHA, "A")})
	if err != nil {
		t.Fatal(err)
	}
	e.CreatedAt = e.CreatedAt.Add(-age) // pretend the entry waited this long
	return e
}

func TestPublishRejectsEntryPastDeadline(t *testing.T) {
	st, ctx := storage.NewMemory(), context.Background()
	old := staged(t, st, "old", time.Minute)
	if _, err := Publish(ctx, st, old, Options{MaxStageAge: 30 * time.Second}); !errors.Is(err, ErrStageExpired) {
		t.Fatalf("want ErrStageExpired, got %v", err)
	}
	if idx, _, _ := Load(ctx, st, "o/r"); idx.LastSeq != 0 {
		t.Fatal("expired entry was published")
	}
	// Within the deadline, and with the check disabled, it publishes.
	if _, err := Publish(ctx, st, staged(t, st, "fresh", time.Second), Options{MaxStageAge: 30 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(ctx, st, old, Options{MaxStageAge: -1}); err != nil {
		t.Fatal(err)
	}
	// A batch rejects only the stale entry.
	rs, err := PublishBatch(ctx, st, []*wal.Entry{staged(t, st, "b1", time.Hour), staged(t, st, "b2", 0)}, Options{})
	if err != nil || !errors.Is(rs[0].Err, ErrStageExpired) || rs[1].Err != nil {
		t.Fatalf("%v %+v", err, rs)
	}
	// A retry of an already published id is a duplicate, not an expiry error.
	if r, err := Publish(ctx, st, old, Options{MaxStageAge: time.Second}); err != nil || !r.Duplicate {
		t.Fatalf("%v %+v", r, err)
	}
}

func TestVerifyStagedRefusesMissingObjects(t *testing.T) {
	st, ctx := storage.NewMemory(), context.Background()
	opt := Options{VerifyStaged: true}

	e := staged(t, st, "x", 0)
	if err := st.Delete(ctx, e.StoredKey()); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(ctx, st, e, opt); !errors.Is(err, ErrStagedMissing) {
		t.Fatalf("missing entry: %v", err)
	}
	e = staged(t, st, "y", 0)
	if err := st.Delete(ctx, e.Pack.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(ctx, st, e, opt); !errors.Is(err, ErrStagedMissing) {
		t.Fatalf("missing pack: %v", err)
	}
	if idx, _, _ := Load(ctx, st, "o/r"); idx.LastSeq != 0 || len(idx.Entries) != 0 {
		t.Fatal("pointer to a missing object was published")
	}
	if _, err := Publish(ctx, st, staged(t, st, "z", 0), opt); err != nil {
		t.Fatal(err)
	}
}

// The verification costs two LIST calls per entry (entry and pack), cached
// across CAS retries of one call, and nothing when it is off.
func TestVerifyStagedCost(t *testing.T) {
	ctx := context.Background()
	mem := storage.NewMemory()
	f := storage.NewFaulty(mem)
	entries := func(prefix string) []*wal.Entry {
		var es []*wal.Entry
		for i := 0; i < 8; i++ {
			es = append(es, staged(t, f, fmt.Sprint(prefix, i), 0))
		}
		return es
	}
	before := f.Calls("list")
	if _, err := PublishBatch(ctx, f, entries("off"), Options{}); err != nil {
		t.Fatal(err)
	}
	if n := f.Calls("list") - before; n != 0 {
		t.Fatalf("verification off made %d LIST calls", n)
	}
	before = f.Calls("list")
	if _, err := PublishBatch(ctx, f, entries("on"), Options{VerifyStaged: true}); err != nil {
		t.Fatal(err)
	}
	if n := f.Calls("list") - before; n != 16 {
		t.Fatalf("verification made %d LIST calls for a batch of 8 entries, want 16", n)
	}
}
