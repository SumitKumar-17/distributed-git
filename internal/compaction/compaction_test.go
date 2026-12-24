package compaction

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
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
	return &Compactor{Store: st, Replica: materializer.New(st, t.TempDir(), quiet), Node: "primary", Log: quiet, MinMerge: 4, BaseBytes: 64, Unsafe: true}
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

func TestGeometricMergeShortensLogAndRebuildMatches(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	c := e.compactor(t, st)
	var total int
	for i := 0; i < 40; i++ {
		if err := e.push(fmt.Sprint("c", i)); err != nil {
			t.Fatal(err)
		}
		// Compact as we go, like the background loop does.
		res, err := c.Compact(ctx, "o/r")
		if err != nil {
			t.Fatal(err)
		}
		total += res.Merges
	}
	idx, _, _ := index.Load(ctx, st, "o/r")
	if idx.LastSeq != 40 {
		t.Fatalf("last_seq %d", idx.LastSeq)
	}
	if len(idx.Entries) > 12 || idx.Frontier == 0 || total == 0 {
		t.Fatalf("log not compacted: %d pointers, frontier %d, merges %d", len(idx.Entries), idx.Frontier, total)
	}
	// Pointers tile [1, last_seq] without gaps or overlaps.
	next := uint64(1)
	for _, p := range idx.Entries {
		if p.Start() != next {
			t.Fatalf("pointer %+v does not start at %d", p, next)
		}
		next = p.Seq + 1
	}
	if next != 41 {
		t.Fatalf("pointers end at %d", next-1)
	}
	if applied := assertRebuilds(t, st, e.head); applied != len(idx.Entries) {
		t.Fatalf("rebuild replayed %d, index has %d pointers", applied, len(idx.Entries))
	}
}

func TestCompactionPreservesBranchCreateAndDelete(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	push := func(id string, ups ...wal.RefUpdate) {
		sha := e.cl.Commit(id)
		var pack []byte
		if wal.IsZero(e.head) {
			pack = e.cl.Pack(sha)
		} else {
			pack = e.cl.Pack(sha, e.head)
		}
		for i := range ups {
			if ups[i].New == "NEW" {
				ups[i].New = sha
			}
		}
		if _, err := e.mgr.Commit(ctx, refs.Request{Repo: "o/r", ID: id, Pack: pack, Updates: ups}); err != nil {
			t.Fatal(err)
		}
		e.head = sha
	}
	push("a", wal.RefUpdate{Ref: "refs/heads/main", Old: wal.ZeroSHA, New: "NEW"})
	main := e.head
	push("b", wal.RefUpdate{Ref: "refs/heads/feature", Old: wal.ZeroSHA, New: "NEW"})
	feat := e.head
	push("c", wal.RefUpdate{Ref: "refs/heads/main", Old: main, New: "NEW"})
	main = e.head
	// delete the feature branch (no pack needed)
	if _, err := e.mgr.Commit(ctx, refs.Request{Repo: "o/r", ID: "del", Updates: []wal.RefUpdate{{Ref: "refs/heads/feature", Old: feat, New: wal.ZeroSHA}}}); err != nil {
		t.Fatal(err)
	}
	c := e.compactor(t, st)
	c.MinMerge, c.Ratio = 2, 1e9 // merge everything
	if res, err := c.Compact(ctx, "o/r"); err != nil || res.Skipped {
		t.Fatalf("%+v %v", res, err)
	}
	rep := materializer.New(st, t.TempDir(), quiet)
	defer rep.Lock("o/r")()
	lr, _, err := rep.Sync(ctx, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := lr.Refs(ctx)
	if len(got) != 1 || got["refs/heads/main"] != main {
		t.Fatalf("refs after compaction rebuild: %v (want only main=%s)", got, main)
	}
}

func TestStaleReplicaRecoversAfterCompactionAndGC(t *testing.T) {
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
	if res, err := c.Compact(ctx, "o/r"); err != nil || res.Skipped {
		t.Fatalf("%+v %v", res, err)
	}
	if n, err := c.Collect(ctx, "o/r", 0); err != nil || n == 0 {
		t.Fatalf("collect: %d %v", n, err)
	}
	e.push("tail")
	// The stale replica needs entries that were merged and deleted; the merged
	// pointer straddles its position and applies cleanly, or it rebuilds.
	defer rep.Lock("o/r")()
	lr, res, err := rep.Sync(ctx, "o/r")
	if err != nil {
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
	for i := 0; i < 5; i++ {
		e.push(fmt.Sprint("c", i))
	}
	before, _, _ := index.Load(ctx, mem, "o/r")
	// The compactor dies when it tries to publish the merged pointer.
	f.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json"})
	c := e.compactor(t, f)
	if _, err := c.Compact(ctx, "o/r"); err == nil {
		t.Fatal("expected injected failure")
	}
	after, _, _ := index.Load(ctx, mem, "o/r")
	if after.LastSeq != before.LastSeq || len(after.Entries) != len(before.Entries) || after.Frontier != 0 {
		t.Fatal("failed compaction must not change the index")
	}
	assertRebuilds(t, mem, e.head)
	// Retry succeeds; leftover objects are harmless and reused.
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
		c.MinMerge = 2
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
	for i := 0; i < 5; i++ {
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

// Ref-only pushes (new branches at an existing commit, deletes) add no
// objects; the real compactor must merge them and a rebuild must still match.
func TestCompactionMergesRefOnlyPushes(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	e := newEnv(t, st)
	c := e.compactor(t, st)
	if err := e.push("base"); err != nil {
		t.Fatal(err)
	}
	const n = 120
	for i := 0; i < n; i++ {
		ref := fmt.Sprintf("refs/heads/b%d", i%3)
		var ups wal.RefUpdate
		// create, then delete, on three rotating branches: no objects either way
		if i < 3 {
			ups = wal.RefUpdate{Ref: ref, Old: wal.ZeroSHA, New: e.head}
		} else if (i/3)%2 == 1 {
			ups = wal.RefUpdate{Ref: ref, Old: e.head, New: wal.ZeroSHA}
		} else {
			ups = wal.RefUpdate{Ref: ref, Old: wal.ZeroSHA, New: e.head}
		}
		if _, err := e.mgr.Commit(ctx, refs.Request{Repo: "o/r", ID: fmt.Sprint("ro", i), Updates: []wal.RefUpdate{ups}}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Compact(ctx, "o/r"); err != nil {
			t.Fatal(err)
		}
	}
	idx, _, _ := index.Load(ctx, st, "o/r")
	t.Logf("%d ref-only pushes: %d pointers", n, len(idx.Entries))
	if len(idx.Entries) > 30 {
		t.Fatalf("ref-only pushes not compacted: %d pointers", len(idx.Entries))
	}
	assertRebuilds(t, st, e.head)
}

// dropStore deletes every uploaded entry object right after the upload,
// modelling a collector that took the merge's staged objects (clock skew).
type dropStore struct {
	storage.Store
	drop bool
}

func (d *dropStore) Put(ctx context.Context, key string, data []byte) (storage.Version, error) {
	v, err := d.Store.Put(ctx, key, data)
	if err == nil && d.drop && strings.Contains(key, "/wal/cmp-") {
		_ = d.Store.Delete(ctx, key)
	}
	return v, err
}

func TestMergeRefusesToPublishCollectedEntry(t *testing.T) {
	ctx := context.Background()
	mem := storage.NewMemory()
	ds := &dropStore{Store: mem}
	e := newEnv(t, mem)
	for i := 0; i < 6; i++ {
		if err := e.push(fmt.Sprint("c", i)); err != nil {
			t.Fatal(err)
		}
	}
	ds.drop = true
	c := e.compactor(t, ds)
	res, err := c.Compact(ctx, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	idx, _, _ := index.Load(ctx, mem, "o/r")
	if res.Merges != 0 || len(idx.Entries) != 6 {
		t.Fatalf("merged a collected entry: merges=%d pointers=%d", res.Merges, len(idx.Entries))
	}
	assertRebuilds(t, mem, e.head)
}
