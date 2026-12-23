package materializer

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/git/gittest"
	"github.com/SumitKumar-17/distributed-git/internal/refs"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type env struct {
	t      *testing.T
	store  storage.Store
	mgr    *refs.Manager
	client *gittest.Client
	head   string
	n      int
}

func newEnv(t *testing.T, st storage.Store) *env {
	return &env{t: t, store: st, mgr: &refs.Manager{Store: st, Node: "writer"}, client: gittest.NewClient(t), head: wal.ZeroSHA}
}

func (e *env) push(msg string) string {
	e.t.Helper()
	sha := e.client.Commit(msg)
	var pack []byte
	if wal.IsZero(e.head) {
		pack = e.client.Pack(sha)
	} else {
		pack = e.client.Pack(sha, e.head)
	}
	e.n++
	_, err := e.mgr.Commit(context.Background(), refs.Request{Repo: "o/r", ID: "push-" + msg, Pack: pack,
		Updates: []wal.RefUpdate{{Ref: "refs/heads/main", Old: e.head, New: sha}}})
	if err != nil {
		e.t.Fatal(err)
	}
	e.head = sha
	return sha
}

func lock(r *Replica, repo string) func() { return r.Lock(repo) }

func TestReplicaCatchesUpAndIsFresh(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	rep := New(st, t.TempDir(), quiet)

	e.push("one")
	defer lock(rep, "o/r")()
	lr, res, err := rep.Sync(ctx, "o/r")
	if err != nil || !res.Rebuilt || res.Seq != 1 {
		t.Fatalf("first sync: %+v %v", res, err)
	}
	if _, res, _ = rep.Sync(ctx, "o/r"); !res.Fresh {
		t.Fatalf("second sync should be a 304: %+v", res)
	}
	// Replica "offline" through several pushes, then catches up incrementally.
	e.push("two")
	e.push("three")
	e.push("four")
	lr, res, err = rep.Sync(ctx, "o/r")
	if err != nil || res.Rebuilt || res.Applied != 3 || res.Seq != 4 {
		t.Fatalf("catch up: %+v %v", res, err)
	}
	refs, _ := lr.Refs(ctx)
	if refs["refs/heads/main"] != e.head {
		t.Fatalf("head %s != %s", refs["refs/heads/main"], e.head)
	}
	if err := lr.Fsck(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRebuildFromScratchAfterDeletingLocalRepo(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	rep := New(st, t.TempDir(), quiet)
	for _, m := range []string{"a", "b", "c"} {
		e.push(m)
	}
	defer lock(rep, "o/r")()
	rep.Sync(ctx, "o/r")
	if err := rep.Evict("o/r"); err != nil {
		t.Fatal(err)
	}
	lr, res, err := rep.Sync(ctx, "o/r")
	if err != nil || !res.Rebuilt || res.Applied != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := lr.Refs(ctx); got["refs/heads/main"] != e.head {
		t.Fatal("wrong head after rebuild")
	}
}

func TestCorruptedLocalRepoIsDetectedAndRebuilt(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	rep := New(st, t.TempDir(), quiet)
	e.push("a")
	defer lock(rep, "o/r")()
	rep.Sync(ctx, "o/r")

	// Corrupt: delete every pack file, then publish another push so Sync must verify.
	packs, _ := filepath.Glob(filepath.Join(rep.Dir("o/r"), "objects", "pack", "*"))
	for _, p := range packs {
		os.Remove(p)
	}
	e.push("b")
	lr, res, err := rep.Sync(ctx, "o/r")
	if err != nil || !res.Rebuilt {
		t.Fatalf("expected rebuild after corruption: %+v %v", res, err)
	}
	if err := lr.Fsck(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestStaleReplicaStateAheadOfIndexRebuilds(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	rep := New(st, t.TempDir(), quiet)
	e.push("a")
	defer lock(rep, "o/r")()
	rep.Sync(ctx, "o/r")
	// Simulate local state claiming a sequence the store never had.
	rep.saveState("o/r", State{AppliedSeq: 99, ETag: "bogus"})
	_, res, err := rep.Sync(ctx, "o/r")
	if err != nil || !res.Rebuilt || res.Seq != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTamperedPackInStoreIsRejected(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	e.push("a")
	keys, _ := st.List(ctx, "repos/o/r/packs/")
	st.Put(ctx, keys[0], []byte("garbage"))
	rep := New(st, t.TempDir(), quiet)
	defer lock(rep, "o/r")()
	if _, _, err := rep.Sync(ctx, "o/r"); err == nil {
		t.Fatal("tampered pack must not materialize")
	}
}
