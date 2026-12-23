// Package compat is the Git client compatibility matrix. Every test drives a
// real `git` client against in-process nodes, directly and through the
// gateway; a few also run against a plain `git http-backend` baseline so that
// the expectations in the tests are known to match upstream Git behaviour.
package compat

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/gateway"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
)

// target is one way of reaching a repository: directly on a node, through the
// gateway, or (baseline) a plain git http-backend.
type target struct {
	name    string
	cluster *testkit.Cluster // nil for the baseline
	base    string
	alt     string // a second entry point (another node), else same as base
}

func (tg *target) URL(repo string) string { return tg.base + "/" + repo + ".git" }
func (tg *target) Alt(repo string) string { return tg.alt + "/" + repo + ".git" }
func (tg *target) baseline() bool         { return tg.cluster == nil }

func newGateway(t *testing.T, c *testkit.Cluster) *httptest.Server {
	reg := scheduler.NewRegistry(time.Hour)
	for name, s := range c.Srv {
		reg.Heartbeat(scheduler.NodeInfo{Name: name, HTTPAddr: s.URL})
	}
	gw := httptest.NewServer(gateway.New(reg, testkit.Quiet))
	t.Cleanup(gw.Close)
	return gw
}

func newBaseline(t *testing.T) *target {
	root := t.TempDir()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("no git")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend not installed")
	}
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Create bare repos on first touch, the way the nodes do.
		if repo, _, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), ".git/"); ok {
			dir := filepath.Join(root, repo+".git")
			if _, err := os.Stat(dir); err != nil {
				for _, a := range [][]string{{"init", "--bare", "-q", "--initial-branch=main", dir}, {"-C", dir, "config", "http.receivepack", "true"},
					{"-C", dir, "config", "uploadpack.allowFilter", "true"}, {"-C", dir, "config", "receive.advertisePushOptions", "true"}} {
					exec.Command("git", a...).Run()
				}
			}
		}
		h.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &target{name: "baseline", base: srv.URL, alt: srv.URL}
}

func newTarget(t *testing.T, kind string, tune func(*node.Config)) *target {
	switch kind {
	case "baseline":
		return newBaseline(t)
	case "node":
		c := testkit.NewClusterTuned(t, storage.NewMemory(), tune, "n1", "n2")
		return &target{name: kind, cluster: c, base: c.Srv["n1"].URL, alt: c.Srv["n2"].URL}
	case "gateway":
		c := testkit.NewClusterTuned(t, storage.NewMemory(), tune, "n1", "n2")
		gw := newGateway(t, c)
		return &target{name: kind, cluster: c, base: gw.URL, alt: gw.URL}
	}
	panic(kind)
}

// each runs fn against a fresh cluster for the node and gateway targets.
func each(t *testing.T, fn func(t *testing.T, tg *target)) {
	t.Helper()
	eachTuned(t, nil, fn)
}

func eachTuned(t *testing.T, tune func(*node.Config), fn func(t *testing.T, tg *target)) {
	t.Helper()
	for _, k := range []string{"node", "gateway"} {
		t.Run(k, func(t *testing.T) { fn(t, newTarget(t, k, tune)) })
	}
}

// eachWithBaseline also runs the same body against plain git http-backend.
func eachWithBaseline(t *testing.T, fn func(t *testing.T, tg *target)) {
	t.Helper()
	for _, k := range []string{"node", "gateway", "baseline"} {
		t.Run(k, func(t *testing.T) { fn(t, newTarget(t, k, nil)) })
	}
}

var gitEnv = []string{"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
	"GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "LC_ALL=C"}

// run executes git in dir with extra environment and returns combined output.
func run(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), gitEnv...), env...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func must(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := run(t, dir, nil, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, tail(out))
	}
	return out
}

func mustEnv(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	out, err := run(t, dir, env, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, tail(out))
	}
	return out
}

func tail(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) > 25 {
		lines = lines[len(lines)-25:]
	}
	for i, l := range lines {
		if len(l) > 200 {
			lines[i] = l[:200] + "..."
		}
	}
	return strings.Join(lines, "\n")
}

// newRepo creates a working repository on branch main whose origin is url.
func newRepo(t *testing.T, url string) string {
	dir := t.TempDir()
	must(t, dir, "init", "-q", "-b", "main")
	must(t, dir, "remote", "add", "origin", url)
	return dir
}

func commit(t *testing.T, dir, file, content string) string {
	t.Helper()
	p := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	must(t, dir, "add", "-A")
	must(t, dir, "commit", "-qm", "add "+file)
	return must(t, dir, "rev-parse", "HEAD")
}

// seeded creates a repo with n linear commits pushed to main.
func seeded(t *testing.T, url string, n int) string {
	dir := newRepo(t, url)
	for i := 0; i < n; i++ {
		commit(t, dir, fmt.Sprintf("f%d.txt", i), fmt.Sprintf("content %d\n", i))
	}
	must(t, dir, "push", "-q", "origin", "main")
	return dir
}

func clone(t *testing.T, url string, args ...string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "c")
	must(t, t.TempDir(), append(append([]string{"clone", "-q"}, args...), url, dst)...)
	return dst
}

func rev(t *testing.T, dir, r string) string { return must(t, dir, "rev-parse", r) }

// writeRandom writes n random bytes to path without holding them in memory.
func writeRandom(t *testing.T, path string, n int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := io.CopyN(f, rand.Reader, n); err != nil {
		t.Fatal(err)
	}
}

// protoOf reports the protocol version a client actually spoke, from
// GIT_TRACE_PACKET output of a fetch-side command.
func protoOf(trace string) int {
	switch {
	case strings.Contains(trace, "< version 2"):
		return 2
	case strings.Contains(trace, "< version 1"):
		return 1
	case strings.Contains(trace, "multi_ack") || strings.Contains(trace, "symref=HEAD"):
		return 0
	}
	return -1
}

var traceEnv = []string{"GIT_TRACE_PACKET=1"}

// peak samples process memory while fn runs. It reports the peak Go heap in
// use (the node, gateway and test process share one address space) and the
// peak resident set of the whole test process. Child git processes are not
// included.
type peak struct{ heap, rss uint64 }

func measure(fn func()) (p peak, d time.Duration) {
	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	sample := func() {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		if ms.HeapInuse > p.heap {
			p.heap = ms.HeapInuse
		}
		if r := rssBytes(); r > p.rss {
			p.rss = r
		}
	}
	go func() {
		defer wg.Done()
		for !stop.Load() {
			sample()
			time.Sleep(10 * time.Millisecond)
		}
	}()
	runtime.GC()
	start := time.Now()
	fn()
	d = time.Since(start)
	stop.Store(true)
	wg.Wait()
	sample()
	return
}

func rssBytes() uint64 {
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	var size, res uint64
	fmt.Sscanf(string(b), "%d %d", &size, &res)
	return res * uint64(os.Getpagesize())
}

func mb(b uint64) string { return fmt.Sprintf("%.0f MB", float64(b)/(1<<20)) }

// httpDo is a tiny raw HTTP helper for requests git itself would not send.
func httpDo(t *testing.T, method, url string, hdr map[string]string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func execCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitEnv...)
	return cmd
}

func writeRandomAt(t *testing.T, f *os.File, buf []byte, off int64) {
	t.Helper()
	rand.Read(buf)
	if _, err := f.WriteAt(buf, off); err != nil {
		t.Fatal(err)
	}
}
