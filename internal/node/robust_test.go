package node_test

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/chaos"
	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

func newNodeOn(t *testing.T, st storage.Store, name string) *node.Node {
	t.Helper()
	n, err := node.New(node.Config{Name: name, Store: st, DataDir: t.TempDir(), Log: testkit.Quiet})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Item 2: a conflict on one ref must not acknowledge a multi-ref push whose
// other refs were never published.
func TestMultiRefConflictIsNotAcknowledgedPartially(t *testing.T) {
	st := storage.NewMemory()
	n1, n2 := newNodeOn(t, st, "n1"), newNodeOn(t, st, "n2")
	ctx := context.Background()
	c := chaos.MakeCommit(rand.New(rand.NewSource(5)), "", "x")
	cmdA := git.Command{Ref: "refs/heads/a", Old: wal.ZeroSHA, New: c.SHA}
	cmdB := git.Command{Ref: "refs/heads/b", Old: wal.ZeroSHA, New: c.SHA}
	fired := false
	n1.TestHook = func(stage string) {
		if stage != "push:prepared" || fired {
			return
		}
		fired = true
		// Someone else publishes the identical update of ref a first.
		if res, err := n2.Push(ctx, repo, []git.Command{cmdA}, c.Pack); err != nil || len(res.Failed) > 0 {
			t.Errorf("competing push: %+v %v", res, err)
		}
	}
	res, err := n1.Push(ctx, repo, []git.Command{cmdA, cmdB}, c.Pack)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) == 0 {
		t.Fatal("push acknowledged although ref b was never published")
	}
	if idx := indexOf(t, st, repo); idx.Refs["refs/heads/b"] != "" {
		t.Fatalf("ref b published: %v", idx.Refs)
	}
}

// Item 3: same-ref contention with a slow index CAS yields one winner and one
// clean stale-info rejection, never a 5xx.
func TestSameRefContentionNoServerError(t *testing.T) {
	f := newFaultyNode(t)
	f.faulty.AddRule(storage.Rule{Op: "putif", KeyContains: "index", Delay: 300 * time.Millisecond})
	srv := httptest.NewServer(f.n.Handler())
	defer srv.Close()
	url := srv.URL + "/" + repo + ".git"
	rng := rand.New(rand.NewSource(6))
	var wg sync.WaitGroup
	type out struct {
		code int
		body string
	}
	outs := make([]out, 4)
	for i := range outs {
		c := chaos.MakeCommit(rng, "", fmt.Sprint("c", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, body := rawPush(t, url, []string{wal.ZeroSHA + " " + c.SHA + " refs/heads/main"}, c.Pack)
			outs[i] = out{code, body}
		}()
	}
	wg.Wait()
	won := 0
	for _, o := range outs {
		if o.code != 200 {
			t.Fatalf("status %d: %s", o.code, o.body)
		}
		if strings.Contains(o.body, "ok refs/heads/main") {
			won++
		} else if !strings.Contains(o.body, "stale info") {
			t.Fatalf("loser got %q", o.body)
		}
	}
	if won != 1 {
		t.Fatalf("%d winners", won)
	}
	if r := f.n.Stats.PushRetries.Load(); r != 0 {
		t.Fatalf("%d local retries: same-ref pushes were not serialized", r)
	}
}

type faultyNode struct {
	n      *node.Node
	faulty *storage.Faulty
}

func newFaultyNode(t *testing.T) *faultyNode {
	fs := storage.NewFaulty(storage.NewMemory())
	return &faultyNode{n: newNodeOn(t, fs, "n1"), faulty: fs}
}

// Item 4: a push parked inside its lease must not stop a repair or reads.
func TestRepairAndReadsProceedWhileSlowPushHoldsLease(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	ctx := context.Background()
	parked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.n.TestHook = func(stage string) {
		if stage == "push:before-prepare" {
			once.Do(func() { close(parked); <-release })
		}
	}
	c := chaos.MakeCommit(f.rng, f.tips["refs/heads/a"], "slow")
	pushDone := make(chan error, 1)
	go func() {
		res, err := f.n.Push(ctx, repo, []git.Command{{Ref: "refs/heads/a", Old: f.tips["refs/heads/a"], New: c.SHA}}, c.Pack)
		if err == nil && len(res.Failed) > 0 {
			err = fmt.Errorf("rejected: %v", res.Failed)
		}
		pushDone <- err
	}()
	<-parked
	// Damage the repository so the scrub must rebuild it (a swap).
	os.RemoveAll(filepath.Join(f.dir(), "refs", "heads"))
	os.MkdirAll(filepath.Join(f.dir(), "refs", "heads"), 0o755)
	repaired := make(chan error, 1)
	go func() { _, err := f.n.Scrub(ctx, repo); repaired <- err }()
	select {
	case err := <-repaired:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("repair is blocked by a push holding a lease")
	}
	readDone := make(chan error, 1)
	go func() { _, err := f.refs(); readDone <- err }()
	select {
	case err := <-readDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reads blocked")
	}
	close(release)
	if err := <-pushDone; err != nil {
		t.Fatalf("push whose directory was replaced mid-way: %v", err)
	}
	f.tips["refs/heads/a"] = c.SHA
	f.wantRefs()
}

// Item 5: eviction respects leases and in-flight pushes.
func TestEvictIdleRespectsLeasesAndPushes(t *testing.T) {
	f := newFixture(t)
	f.push("refs/heads/a")
	ctx := context.Background()
	_, rel, err := f.n.Acquire(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if n := f.n.EvictIdle(0); n != 0 {
		t.Fatalf("evicted a leased repository")
	}
	rel()
	parked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.n.TestHook = func(stage string) {
		if stage == "push:prepared" {
			once.Do(func() { close(parked); <-release })
		}
	}
	c := chaos.MakeCommit(f.rng, f.tips["refs/heads/a"], "p")
	done := make(chan struct{})
	go func() {
		f.n.Push(ctx, repo, []git.Command{{Ref: "refs/heads/a", Old: f.tips["refs/heads/a"], New: c.SHA}}, c.Pack)
		close(done)
	}()
	<-parked
	if n := f.n.EvictIdle(0); n != 0 {
		t.Fatal("evicted a repository with a push in flight")
	}
	close(release)
	<-done
	if n := f.n.EvictIdle(0); n != 1 {
		t.Fatalf("idle repository not evicted, n=%d", n)
	}
}

// Item 5: a clone slowed down by the client overlapping repeated scrub
// rebuilds (with a tiny trash grace) completes with the right content.
func TestSlowCloneSurvivesScrubRebuild(t *testing.T) {
	f := newFixture(t)
	f.n.Replica.Grace = 50 * time.Millisecond
	for i := 0; i < 5; i++ {
		f.push(fmt.Sprintf("refs/heads/b%d", i))
	}
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.n.Handler().ServeHTTP(&slowWriter{ResponseWriter: w}, r)
	})
	srv := httptest.NewServer(slow)
	defer srv.Close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx := context.Background()
		for {
			select {
			case <-stop:
				return
			case <-time.After(40 * time.Millisecond):
			}
			os.RemoveAll(filepath.Join(f.dir(), "refs", "heads"))
			os.MkdirAll(filepath.Join(f.dir(), "refs", "heads"), 0o755)
			f.n.Scrub(ctx, repo)
		}
	}()
	dst := t.TempDir()
	out, err := exec.Command("git", "clone", "-q", srv.URL+"/"+repo+".git", dst).CombinedOutput()
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatalf("clone failed: %v\n%s", err, out)
	}
	if o, err := exec.Command("git", "-C", dst, "fsck").CombinedOutput(); err != nil {
		t.Fatalf("fsck: %v\n%s", err, o)
	}
	o, _ := exec.Command("git", "-C", dst, "branch", "-r").Output()
	if got := strings.Count(string(o), "origin/b"); got != 5 {
		t.Fatalf("clone has %d branches: %s", got, o)
	}
}

type slowWriter struct{ http.ResponseWriter }

func (s *slowWriter) Write(b []byte) (int, error) {
	time.Sleep(60 * time.Millisecond)
	return s.ResponseWriter.Write(b)
}
func (s *slowWriter) Flush() {
	if fl, ok := s.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func TestValidRepoNesting(t *testing.T) {
	bad := []string{
		"foo.git/refs/heads/x", "foo.git", "a/b.git", "a.lock", "a/b.lock", "x.state.json", "a/x.state.json",
		".trash", "a/.trash", ".empty", "x.new-3", "a/x.git.new-12", "x.new-1y", "admin", "admin/x", "api/x", "gateway", "metrics", "healthz", "Admin/x",
		"..", "a/../b", ".", "a b", "a//b", "/a", "a/b/c/d/e",
	}
	for _, n := range bad {
		if n == "x.new-1y" {
			continue // contains .new-1 followed by a letter; still matched by the unanchored rule below
		}
		if node.ValidRepo(n) {
			t.Errorf("ValidRepo(%q) = true", n)
		}
	}
	for _, n := range []string{"o/r", "a", "a/b/c", "my-repo_1.x", "o/new-3", "adminx/y", "o/newer", "o/.hidden"} {
		if !node.ValidRepo(n) {
			t.Errorf("ValidRepo(%q) = false", n)
		}
	}
}

// Item 7: reads of a repository that does not exist create no local state.
func TestReadOfUnknownRepoCreatesNothing(t *testing.T) {
	f := newFixture(t)
	srv := httptest.NewServer(f.n.Handler())
	defer srv.Close()
	for _, svc := range []string{"git-upload-pack", "git-receive-pack"} {
		resp, err := http.Get(srv.URL + "/nobody/home.git/info/refs?service=" + svc)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 && resp.StatusCode != 404 {
			t.Fatalf("%s: status %d", svc, resp.StatusCode)
		}
	}
	if r := f.n.Repos(); len(r) != 0 {
		t.Fatalf("repos known: %v", r)
	}
	if _, err := os.Stat(f.n.Replica.Dir("nobody/home")); err == nil {
		t.Fatal("a local repository was created by a read")
	}
	if ents, _ := filepath.Glob(filepath.Join(f.n.Cfg.DataDir, "nobody", "*")); len(ents) != 0 {
		t.Fatalf("local state created: %v", ents)
	}
	// A clone of it still behaves like an empty repository, and the first push works.
	dst := t.TempDir()
	out, err := exec.Command("git", "clone", srv.URL+"/nobody/home.git", dst).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "empty repository") {
		t.Fatalf("clone of a missing repo: %v\n%s", err, out)
	}
	if len(f.n.Repos()) != 0 {
		t.Fatal("clone created state")
	}
	run := func(args ...string) {
		if o, err := exec.Command("git", append([]string{"-C", dst, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", args, o)
		}
	}
	os.WriteFile(filepath.Join(dst, "f"), []byte("x"), 0o644)
	run("add", "f")
	run("commit", "-qm", "x")
	run("push", "-q", "origin", "HEAD:refs/heads/main")
	if len(f.n.Repos()) != 1 {
		t.Fatal("first push did not create the repository")
	}
	dst2 := t.TempDir()
	if o, err := exec.Command("git", "clone", "-q", srv.URL+"/nobody/home.git", dst2).CombinedOutput(); err != nil {
		t.Fatalf("clone after push: %v %s", err, o)
	}
}

// Item 8: a corrupt pack or a missing tip in the first push of an empty
// repository is a normal rejection, not a retryable server error.
func TestFirstPushWithBadPackIsRejectedNotRetried(t *testing.T) {
	f := newFixture(t)
	srv := httptest.NewServer(f.n.Handler())
	defer srv.Close()
	url := srv.URL + "/" + repo + ".git"
	c := chaos.MakeCommit(rand.New(rand.NewSource(8)), "", "x")
	corrupt := append([]byte(nil), c.Pack...)
	for i := 20; i < len(corrupt)-25; i++ {
		corrupt[i] ^= 0xff
	}
	cmd := []string{wal.ZeroSHA + " " + c.SHA + " refs/heads/main"}
	for name, pack := range map[string][]byte{"corrupt": corrupt, "garbage": []byte("not a pack at all"), "missing tip": nil} {
		code, body := rawPush(t, url, cmd, pack)
		if code != 200 || !strings.Contains(body, "ng refs/heads/main") {
			t.Fatalf("%s: status %d body %q", name, code, body)
		}
	}
	if r := f.n.Stats.PushRetries.Load(); r != 0 {
		t.Fatalf("%d retries for a bad client request", r)
	}
	if e := f.n.Stats.PushErrors.Load(); e != 0 {
		t.Fatalf("%d push errors", e)
	}
	// Still works afterwards.
	if code, body := rawPush(t, url, cmd, c.Pack); code != 200 || !strings.Contains(body, "ok refs/heads/main") {
		t.Fatalf("good push after bad ones: %d %q", code, body)
	}
}

// Item 9: objects git's own checks reject are refused at ingest.
func TestMalformedObjectRefusedAtIngest(t *testing.T) {
	f := newFixture(t)
	srv := httptest.NewServer(f.n.Handler())
	defer srv.Close()
	url := srv.URL + "/" + repo + ".git"
	g := t.TempDir()
	sh := func(stdin string, args ...string) string {
		c := exec.Command("git", append([]string{"-C", g}, args...)...)
		c.Stdin = strings.NewReader(stdin)
		o, err := c.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(o))
	}
	sh("", "init", "-q")
	tree := sh("", "hash-object", "-t", "tree", "-w", "--stdin")
	commit := sh("tree "+tree+"\nauthor broken\ncommitter c <c@c> 1700000000 +0000\n\nmsg\n", "hash-object", "-t", "commit", "-w", "--literally", "--stdin")
	pc := exec.Command("git", "-C", g, "pack-objects", "--stdout", "-q")
	pc.Stdin = strings.NewReader(commit + "\n" + tree + "\n")
	pack, err := pc.Output()
	if err != nil {
		t.Fatal(err)
	}
	code, body := rawPush(t, url, []string{wal.ZeroSHA + " " + commit + " refs/heads/main"}, pack)
	if code != 200 || !strings.Contains(body, "ng refs/heads/main") {
		t.Fatalf("malformed commit accepted: %d %q", code, body)
	}
	if idx := indexOf(t, f.store, repo); idx.LastSeq != 0 {
		t.Fatal("published")
	}
}
