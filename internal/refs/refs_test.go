package refs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

func run(t *testing.T, noBatch bool, writers int) (casCalls int, idx *index.Index) {
	mem := storage.NewMemory()
	f := storage.NewFaulty(mem)
	// Model an object store with 5 ms conditional-write latency.
	f.AddRule(storage.Rule{Op: "putif", Delay: 5 * time.Millisecond})
	m := &Manager{Store: f, Node: "n", NoBatch: noBatch}
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := m.Commit(context.Background(), Request{Repo: "o/r", ID: fmt.Sprint("p", i),
				Updates: []wal.RefUpdate{{Ref: fmt.Sprint("refs/heads/b", i), Old: wal.ZeroSHA, New: "X"}}})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	idx, _, _ = index.Load(context.Background(), mem, "o/r")
	return f.Calls("putif"), idx
}

func TestGroupCommitReducesCASCalls(t *testing.T) {
	const n = 48
	batched, idx := run(t, false, n)
	if idx.LastSeq != n || len(idx.Refs) != n {
		t.Fatalf("lost writes: seq=%d refs=%d", idx.LastSeq, len(idx.Refs))
	}
	unbatched, idx2 := run(t, true, n)
	if idx2.LastSeq != n {
		t.Fatalf("unbatched lost writes: %d", idx2.LastSeq)
	}
	t.Logf("%d concurrent pushes: %d CAS calls with group commit, %d without", n, batched, unbatched)
	if batched >= unbatched/2 {
		t.Fatalf("group commit ineffective: %d vs %d", batched, unbatched)
	}
}

func TestGroupCommitSameRefStillSingleWinner(t *testing.T) {
	for round := 0; round < 20; round++ {
		m := &Manager{Store: storage.NewMemory(), Node: "n"}
		if _, err := m.Commit(context.Background(), Request{Repo: "o/r", ID: "seed", Updates: []wal.RefUpdate{{Ref: "refs/heads/main", Old: wal.ZeroSHA, New: "A"}}}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, errs[i] = m.Commit(context.Background(), Request{Repo: "o/r", ID: fmt.Sprint("p", i), Updates: []wal.RefUpdate{{Ref: "refs/heads/main", Old: "A", New: fmt.Sprint("N", i)}}})
			}(i)
		}
		wg.Wait()
		wins := 0
		for _, e := range errs {
			if e == nil {
				wins++
			} else if !IsConflict(e) {
				t.Fatal(e)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: %d winners", round, wins)
		}
	}
}
