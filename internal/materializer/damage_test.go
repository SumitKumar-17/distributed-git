package materializer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// A 304 must not hide a repository that lost its refs (HEAD and objects
// survive, so git still recognises it as a repository).
func TestFastPathNoticesVanishedRefs(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	rep := New(st, t.TempDir(), quiet)
	e.push("a")
	defer lock(rep, "o/r")()
	rep.Sync(ctx, "o/r")
	if _, res, _ := rep.Sync(ctx, "o/r"); !res.Fresh {
		t.Fatalf("want the 304 fast path: %+v", res)
	}
	os.RemoveAll(filepath.Join(rep.Dir("o/r"), "refs", "heads"))
	os.MkdirAll(filepath.Join(rep.Dir("o/r"), "refs", "heads"), 0o755)
	lr, res, err := rep.Sync(ctx, "o/r")
	if err != nil || !res.Rebuilt {
		t.Fatalf("want a rebuild: %+v %v", res, err)
	}
	if got, _ := lr.Refs(ctx); got["refs/heads/main"] != e.head {
		t.Fatal("refs not restored")
	}
}

func TestEvictIsRefusedWhileLeased(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	rep := New(st, t.TempDir(), quiet)
	e.push("a")
	unlock := rep.Lock("o/r")
	rep.Sync(ctx, "o/r")
	rel := rep.RLock("o/r")
	if err := rep.Evict("o/r"); err != ErrBusy {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	rel()
	if err := rep.Evict("o/r"); err != nil {
		t.Fatal(err)
	}
	unlock()
}

// Reports what the added 304 fast path check costs (see docs/chaos-testing.md).
func TestFastPathCheckCost(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	rep := New(st, t.TempDir(), quiet)
	for _, m := range []string{"a", "b", "c", "d", "e"} {
		e.push(m)
	}
	defer lock(rep, "o/r")()
	lr, _, _ := rep.Sync(ctx, "o/r")
	const n = 2000
	t0 := time.Now()
	for i := 0; i < n; i++ {
		_ = lr.HasAnyRef() && lr.HasAnyObjects() && lr.Intact()
	}
	check := time.Since(t0) / n
	t0 = time.Now()
	for i := 0; i < n; i++ {
		if _, res, _ := rep.Sync(ctx, "o/r"); !res.Fresh {
			t.Fatal("not fresh")
		}
	}
	total := time.Since(t0) / n
	t0 = time.Now()
	for i := 0; i < 200; i++ {
		lr.Refs(ctx)
	}
	forEachRef := time.Since(t0) / 200
	t.Logf("added check %v per 304 read; whole 304 Sync (memory store, includes the check) %v; for reference one git for-each-ref %v", check, total, forEachRef)
	if check > time.Millisecond {
		t.Errorf("fast path check too slow: %v", check)
	}
}
