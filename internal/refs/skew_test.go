package refs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/compaction"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

// hookStore runs hooks around store calls so a test can interleave a
// collector or a stall at an exact point of one push.
type hookStore struct {
	storage.Store
	mu        sync.Mutex
	afterWAL  func() // after an entry object (".wal") was uploaded
	beforeIdx func() // before the index is read
	entries   int
}

func (h *hookStore) Put(ctx context.Context, key string, data []byte) (storage.Version, error) {
	v, err := h.Store.Put(ctx, key, data)
	if err == nil && strings.HasSuffix(key, ".wal") {
		h.mu.Lock()
		h.entries++
		f := h.afterWAL
		h.mu.Unlock()
		if f != nil {
			f()
		}
	}
	return v, err
}

func (h *hookStore) GetIfChanged(ctx context.Context, key string, have storage.Version) ([]byte, storage.Version, bool, error) {
	h.mu.Lock()
	f := h.beforeIdx
	h.mu.Unlock()
	if f != nil && strings.HasSuffix(key, "index.json") {
		f()
	}
	return h.Store.GetIfChanged(ctx, key, have)
}

func (h *hookStore) Get(ctx context.Context, key string) ([]byte, storage.Version, error) {
	h.mu.Lock()
	f := h.beforeIdx
	h.mu.Unlock()
	if f != nil && strings.HasSuffix(key, "index.json") {
		f()
	}
	return h.Store.Get(ctx, key)
}

func push(id string) Request {
	return Request{Repo: "o/r", ID: id, Pack: []byte("PACKDATA-" + id),
		Updates: []wal.RefUpdate{{Ref: "refs/heads/main", Old: wal.ZeroSHA, New: "A"}}}
}

// skewedCollect models a collector whose clock is far ahead of the publisher's
// (equivalently, a publisher far behind): it considers everything staged so far
// expired and deletes it, while the publisher's own age check still passes.
func skewedCollect(t *testing.T, st storage.Store) func() {
	return func() {
		c := &compaction.Compactor{Store: st, Unsafe: true}
		if _, err := c.Collect(context.Background(), "o/r", 0); err != nil {
			t.Error(err)
		}
	}
}

func liveKeysExist(t *testing.T, st storage.Store) {
	t.Helper()
	ctx := context.Background()
	idx, _, err := index.Load(ctx, st, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range idx.Entries {
		e, err := wal.Load(ctx, st, p.Key)
		if err != nil {
			t.Fatalf("pointer %d to missing entry: %v", p.Seq, err)
		}
		if e.Pack != nil {
			if _, _, err := st.Get(ctx, e.Pack.Key); err != nil {
				t.Fatalf("pointer %d to missing pack: %v", p.Seq, err)
			}
		}
	}
}

// With the default (verification on) a collector that deleted the staged
// objects because of clock skew makes the publish fail instead of publishing a
// pointer to missing objects; with the opt-out the bug is reproduced.
func TestSkewedCollectorCannotCauseDanglingPointer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		opt      bool
		wantFail bool
	}{{"verify on (default)", false, true}, {"opt out", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := &hookStore{Store: storage.NewMemory()}
			h.afterWAL = skewedCollect(t, h.Store) // every attempt is collected right after staging
			m := &Manager{Store: h, Node: "n", NoVerifyStaged: tc.opt}
			_, err := m.Commit(ctx, push("p1"))
			if tc.wantFail {
				if !errors.Is(err, index.ErrStagedMissing) {
					t.Fatalf("want ErrStagedMissing, got %v", err)
				}
				if h.entries != 2 {
					t.Fatalf("staged %d times, want 1 restage", h.entries)
				}
				if idx, _, _ := index.Load(ctx, h.Store, "o/r"); idx.LastSeq != 0 {
					t.Fatal("something was published")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			idx, _, _ := index.Load(ctx, h.Store, "o/r")
			if _, _, err := h.Store.Get(ctx, idx.Entries[0].Key); err == nil {
				t.Fatal("expected the opt-out path to publish a dangling pointer (documented hazard)")
			}
		})
	}
}

// A single collection between staging and publication is repaired by the one
// automatic restage, and the published pointer resolves.
func TestCommitRestagesAfterSkewedCollect(t *testing.T) {
	h := &hookStore{Store: storage.NewMemory()}
	var once sync.Once
	h.afterWAL = func() { once.Do(skewedCollect(t, h.Store)) }
	m := &Manager{Store: h, Node: "n"}
	if _, err := m.Commit(context.Background(), push("p1")); err != nil {
		t.Fatal(err)
	}
	if h.entries != 2 {
		t.Fatalf("staged %d times, want 2", h.entries)
	}
	liveKeysExist(t, h.Store)
}

// A batch that stalls past the publish deadline is staged again once with a
// fresh attempt key instead of failing the push.
func TestCommitRestagesOnceOnExpiredStage(t *testing.T) {
	ctx := context.Background()
	for _, always := range []bool{false, true} {
		h := &hookStore{Store: storage.NewMemory()}
		var n int
		var mu sync.Mutex
		h.beforeIdx = func() {
			mu.Lock()
			n++
			stall := always || n == 1
			mu.Unlock()
			if stall {
				time.Sleep(80 * time.Millisecond)
			}
		}
		m := &Manager{Store: h, Node: "n", Index: index.Options{MaxStageAge: 40 * time.Millisecond}}
		_, err := m.Commit(ctx, push("p1"))
		if always {
			if !errors.Is(err, index.ErrStageExpired) {
				t.Fatalf("persistent stall: want ErrStageExpired, got %v", err)
			}
			if h.entries != 2 {
				t.Fatalf("persistent stall: staged %d times, restage must be bounded to one", h.entries)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.entries != 2 {
			t.Fatalf("staged %d times, want 2", h.entries)
		}
		idx, _, _ := index.Load(ctx, h.Store, "o/r")
		if idx.LastSeq != 1 || len(idx.Entries) != 1 {
			t.Fatalf("want one pointer, got %d", len(idx.Entries))
		}
		liveKeysExist(t, h.Store)
	}
}

// Store calls per push, default versus opt-out (reported in docs/protocol.md).
func TestVerifyStagedPerPushCost(t *testing.T) {
	cost := func(noVerify, pack bool) map[string]int {
		f := storage.NewFaulty(storage.NewMemory())
		m := &Manager{Store: f, Node: "n", NoVerifyStaged: noVerify}
		const n = 10
		for i := 0; i < n; i++ {
			r := Request{Repo: "o/r", ID: string(rune('a' + i)), Updates: []wal.RefUpdate{{Ref: "refs/heads/b" + string(rune('a'+i)), Old: wal.ZeroSHA, New: "A"}}}
			if pack {
				r.Pack = []byte("x")
			}
			if _, err := m.Commit(context.Background(), r); err != nil {
				t.Fatal(err)
			}
		}
		out := map[string]int{}
		for _, op := range []string{"get", "put", "putif", "list"} {
			out[op] = f.Calls(op) / n
		}
		return out
	}
	for _, pack := range []bool{true, false} {
		on, off := cost(false, pack), cost(true, pack)
		t.Logf("pack=%v per push, verify on %v, opt-out %v", pack, on, off)
		want := 1
		if pack {
			want = 2
		}
		if on["list"]-off["list"] != want || on["put"] != off["put"] || on["putif"] != off["putif"] {
			t.Fatalf("pack=%v: unexpected cost delta on=%v off=%v", pack, on, off)
		}
	}
}
