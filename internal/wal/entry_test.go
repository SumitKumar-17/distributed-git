package wal

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func TestEncodeDecodeDetectsCorruption(t *testing.T) {
	e := &Entry{Repo: "o/r", ID: "p1", Kind: KindPush, RefUpdates: []RefUpdate{{"refs/heads/main", ZeroSHA, "abc"}}}
	b, err := e.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(b); err != nil {
		t.Fatal(err)
	}
	bad := bytes.Replace(b, []byte("abc"), []byte("abd"), 1)
	if _, err := Decode(bad); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("want corrupt, got %v", err)
	}
}

func TestStageIsIdempotent(t *testing.T) {
	st := storage.NewMemory()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		e, err := Stage(ctx, st, "o/r", "p1", "n1", []byte("packdata"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Load(ctx, st, EntryKey("o/r", "p1")); err != nil {
			t.Fatal(err)
		}
		if e.Pack.Size != 8 {
			t.Fatal("size")
		}
	}
	keys, _ := st.List(ctx, "repos/o/r/")
	if len(keys) != 2 {
		t.Fatalf("want 1 pack + 1 entry, got %v", keys)
	}
}

func TestIsZero(t *testing.T) {
	if !IsZero("") || !IsZero(ZeroSHA) || IsZero("0a") {
		t.Fatal("IsZero")
	}
}
