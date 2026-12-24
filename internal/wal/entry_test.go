package wal

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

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

func TestStageWritesFreshKeysPerAttempt(t *testing.T) {
	st := storage.NewMemory()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		e, err := Stage(ctx, st, "o/r", "p1", "n1", []byte("packdata"), nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Load(ctx, st, e.Key)
		if err != nil || got.ID != "p1" || got.Key != e.Key || e.StoredKey() != e.Key {
			t.Fatal(got, err)
		}
		if at, ok := StagedAt(e.Key); !ok || at.UnixMilli() != e.CreatedAt.UnixMilli() {
			t.Fatalf("stamp of %s: %v %v, created %v", e.Key, at, ok, e.CreatedAt)
		}
		if _, ok := StagedAt(e.Pack.Key); !ok {
			t.Fatalf("pack key %s has no stamp", e.Pack.Key)
		}
		if e.Pack.Size != 8 {
			t.Fatal("size")
		}
	}
	keys, _ := st.List(ctx, "repos/o/r/")
	if len(keys) != 6 {
		t.Fatalf("want 3 attempts x (pack + entry) with no key written twice, got %v", keys)
	}
}

func TestStagedAtLegacyKeysHaveNoStamp(t *testing.T) {
	for _, k := range []string{EntryKey("o/r", "push-1"), EntryKey("o/r", "a.b"), PackKey("o/r", "abc123"), "repos/o/r/wal/cmp-1-3-ab12.wal"} {
		if _, ok := StagedAt(k); ok {
			t.Errorf("legacy key %s parsed as stamped", k)
		}
	}
	a := Attempt{Stamp: time.UnixMilli(1700000000123).UTC(), Nonce: "deadbeef"}
	for _, k := range []string{AttemptEntryKey("o/r", "push.with.dots", a), AttemptPackKey("o/r", "abc", a)} {
		at, ok := StagedAt(k)
		if !ok || at.UnixMilli() != 1700000000123 {
			t.Errorf("%s: %v %v", k, at, ok)
		}
	}
}

func TestIsZero(t *testing.T) {
	if !IsZero("") || !IsZero(ZeroSHA) || IsZero("0a") {
		t.Fatal("IsZero")
	}
}
