package gateway

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
)

type staticNodes []scheduler.NodeInfo

func (s staticNodes) Healthy() []scheduler.NodeInfo { return s }

// backend is a fake storage node that records what it receives.
type backend struct {
	srv    *httptest.Server
	hits   atomic.Int64
	mu     sync.Mutex
	sums   [][sha256.Size]byte
	lens   []int64
	auths  []string
	status int
	delay  time.Duration
	block  chan struct{}
}

func newBackend(t *testing.T, status int) *backend {
	b := &backend{status: status}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.sums = append(b.sums, sha256.Sum256(body))
		b.lens = append(b.lens, int64(len(body)))
		b.auths = append(b.auths, r.Header.Get("Authorization"))
		b.mu.Unlock()
		if b.block != nil {
			<-b.block
		}
		if b.delay > 0 {
			select {
			case <-time.After(b.delay):
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(b.status)
		io.WriteString(w, "from backend")
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func gw(t *testing.T, bs ...*backend) (*Gateway, *httptest.Server) {
	var ns staticNodes
	for i, b := range bs {
		ns = append(ns, scheduler.NodeInfo{Name: string(rune('a' + i)), HTTPAddr: b.srv.URL, Healthy: true})
	}
	g := New(ns, testkit.Quiet)
	g.Limits.SpoolDir = t.TempDir()
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return g, srv
}

// repoRanking returns a repo name whose preferred node is first ("a", the
// first backend passed to gw).
func repoRankedFirst(t *testing.T, first string, names ...string) string {
	t.Helper()
	for i := 0; i < 200; i++ {
		repo := "o/r" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		if scheduler.Rank(repo, names)[0] == first {
			return repo
		}
	}
	t.Fatal("no repo found")
	return ""
}

func post(t *testing.T, url string, body io.Reader, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, body)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestBodyTooLargeIs413(t *testing.T) {
	b := newBackend(t, 200)
	g, srv := gw(t, b)
	g.Limits.MaxBodyBytes = 1000
	// Known length above the limit: refused before reading.
	if r := post(t, srv.URL+"/o/r.git/git-receive-pack", bytes.NewReader(make([]byte, 5000))); r.StatusCode != 413 {
		t.Fatalf("content-length: got %d", r.StatusCode)
	}
	// Unknown length (chunked) above the limit: refused while reading.
	if r := post(t, srv.URL+"/o/r.git/git-receive-pack", io.MultiReader(bytes.NewReader(make([]byte, 5000)))); r.StatusCode != 413 {
		t.Fatalf("chunked: got %d", r.StatusCode)
	}
	// Under the limit passes.
	if r := post(t, srv.URL+"/o/r.git/git-receive-pack", bytes.NewReader(make([]byte, 900))); r.StatusCode != 200 {
		t.Fatalf("small: got %d", r.StatusCode)
	}
	if b.hits.Load() != 1 {
		t.Fatalf("oversized bodies must never reach a node, hits=%d", b.hits.Load())
	}
}

func TestGetIsNotBuffered(t *testing.T) {
	b := newBackend(t, 200)
	g, srv := gw(t, b)
	g.Limits.MaxBodyBytes = 1 // a GET must not be subject to body handling at all
	resp, err := http.Get(srv.URL + "/o/r.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || b.lens[0] != 0 {
		t.Fatalf("status %d len %d", resp.StatusCode, b.lens[0])
	}
	if es, _ := os.ReadDir(g.Limits.SpoolDir); len(es) != 0 {
		t.Fatal("GET must not spool")
	}
}

func TestOverloadIs503WithRetryAfter(t *testing.T) {
	b := newBackend(t, 200)
	b.block = make(chan struct{})
	g, srv := gw(t, b)
	g.Limits.MaxInflight = 2
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp, err := http.Get(srv.URL + "/o/r.git/info/refs?service=git-upload-pack"); err == nil {
				resp.Body.Close()
			}
		}()
	}
	for i := 0; b.hits.Load() < 2 && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	resp, err := http.Get(srv.URL + "/o/r.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("got %d retry-after=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	// healthz is exempt from the cap.
	if h, err := http.Get(srv.URL + "/healthz"); err != nil || h.StatusCode != 200 {
		t.Fatal("healthz must bypass the cap")
	}
	close(b.block)
	wg.Wait()
	for i := 0; g.inflight.Load() != 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	resp, _ = http.Get(srv.URL + "/o/r.git/info/refs?service=git-upload-pack")
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("slot must be released, got %d", resp.StatusCode)
	}
}

func TestFailoverReplaysLargeBodyIdentically(t *testing.T) {
	bad := newBackend(t, 503)
	good := newBackend(t, 200)
	g, srv := gw(t, bad, good)
	g.Limits.SpoolMemBytes = 1024 // force the temp file path
	payload := make([]byte, 300_000)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	// Whichever node ranks first, exactly one is bad: both attempts must
	// have seen the same bytes and the client sees success.
	repo := repoRankedFirst(t, "a", "a", "b") // the failing node is tried first
	resp := post(t, srv.URL+"/"+repo+".git/git-receive-pack", io.MultiReader(bytes.NewReader(payload)))
	if resp.StatusCode != 200 {
		t.Fatalf("got %d", resp.StatusCode)
	}
	want := sha256.Sum256(payload)
	if bad.hits.Load() != 1 || good.hits.Load() != 1 || good.sums[0] != want || good.lens[0] != int64(len(payload)) {
		t.Fatalf("good node got wrong body: hits=%d len=%v", good.hits.Load(), good.lens)
	}
	for _, s := range bad.sums {
		if s != want {
			t.Fatal("failed attempt saw a different body")
		}
	}
	if es, _ := os.ReadDir(g.Limits.SpoolDir); len(es) != 0 {
		t.Fatalf("spool files leaked: %d", len(es))
	}
}

func TestSmallBodyStaysInMemory(t *testing.T) {
	b := newBackend(t, 200)
	g, srv := gw(t, b)
	// Count temp files during the request via a blocking backend.
	b.block = make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Post(srv.URL+"/o/r.git/git-upload-pack", "application/x-git-upload-pack-request", strings.NewReader("0000"))
		if err == nil {
			resp.Body.Close()
		}
	}()
	for i := 0; b.hits.Load() < 1 && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if es, _ := os.ReadDir(g.Limits.SpoolDir); len(es) != 0 {
		t.Fatal("small bodies must not touch disk")
	}
	close(b.block)
	<-done
}

func TestUpstreamTimeoutFailsOver(t *testing.T) {
	slow := newBackend(t, 200)
	slow.delay = 5 * time.Second
	fast := newBackend(t, 200)
	g, srv := gw(t, slow, fast)
	g.Limits.UpstreamTimeout = 150 * time.Millisecond
	start := time.Now()
	repo := repoRankedFirst(t, "a", "a", "b") // the slow node is tried first
	resp, err := http.Get(srv.URL + "/" + repo + ".git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || slow.hits.Load() != 1 || fast.hits.Load() != 1 {
		t.Fatalf("status %d slow=%d fast=%d", resp.StatusCode, slow.hits.Load(), fast.hits.Load())
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("upstream timeout not applied")
	}
}

func TestAuthEnforcedAndPassedThrough(t *testing.T) {
	b := newBackend(t, 200)
	g, srv := gw(t, b)
	toks, _ := auth.Parse("reader-token-123456:read,writer-token-12345:write,admin-token-123456:admin")
	g.Auth = auth.New(toks, auth.Options{})
	get := func(path, tok string) int {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	fetch := "/o/r.git/info/refs?service=git-upload-pack"
	push := "/o/r.git/info/refs?service=git-receive-pack"
	if got := get(fetch, ""); got != 401 {
		t.Fatalf("no creds: %d", got)
	}
	if got := get(push, "reader-token-123456"); got != 403 {
		t.Fatalf("read token push: %d", got)
	}
	if got := get("/gateway/status", "writer-token-12345"); got != 403 {
		t.Fatalf("status needs admin: %d", got)
	}
	if got := get("/gateway/status", "admin-token-123456"); got != 200 {
		t.Fatalf("status admin: %d", got)
	}
	if got := get("/healthz", ""); got != 200 {
		t.Fatalf("healthz: %d", got)
	}
	if b.hits.Load() != 0 {
		t.Fatalf("refused requests reached a node: %d", b.hits.Load())
	}
	if got := get(fetch, "reader-token-123456"); got != 200 {
		t.Fatalf("read token fetch: %d", got)
	}
	if b.auths[0] != "Bearer reader-token-123456" {
		t.Fatalf("Authorization not passed through: %q", b.auths[0])
	}
}

func TestAuthorizationDroppedWhenAuthOff(t *testing.T) {
	b := newBackend(t, 200)
	_, srv := gw(t, b)
	req, _ := http.NewRequest("GET", srv.URL+"/o/r.git/info/refs?service=git-upload-pack", nil)
	req.Header.Set("Authorization", "Bearer client-secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(b.auths) != 1 || b.auths[0] != "" {
		t.Fatalf("status %d, node saw Authorization %q", resp.StatusCode, b.auths)
	}
}

func TestReservedPathsNeverReachNodes(t *testing.T) {
	b := newBackend(t, 200)
	g, srv := gw(t, b)
	toks, _ := auth.Parse("reader-token-123456:read,admin-token-123456:admin")
	g.Auth = auth.New(toks, auth.Options{})
	for _, p := range []string{"/api/rebuild/n1/x.git/y", "/admin/repos/foo.git/index", "/api/fault/x.git/kill"} {
		req, _ := http.NewRequest("POST", srv.URL+p, nil)
		req.Header.Set("Authorization", "Bearer reader-token-123456")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 403 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if b.hits.Load() != 0 {
		t.Fatalf("reached a node: %d", b.hits.Load())
	}
}

func TestSweepSpool(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "halyard-spool-old")
	fresh := filepath.Join(dir, "halyard-spool-fresh")
	other := filepath.Join(dir, "unrelated")
	for _, f := range []string{old, fresh, other} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-3 * time.Hour)
	os.Chtimes(old, past, past)
	os.Chtimes(other, past, past)
	if n := SweepSpool(dir, time.Hour); n != 1 {
		t.Fatalf("removed %d", n)
	}
	for f, want := range map[string]bool{old: false, fresh: true, other: true} {
		_, err := os.Stat(f)
		if (err == nil) != want {
			t.Errorf("%s exists=%v want %v", filepath.Base(f), err == nil, want)
		}
	}
}

func TestSweepRunsOnFirstRequest(t *testing.T) {
	b := newBackend(t, 200)
	g, srv := gw(t, b)
	dir := t.TempDir()
	g.Limits.SpoolDir = dir
	stale := filepath.Join(dir, "halyard-spool-stale")
	os.WriteFile(stale, []byte("x"), 0o600)
	past := time.Now().Add(-48 * time.Hour)
	os.Chtimes(stale, past, past)
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("stale spool file survived the first request")
	}
}

func TestDefaultBodyLimitMatchesNode(t *testing.T) {
	if got := DefaultLimits().MaxBodyBytes; got != 1<<30 {
		t.Fatalf("gateway default %d must equal the node push limit (1 GiB)", got)
	}
}
