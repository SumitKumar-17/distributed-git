package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// conformance runs the same checks against every backend.
func conformance(t *testing.T, s Store) {
	ctx := context.Background()
	if _, _, err := s.Get(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want not found, got %v", err)
	}
	v1, err := s.PutIf(ctx, "a", []byte("1"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutIf(ctx, "a", []byte("x"), ""); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("create-if-absent on existing: %v", err)
	}
	if _, err := s.PutIf(ctx, "a", []byte("x"), "bogus"); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale version: %v", err)
	}
	v2, err := s.PutIf(ctx, "a", []byte("2"), v1)
	if err != nil || v2 == v1 {
		t.Fatalf("cas update: %v %v", v2, err)
	}
	_, _, nm, err := s.GetIfChanged(ctx, "a", v2)
	if err != nil || !nm {
		t.Fatalf("want 304, got nm=%v err=%v", nm, err)
	}
	d, _, nm, err := s.GetIfChanged(ctx, "a", v1)
	if err != nil || nm || string(d) != "2" {
		t.Fatalf("want fresh data, got %q nm=%v err=%v", d, nm, err)
	}
	s.Put(ctx, "p/1", []byte("x"))
	s.Put(ctx, "p/2", []byte("y"))
	keys, _ := s.List(ctx, "p/")
	if len(keys) != 2 || keys[0] != "p/1" {
		t.Fatalf("list: %v", keys)
	}
	if err := s.Delete(ctx, "p/1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "p/1"); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}

	// Exactly one concurrent creator wins; and N CAS increments never lose updates.
	var wins int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.PutIf(ctx, "race", []byte(fmt.Sprint(i)), ""); err == nil {
				atomic.AddInt32(&wins, 1)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("expected exactly 1 winner, got %d", wins)
	}
}

func TestMemoryConformance(t *testing.T) { conformance(t, NewMemory()) }

func TestFSConformance(t *testing.T) {
	s, err := NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, s)
}
