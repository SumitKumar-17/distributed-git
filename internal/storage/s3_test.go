package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func s3ForTest(t *testing.T) *S3 {
	t.Helper()
	if os.Getenv("DGIT_S3_ENDPOINT") == "" {
		t.Skip("DGIT_S3_ENDPOINT not set")
	}
	cfg, err := S3ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Bucket = fmt.Sprintf("halyard-test-%d", time.Now().UnixNano())
	s, err := NewS3EnsureBucket(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestS3Conformance(t *testing.T) { conformance(t, s3ForTest(t)) }

func TestS3CASRace(t *testing.T) {
	s := s3ForTest(t)
	ctx := context.Background()
	// 16 concurrent creators: exactly one wins.
	var wins, lost int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.PutIf(ctx, "idx", []byte(fmt.Sprint(i)), "")
			switch {
			case err == nil:
				atomic.AddInt32(&wins, 1)
			case errors.Is(err, ErrPreconditionFailed):
				atomic.AddInt32(&lost, 1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || lost != 15 {
		t.Fatalf("create race: wins=%d lost=%d", wins, lost)
	}
	// 16 concurrent updaters from the same version: exactly one wins.
	_, v, err := s.Get(ctx, "idx")
	if err != nil {
		t.Fatal(err)
	}
	wins, lost = 0, 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.PutIf(ctx, "idx", []byte(fmt.Sprintf("u%d", i)), v)
			switch {
			case err == nil:
				atomic.AddInt32(&wins, 1)
			case errors.Is(err, ErrPreconditionFailed):
				atomic.AddInt32(&lost, 1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || lost != 15 {
		t.Fatalf("update race: wins=%d lost=%d", wins, lost)
	}
	// If-Match on a missing key maps to precondition failed.
	if _, err := s.PutIf(ctx, "missing", []byte("x"), "deadbeef"); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("if-match on missing: %v", err)
	}
}

func TestS3ListPagination(t *testing.T) {
	s := s3ForTest(t)
	ctx := context.Background()
	for i := 0; i < 1105; i++ {
		if _, err := s.Put(ctx, fmt.Sprintf("many/%05d", i), []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := s.List(ctx, "many/")
	if err != nil || len(keys) != 1105 || keys[0] != "many/00000" || keys[1104] != "many/01104" {
		t.Fatalf("list: n=%d err=%v", len(keys), err)
	}
}

func TestS3KeyEncoding(t *testing.T) {
	s := s3ForTest(t)
	ctx := context.Background()
	k := "repos/org/my repo+x/a b&c=d.json"
	if _, err := s.Put(ctx, k, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	d, _, err := s.Get(ctx, k)
	if err != nil || string(d) != "hi" {
		t.Fatalf("%q %v", d, err)
	}
	keys, err := s.List(ctx, "repos/org/my repo")
	if err != nil || len(keys) != 1 || keys[0] != k {
		t.Fatalf("%v %v", keys, err)
	}
}

// Offline tests of error mapping and retries against a fake server.
func TestS3ErrorMappingAndRetry(t *testing.T) {
	var gets, puts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/b/flaky":
			if atomic.AddInt32(&gets, 1) < 3 {
				w.WriteHeader(503)
				return
			}
			w.Header().Set("ETag", `"abc"`)
			w.Write([]byte("ok"))
		case r.Method == "GET" && r.URL.Path == "/b/same":
			w.Header().Set("ETag", `"abc"`)
			w.WriteHeader(304)
		case r.Method == "PUT" && r.URL.Path == "/b/conflict":
			w.WriteHeader(409)
		case r.Method == "PUT" && r.URL.Path == "/b/stale":
			w.WriteHeader(412)
		case r.Method == "PUT" && r.URL.Path == "/b/down":
			atomic.AddInt32(&puts, 1)
			w.WriteHeader(500)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	s, err := NewS3(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d, v, err := s.Get(ctx, "flaky")
	if err != nil || string(d) != "ok" || v != "abc" || gets != 3 {
		t.Fatalf("retry: %q %q %v gets=%d", d, v, err, gets)
	}
	if _, v, nm, err := s.GetIfChanged(ctx, "same", "abc"); err != nil || !nm || v != "abc" {
		t.Fatalf("304: %v %v %v", v, nm, err)
	}
	if _, err := s.PutIf(ctx, "conflict", nil, ""); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("409: %v", err)
	}
	if _, err := s.PutIf(ctx, "stale", nil, "x"); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("412: %v", err)
	}
	if _, err := s.PutIf(ctx, "down", nil, "x"); !errors.Is(err, ErrUnavailable) || puts != 1 {
		t.Fatalf("5xx on PutIf must be unavailable and not retried: %v puts=%d", err, puts)
	}
	if _, _, err := s.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("404: %v", err)
	}
	srv.Close()
	if _, _, err := s.Get(ctx, "x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("network: %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	if s, err := FromEnv("mem"); err != nil || s == nil {
		t.Fatal(err)
	}
	if s, err := FromEnv("fs:" + t.TempDir()); err != nil || s == nil {
		t.Fatal(err)
	}
	if _, err := FromEnv("bogus"); err == nil {
		t.Fatal("want error")
	}
	if _, err := FromEnv("fs:"); err == nil {
		t.Fatal("want error")
	}
}
