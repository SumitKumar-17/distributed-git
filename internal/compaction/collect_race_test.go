package compaction

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

// hookStore runs onDelete just before every Delete reaches the inner store,
// which lets a test place a client step at an exact point inside Collect.
type hookStore struct {
	storage.Store
	mu       sync.Mutex
	onDelete func(key string)
}

func (h *hookStore) Delete(ctx context.Context, key string) error {
	h.mu.Lock()
	f := h.onDelete
	h.onDelete = nil // fire once
	h.mu.Unlock()
	if f != nil {
		f(key)
	}
	return h.Store.Delete(ctx, key)
}

// assertNoDangling fails if any index pointer lacks its entry or pack.
func assertNoDangling(t *testing.T, st storage.Store, repo string) {
	t.Helper()
	ctx := context.Background()
	idx, _, err := index.Load(ctx, st, repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range idx.Entries {
		e, err := wal.Load(ctx, st, p.Key)
		if err != nil {
			t.Fatalf("index points at missing entry %s (seq %d): %v", p.Key, p.Seq, err)
		}
		if e.Pack != nil {
			if _, _, err := st.Get(ctx, e.Pack.Key); err != nil {
				t.Fatalf("index points at entry %s whose pack %s is missing: %v", p.Key, e.Pack.Key, err)
			}
		}
	}
}

func upd(old, new string) []wal.RefUpdate {
	return []wal.RefUpdate{{Ref: "refs/heads/main", Old: old, New: new}}
}

// A client retries a push with the same idempotency id after its first attempt
// became garbage. The retry lands while Collect holds a stale "expired"
// verdict for the first attempt. Before the fix both attempts shared one key,
// so Collect deleted the retry's entry and the index pointed at nothing.
func TestCollectRacesSameIDRetry(t *testing.T) {
	ctx := context.Background()
	hs := &hookStore{Store: storage.NewMemory()}
	pack := []byte("PACK-one")
	// Attempt 1: staged, never published (crash before the CAS).
	if _, err := wal.Stage(ctx, hs, "o/r", "push-1", "n1", pack, upd(wal.ZeroSHA, "A")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	var published bool
	hs.onDelete = func(string) {
		// Attempt 2, same id: stage again and publish, then Collect resumes.
		e, err := wal.Stage(ctx, hs, "o/r", "push-1", "n1", pack, upd(wal.ZeroSHA, "A"))
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := index.Publish(ctx, hs, e, index.Options{Node: "n1"}); err != nil {
			t.Error(err)
			return
		}
		published = true
	}
	c := &Compactor{Store: hs, Log: quiet, Unsafe: true}
	if _, err := c.Collect(ctx, "o/r", 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if !published {
		t.Fatal("collect never deleted anything, the interleaving did not happen")
	}
	assertNoDangling(t, hs, "o/r")
}

// Two different pushes upload byte-identical packs, so they share a content
// hash key. The first push is abandoned and expires; the second re-uploads the
// pack and publishes while Collect is running. Collect must keep the pack.
func TestCollectRacesSharedPack(t *testing.T) {
	ctx := context.Background()
	hs := &hookStore{Store: storage.NewMemory()}
	pack := []byte("PACK-shared")
	if _, err := wal.Stage(ctx, hs, "o/r", "push-a", "n1", pack, upd(wal.ZeroSHA, "A")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	var published bool
	hs.onDelete = func(string) {
		e, err := wal.Stage(ctx, hs, "o/r", "push-b", "n2", pack, upd(wal.ZeroSHA, "A"))
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := index.Publish(ctx, hs, e, index.Options{Node: "n2"}); err != nil {
			t.Error(err)
			return
		}
		published = true
	}
	c := &Compactor{Store: hs, Log: quiet, Unsafe: true}
	if _, err := c.Collect(ctx, "o/r", 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if !published {
		t.Fatal("collect never deleted anything, the interleaving did not happen")
	}
	assertNoDangling(t, hs, "o/r")
}

func TestCollectRejectsRetentionBelowMinimum(t *testing.T) {
	st := storage.NewMemory()
	c := &Compactor{Store: st, Log: quiet}
	if _, err := c.Collect(context.Background(), "o/r", time.Minute); !errors.Is(err, ErrRetentionTooShort) {
		t.Fatalf("want ErrRetentionTooShort, got %v", err)
	}
	if _, err := c.Collect(context.Background(), "o/r", DefaultMinRetention); err != nil {
		t.Fatal(err)
	}
	c.MinRetention = time.Second
	if _, err := c.Collect(context.Background(), "o/r", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	c.Unsafe = true
	if _, err := c.Collect(context.Background(), "o/r", 0); err != nil {
		t.Fatal(err)
	}
}

// A client that died between its pack upload and its entry upload leaves a
// pack no entry names. It is collected once its own stamp is past retention,
// and not before.
func TestCollectRemovesOrphanPackAfterRetention(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	at := wal.NewAttempt()
	key := wal.AttemptPackKey("o/r", "abc", at)
	if _, err := st.Put(ctx, key, []byte("orphan")); err != nil {
		t.Fatal(err)
	}
	c := &Compactor{Store: st, Log: quiet, Unsafe: true}
	if n, err := c.Collect(ctx, "o/r", time.Hour); err != nil || n != 0 {
		t.Fatalf("young orphan pack collected: %d %v", n, err)
	}
	time.Sleep(30 * time.Millisecond)
	if n, err := c.Collect(ctx, "o/r", 10*time.Millisecond); err != nil || n != 1 {
		t.Fatalf("old orphan pack: %d %v", n, err)
	}
	if _, _, err := st.Get(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("orphan pack still there")
	}
}

// A publisher that sleeps past the deadline is refused, and the same id
// staged again (a new attempt) publishes, while Collect removes the first
// attempt's objects without touching the second's.
func TestExpiredAttemptIsRefusedAndRestagedSurvivesCollect(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	first, err := wal.Stage(ctx, st, "o/r", "push-1", "n", []byte("PACK"), upd(wal.ZeroSHA, "A"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	opt := index.Options{MaxStageAge: 20 * time.Millisecond}
	if _, err := index.Publish(ctx, st, first, opt); !errors.Is(err, index.ErrStageExpired) {
		t.Fatalf("want ErrStageExpired, got %v", err)
	}
	second, err := wal.Stage(ctx, st, "o/r", "push-1", "n", []byte("PACK"), upd(wal.ZeroSHA, "A"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Publish(ctx, st, second, index.Options{MaxStageAge: time.Minute}); err != nil {
		t.Fatal(err)
	}
	c := &Compactor{Store: st, Log: quiet, Unsafe: true}
	if n, err := c.Collect(ctx, "o/r", 20*time.Millisecond); err != nil || n != 2 {
		t.Fatalf("want first attempt's entry and pack collected, got %d %v", n, err)
	}
	assertNoDangling(t, st, "o/r")
}
