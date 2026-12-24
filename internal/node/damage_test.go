package node_test

import (
	"context"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/chaos"
	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

const repo = "o/r"

type fixture struct {
	t     *testing.T
	n     *node.Node
	store storage.Store
	rng   *rand.Rand
	tips  map[string]string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st := storage.NewMemory()
	n, err := node.New(node.Config{Name: "n1", Store: st, DataDir: t.TempDir(), Log: testkit.Quiet})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, n: n, store: st, rng: rand.New(rand.NewSource(1)), tips: map[string]string{}}
}

// push advances ref by one commit through the real push path.
func (f *fixture) push(ref string) {
	f.t.Helper()
	old := f.tips[ref]
	c := chaos.MakeCommit(f.rng, old, "c"+ref+time.Now().String())
	old0 := old
	if old0 == "" {
		old0 = wal.ZeroSHA
	}
	res, err := f.n.Push(context.Background(), repo, []git.Command{{Ref: ref, Old: old0, New: c.SHA}}, c.Pack)
	if err != nil || len(res.Failed) > 0 || res.UnpackErr != "" {
		f.t.Fatalf("push %s: res=%+v err=%v", ref, res, err)
	}
	f.tips[ref] = c.SHA
}

func (f *fixture) refs() (map[string]string, error) {
	ctx := context.Background()
	lr, err := f.n.Fresh(ctx, repo)
	if err != nil {
		return nil, err
	}
	return lr.Refs(ctx)
}

func (f *fixture) wantRefs() {
	f.t.Helper()
	got, err := f.refs()
	if err != nil {
		f.t.Fatalf("read: %v", err)
	}
	if len(got) != len(f.tips) {
		f.t.Fatalf("read returned %d refs, want %d: %v", len(got), len(f.tips), got)
	}
	for r, s := range f.tips {
		if got[r] != s {
			f.t.Fatalf("ref %s = %q, want %q", r, got[r], s)
		}
	}
}

func (f *fixture) dir() string { return f.n.Replica.Dir(repo) }

// A repository whose ref files are gone but whose HEAD and object directory
// remain looks valid to git. The replica state still claims it is current, so
// the index answers 304; the node must notice before serving.
func TestFreshRebuildsWhenRefsVanish(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	f.push("refs/heads/b")
	f.wantRefs()
	if err := os.RemoveAll(filepath.Join(f.dir(), "refs", "heads")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.dir(), "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.wantRefs()
}

func TestFreshRebuildsWhenObjectsVanish(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	f.wantRefs()
	packs, _ := filepath.Glob(filepath.Join(f.dir(), "objects", "pack", "*"))
	if len(packs) == 0 {
		t.Fatal("no packs to remove")
	}
	for _, p := range packs {
		os.Remove(p)
	}
	f.wantRefs()
	lr, _ := f.n.Fresh(context.Background(), repo)
	if !lr.HasObject(context.Background(), f.tips["refs/heads/a"]) {
		t.Fatal("tip object still missing after the node served the read")
	}
}

func TestFreshRebuildsWhenHeadVanishes(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	f.wantRefs()
	os.Remove(filepath.Join(f.dir(), "HEAD"))
	f.wantRefs()
}

// A reader that obtained its repository handle before a rebuild started must
// see either the old complete state or the new complete state, never the
// emptied directory in between.
func TestReaderNeverSeesRebuildInProgress(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	f.push("refs/heads/b")
	ctx := context.Background()
	lr, err := f.n.Fresh(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	f.n.Replica.Hook = func(stage string) {
		if stage == "rebuild:init" {
			close(reached)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() {
		unlock := f.n.Replica.Lock(repo)
		defer unlock()
		_, _, err := f.n.Replica.Rebuild(ctx, repo)
		done <- err
	}()
	<-reached
	got, rerr := lr.Refs(ctx)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rerr == nil && len(got) != 2 {
		t.Fatalf("reader saw %d refs in the middle of a rebuild, want 2 (or an error): %v", len(got), got)
	}
}

// A rebuild (scrub repair, eviction, wipe) completing between a push's
// freshness check and its ref transaction replaces the repository the pack
// was ingested into. The push must still succeed.
func TestPushSurvivesRebuildBetweenFreshAndPrepare(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	ctx := context.Background()
	fired := false
	f.n.TestHook = func(stage string) {
		if stage != "push:before-prepare" || fired {
			return
		}
		fired = true
		done := make(chan struct{})
		go func() {
			defer close(done)
			unlock := f.n.Replica.Lock(repo)
			defer unlock()
			f.n.Replica.Rebuild(ctx, repo)
		}()
		select {
		case <-done:
		case <-time.After(400 * time.Millisecond):
		}
	}
	f.push("refs/heads/a")
	f.n.TestHook = nil
	f.wantRefs()
}

// If the ref transaction cannot be prepared although the index agrees with
// the pusher's old value, nothing was published and the failure must be a
// retryable error, never a stale-ref conflict.
func TestPrepareFailureWithMatchingIndexIsRetryable(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	lock := filepath.Join(f.dir(), "refs", "heads", "a.lock")
	f.n.TestHook = func(stage string) {
		if stage == "push:before-prepare" {
			os.WriteFile(lock, nil, 0o644) // a lock that keeps reappearing
		}
	}
	old := f.tips["refs/heads/a"]
	c := chaos.MakeCommit(f.rng, old, "x")
	res, err := f.n.Push(context.Background(), repo, []git.Command{{Ref: "refs/heads/a", Old: old, New: c.SHA}}, c.Pack)
	if err == nil {
		t.Fatalf("want a retryable error, got result %+v", res)
	}
	if !errors.Is(err, node.ErrRetryable) {
		t.Fatalf("error is not ErrRetryable: %v", err)
	}
	// A genuinely stale push is still a conflict.
	f.n.TestHook = nil
	os.Remove(lock)
	c2 := chaos.MakeCommit(f.rng, "", "y")
	res, err = f.n.Push(context.Background(), repo, []git.Command{{Ref: "refs/heads/a", Old: wal.ZeroSHA, New: c2.SHA}}, c2.Pack)
	if err != nil || len(res.Failed) != 1 {
		t.Fatalf("stale push: res=%+v err=%v", res, err)
	}
}

// Readers using leases while the repository is evicted, wiped and scrubbed
// over and over must never fail and never see anything but the full ref set.
func TestLeasedReadersSurviveEvictAndWipe(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	f.push("refs/heads/b")
	f.push("refs/heads/c")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	errc := make(chan error, 8)
	done := make(chan struct{})
	var reads atomic.Int64
	for i := 0; i < 4; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for {
				select {
				case <-stop:
					return
				default:
				}
				lr, release, err := f.n.Acquire(ctx, repo)
				if err != nil {
					errc <- err
					return
				}
				got, err := lr.Refs(ctx)
				release()
				if err != nil || len(got) != 3 {
					errc <- errors.New("leased read saw a damaged repository")
					return
				}
				reads.Add(1)
			}
		}()
	}
	for i := 0; i < 12; i++ {
		switch i % 3 {
		case 0:
			f.n.EvictIdle(0)
		case 1:
			if err := f.n.Wipe(); err != nil {
				t.Fatal(err)
			}
		case 2:
			f.n.Scrub(ctx, repo)
		}
		time.Sleep(15 * time.Millisecond)
	}
	close(stop)
	for i := 0; i < 4; i++ {
		<-done
	}
	select {
	case err := <-errc:
		t.Fatal(err)
	default:
	}
	f.wantRefs()
	if reads.Load() == 0 {
		t.Fatal("no read completed")
	}
	t.Logf("%d leased reads", reads.Load())
}

// Unleased readers may get an error while the repository is replaced, but an
// answer that is not an error must be the full ref set.
func TestUnleasedReadersNeverSeeAPartialAnswer(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	f.push("refs/heads/b")
	ctx := context.Background()
	stop := make(chan struct{})
	bad := make(chan string, 4)
	done := make(chan struct{})
	for i := 0; i < 3; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for {
				select {
				case <-stop:
					return
				default:
				}
				lr, err := f.n.Fresh(ctx, repo)
				if err != nil {
					continue
				}
				if got, err := lr.Refs(ctx); err == nil && len(got) != 2 {
					bad <- "partial answer"
					return
				}
			}
		}()
	}
	for i := 0; i < 9; i++ {
		switch i % 3 {
		case 0:
			f.n.EvictIdle(0)
		case 1:
			f.n.Wipe()
		case 2:
			unlock := f.n.Replica.Lock(repo)
			f.n.Replica.Rebuild(ctx, repo)
			unlock()
		}
		time.Sleep(15 * time.Millisecond)
	}
	close(stop)
	for i := 0; i < 3; i++ {
		<-done
	}
	select {
	case m := <-bad:
		t.Fatal(m)
	default:
	}
}
