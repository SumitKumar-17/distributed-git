package replication

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestHintRoundTripAndMalformed(t *testing.T) {
	h := Hint{Repo: "org/repo", Node: "n1", ETag: "abc123", Seq: 77}
	got, err := DecodeHint(h.Encode())
	if err != nil || got != h {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range [][]byte{nil, []byte("xx"), append(h.Encode(), 1), h.Encode()[:10]} {
		if _, err := DecodeHint(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

type recorder struct {
	mu   sync.Mutex
	seqs []uint64
}

func (r *recorder) add(h Hint) { r.mu.Lock(); r.seqs = append(r.seqs, h.Seq); r.mu.Unlock() }
func (r *recorder) get() []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]uint64(nil), r.seqs...)
}

func pair(t *testing.T) (*Gossiper, *Gossiper, *recorder) {
	rec := &recorder{}
	a, err := NewGossiper("a", "127.0.0.1:0", func(Hint) {})
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewGossiper("b", "127.0.0.1:0", rec.add)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go a.Run(ctx)
	go b.Run(ctx)
	a.SetPeers(map[string]string{"b": b.Addr()})
	return a, b, rec
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func TestDeliveryDedupeAndStale(t *testing.T) {
	a, b, rec := pair(t)
	for _, s := range []uint64{5, 5, 3, 6} {
		a.Broadcast(Hint{Repo: "r", Seq: s})
		time.Sleep(10 * time.Millisecond)
	}
	waitFor(t, func() bool { return b.Received.Load() == 4 })
	got := rec.get()
	if len(got) != 2 || got[0] != 5 || got[1] != 6 {
		t.Fatalf("handler saw %v, want [5 6]", got)
	}
	if b.Duplicates.Load() != 1 || b.Stale.Load() != 1 {
		t.Fatalf("dup=%d stale=%d", b.Duplicates.Load(), b.Stale.Load())
	}
}

func TestDropAll(t *testing.T) {
	a, b, rec := pair(t)
	b.SetFaults(1, 0, 0)
	for i := uint64(1); i <= 10; i++ {
		a.Broadcast(Hint{Repo: "r", Seq: i})
	}
	waitFor(t, func() bool { return b.Dropped.Load() == 10 })
	if len(rec.get()) != 0 {
		t.Fatal("dropped packets must not reach handler")
	}
}
