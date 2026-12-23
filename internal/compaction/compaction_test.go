package compaction

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/git/gittest"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/materializer"
	"github.com/SumitKumar-17/distributed-git/internal/refs"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type env struct {
	t    *testing.T
	st   storage.Store
	mgr  *refs.Manager
	cl   *gittest.Client
	head string
	mu   sync.Mutex
}

func newEnv(t *testing.T, st storage.Store) *env {
	return &env{t: t, st: st, mgr: &refs.Manager{Store: st, Node: "w"}, cl: gittest.NewClient(t), head: wal.ZeroSHA}
}

func (e *env) push(msg string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	sha := e.cl.Commit(msg)
	var pack []byte
	if wal.IsZero(e.head) {
		pack = e.cl.Pack(sha)
	} else {
		pack = e.cl.Pack(sha, e.head)
	}
	_, err := e.mgr.Commit(context.Background(), refs.Request{Repo: "o/r", ID: "p-" + msg, Pack: pack,
		Updates: []wal.RefUpdate{{Ref: "refs/heads/main", Old: e.head, New: sha}}})
	if err == nil {
		e.head = sha
	}
	return err
}

func (e *env) compactor(t *testing.T, st storage.Store) *Compactor {
	return &Compactor{Store: st, Replica: materializer.New(st, t.TempDir(), quiet), Node: "primary", Log: quiet, MinEntries: 1}
}

// assertRebuilds checks that a brand new replica reconstructs the exact head.
func assertRebuilds(t *testing.T, st storage.Store, head string) (applied int) {
	t.Helper()
	rep := materializer.New(st, t.TempDir(), quiet)
	defer rep.Lock("o/r")()
	lr, res, err := rep.Sync(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := lr.Refs(context.Background())
	if got["refs/heads/main"] != head {
		t.Fatalf("rebuilt head %s, want %s", got["refs/heads/main"], head)
	}
	if err := lr.Fsck(context.Background()); err != nil {
		t.Fatal(err)
	}
	return res.Applied
}

func TestCompactTrimsLogAndRebuildUsesSnapshot(t *testing.T) {
	st := storage.NewMemory()
	e := newEnv(t, st)
	for i := 0; i < 8; i++ {
		if err := e.push(fmt.Sprint("c", i)); err != nil {
			t.Fatal(err)
		}
	}
	c := e.compactor(t, st)
	res, err := c.Compact(context.Background(), "o/r")
	if err != nil || res.Skipped || res.SnapshotSeq != 8 || res.EntriesDrop != 8 {
		t.Fatalf("%+v %v", res, err)
	}
	idx, _, _ := index.Load(context.Background(), st, "o/r")
	if idx.Snapshot == nil || len(idx.Entries) != 0 || idx.LastSeq != 8 {
		t.Fatalf("index after compaction: %+v", idx)
	}
	e.push("after")
	if applied := assertRebuilds(t, st, e.head); applied != 1 {
		t.Fatalf("replay should be 1 entry after snapshot, got %d", applied)
	}
}

func TestStaleReplicaRecoversThroughSnapshot(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	e.push("a")
	rep := materializer.New(st, t.TempDir(), quiet)
	unlock := rep.Lock("o/r")
	rep.Sync(ctx, "o/r")
	unlock()
	for i := 0; i < 5; i++ {
		e.push(fmt.Sprint("b", i))
	}
	c := e.compactor(t, st)
	c.Compact(ctx, "o/r")
	if n, err := c.Collect(ctx, "o/r", 0); err != nil || n == 0 {
		t.Fatalf("collect: %d %v", n, err)
	}
	e.push("tail")
	// The stale replica needs entries 2..6 which are compacted and deleted.
	defer rep.Lock("o/r")()
	lr, res, err := rep.Sync(ctx, "o/r")
	if err != nil || !res.Rebuilt {
		t.Fatalf("%+v %v", res, err)
	}
	got, _ := lr.Refs(ctx)
	if got["refs/heads/main"] != e.head {
		t.Fatal("stale replica did not converge")
	}
}

func TestCrashBeforeIndexPublishLeavesRepoIntact(t *testing.T) {
	ctx := context.Background()
	mem := storage.NewMemory()
	f := storage.NewFaulty(mem)
	e := newEnv(t, mem)
	for i := 0; i < 4; i++ {
		e.push(fmt.Sprint("c", i))
	}
	before, _, _ := index.Load(ctx, mem, "o/r")
	// The compactor dies when it tries to publish the snapshot.
	f.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json"})
	c := e.compactor(t, f)
	if _, err := c.Compact(ctx, "o/r"); err == nil {
		t.Fatal("expected injected failure")
	}
	after, _, _ := index.Load(ctx, mem, "o/r")
	if after.LastSeq != before.LastSeq || len(after.Entries) != len(before.Entries) || after.Snapshot != nil {
		t.Fatal("failed compaction must not change the index")
	}
	assertRebuilds(t, mem, e.head)
	// Retry succeeds; leftover snapshot objects are harmless and reused.
	f.ClearRules()
	if res, err := c.Compact(ctx, "o/r"); err != nil || res.Skipped {
		t.Fatalf("%+v %v", res, err)
	}
	assertRebuilds(t, mem, e.head)
}

func TestCompactionRacesWithPushes(t *testing.T) {
	ctx := context.Background()
	for round := 0; round < 5; round++ {
		st := storage.NewMemory()
		e := newEnv(t, st)
		for i := 0; i < 3; i++ {
			e.push(fmt.Sprint("s", i))
		}
		c := e.compactor(t, st)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				if _, err := c.Compact(ctx, "o/r"); err != nil {
					t.Error(err)
				}
				time.Sleep(time.Millisecond)
			}
		}()
		for i := 0; i < 12; i++ {
			if err := e.push(fmt.Sprint("r", round, "-", i)); err != nil {
				t.Fatal(err)
			}
		}
		wg.Wait()
		c.Collect(ctx, "o/r", 0)
		idx, _, _ := index.Load(ctx, st, "o/r")
		if idx.LastSeq != 15 {
			t.Fatalf("round %d: lost or duplicated entries, last_seq=%d", round, idx.LastSeq)
		}
		assertRebuilds(t, st, e.head)
	}
}

func TestCollectKeepsRecentAndLiveObjects(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	for i := 0; i < 4; i++ {
		e.push(fmt.Sprint("c", i))
	}
	c := e.compactor(t, st)
	c.Compact(ctx, "o/r")
	// Within the retention window nothing may be deleted.
	if n, _ := c.Collect(ctx, "o/r", time.Hour); n != 0 {
		t.Fatalf("collected %d objects inside retention", n)
	}
	e.push("live")
	if n, _ := c.Collect(ctx, "o/r", 0); n == 0 {
		t.Fatal("expired objects should be collected")
	}
	assertRebuilds(t, st, e.head)
}
