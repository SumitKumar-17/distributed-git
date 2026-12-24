// Package security tests authentication, authorization and request limits
// with real git clients, directly against nodes and through the gateway.
package security

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/coordinator"
	"github.com/SumitKumar-17/distributed-git/internal/gateway"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	. "github.com/SumitKumar-17/distributed-git/internal/testkit"
)

// Public example values for tests only.
const (
	tokRead   = "test-read-token-0001"
	tokWrite  = "test-write-token-002"
	tokAdmin  = "test-admin-token-003"
	tokAcme   = "test-acme-token-0004"
	tokAcmeRO = "test-acme-ro-token-05"
	tokMetric = "test-metrics-token-06"
	tokSvc    = "test-service-token-07"
)

func policy(t *testing.T, o auth.Options) *auth.Policy {
	toks, err := auth.Parse(strings.Join([]string{
		tokRead + ":read", tokWrite + ":write", tokAdmin + ":admin",
		tokAcme + ":write:acme/", tokAcmeRO + ":read:acme",
	}, ","))
	if err != nil {
		t.Fatal(err)
	}
	return auth.New(toks, o)
}

type env struct {
	nodes  map[string]*node.Node
	srv    map[string]*httptest.Server
	gw     *httptest.Server
	reg    *scheduler.Registry
	policy *auth.Policy
}

// newEnv starts three nodes and a gateway, all enforcing p.
func newEnv(t *testing.T, p *auth.Policy, tune func(*node.Config)) *env {
	t.Helper()
	st := storage.NewMemory()
	e := &env{nodes: map[string]*node.Node{}, srv: map[string]*httptest.Server{}, reg: scheduler.NewRegistry(time.Hour), policy: p}
	for _, name := range []string{"n1", "n2", "n3"} {
		cfg := node.Config{Name: name, Store: st, DataDir: t.TempDir(), Log: Quiet}
		if tune != nil {
			tune(&cfg)
		}
		n, err := node.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s := httptest.NewServer(n.HandlerWith(p))
		t.Cleanup(s.Close)
		e.nodes[name], e.srv[name] = n, s
		e.reg.Heartbeat(scheduler.NodeInfo{Name: name, HTTPAddr: s.URL})
	}
	g := gateway.New(e.reg, Quiet)
	g.Auth = p
	g.Limits.SpoolDir = t.TempDir()
	e.gw = httptest.NewServer(g)
	t.Cleanup(e.gw.Close)
	return e
}

// withCreds returns base with user info "x:token" (empty token: none).
func withCreds(t *testing.T, base, tok string) string {
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		u.User = url.UserPassword("x", tok)
	}
	return u.String()
}

type target struct {
	name string
	base func(e *env) string
}

var targets = []target{
	{"direct", func(e *env) string { return e.srv["n1"].URL }},
	{"gateway", func(e *env) string { return e.gw.URL }},
}

func seed(t *testing.T, base, repo, tok string) string {
	t.Helper()
	w := t.TempDir()
	MustGit(t, w, "init", "-q", "-b", "main")
	Commit(t, w, "a.txt", "1")
	MustGit(t, w, "remote", "add", "origin", withCreds(t, base, tok)+"/"+repo+".git")
	MustGit(t, w, "push", "-q", "origin", "main")
	return w
}

func TestGitClientsAuth(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			e := newEnv(t, policy(t, auth.Options{}), nil)
			base := tg.base(e)
			repo := "team/app"

			// No credentials: neither clone nor push.
			if out, err := Git(t, t.TempDir(), "clone", "-q", base+"/"+repo+".git", filepath.Join(t.TempDir(), "x")); err == nil {
				t.Fatalf("anonymous clone succeeded: %s", out)
			}
			w := t.TempDir()
			MustGit(t, w, "init", "-q", "-b", "main")
			Commit(t, w, "a.txt", "1")
			MustGit(t, w, "remote", "add", "origin", base+"/"+repo+".git")
			if out, err := Git(t, w, "push", "-q", "origin", "main"); err == nil {
				t.Fatalf("anonymous push succeeded: %s", out)
			}

			// A read token cannot push (403), and nothing was created.
			MustGit(t, w, "remote", "set-url", "origin", withCreds(t, base, tokRead)+"/"+repo+".git")
			out, err := Git(t, w, "push", "-q", "origin", "main")
			if err == nil || !strings.Contains(out, "403") {
				t.Fatalf("read token push: err=%v out=%s", err, out)
			}

			// A wrong token is rejected.
			MustGit(t, w, "remote", "set-url", "origin", withCreds(t, base, "wrong-token-value-xyz")+"/"+repo+".git")
			if _, err := Git(t, w, "push", "-q", "origin", "main"); err == nil {
				t.Fatal("wrong token push succeeded")
			}

			// A write token pushes (HTTP Basic from the URL).
			MustGit(t, w, "remote", "set-url", "origin", withCreds(t, base, tokWrite)+"/"+repo+".git")
			MustGit(t, w, "push", "-q", "origin", "main")
			head := MustGit(t, w, "rev-parse", "HEAD")

			// Read token clones; write and admin implies read.
			for _, tok := range []string{tokRead, tokWrite, tokAdmin} {
				dst := filepath.Join(t.TempDir(), "c")
				MustGit(t, t.TempDir(), "clone", "-q", withCreds(t, base, tok)+"/"+repo+".git", dst)
				if got := MustGit(t, dst, "rev-parse", "HEAD"); got != head {
					t.Fatalf("clone with %s: head %s want %s", tok, got, head)
				}
			}

			// Bearer header (what an API client or extraHeader sends).
			dst := filepath.Join(t.TempDir(), "b")
			MustGit(t, t.TempDir(), "-c", "http.extraHeader=Authorization: Bearer "+tokRead, "clone", "-q", base+"/"+repo+".git", dst)
			Commit(t, dst, "b.txt", "2")
			if out, err := Git(t, dst, "-c", "http.extraHeader=Authorization: Bearer "+tokRead, "push", "-q", "origin", "main"); err == nil {
				t.Fatalf("bearer read token push succeeded: %s", out)
			}
			MustGit(t, dst, "-c", "http.extraHeader=Authorization: Bearer "+tokWrite, "push", "-q", "origin", "main")

			// Protocol v2 fetch also needs credentials.
			if _, err := Git(t, t.TempDir(), "-c", "protocol.version=2", "ls-remote", base+"/"+repo+".git"); err == nil {
				t.Fatal("anonymous ls-remote v2 succeeded")
			}
			MustGit(t, t.TempDir(), "-c", "protocol.version=2", "ls-remote", withCreds(t, base, tokRead)+"/"+repo+".git")
		})
	}
}

func TestPrefixScopedTokens(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			e := newEnv(t, policy(t, auth.Options{}), nil)
			base := tg.base(e)
			// Admin (unscoped) seeds one repo inside and one outside the prefix.
			seed(t, base, "acme/web", tokAdmin)
			seed(t, base, "other/web", tokAdmin)

			// The scoped write token can clone and push inside its prefix.
			w := filepath.Join(t.TempDir(), "w")
			MustGit(t, t.TempDir(), "clone", "-q", withCreds(t, base, tokAcme)+"/acme/web.git", w)
			Commit(t, w, "n.txt", "n")
			MustGit(t, w, "push", "-q", "origin", "main")

			// But not outside it: read and write both refused.
			if out, err := Git(t, t.TempDir(), "clone", "-q", withCreds(t, base, tokAcme)+"/other/web.git", filepath.Join(t.TempDir(), "o")); err == nil || !strings.Contains(out, "403") {
				t.Fatalf("scoped clone outside prefix: err=%v out=%s", err, out)
			}
			MustGit(t, w, "remote", "set-url", "origin", withCreds(t, base, tokAcme)+"/other/web.git")
			if out, err := Git(t, w, "push", "-q", "origin", "main"); err == nil || !strings.Contains(out, "403") {
				t.Fatalf("scoped push outside prefix: err=%v out=%s", err, out)
			}
			// A sibling that merely shares the string prefix is outside it.
			seed(t, base, "acmecorp/web", tokAdmin)
			if _, err := Git(t, t.TempDir(), "ls-remote", withCreds(t, base, tokAcmeRO)+"/acmecorp/web.git"); err == nil {
				t.Fatal("prefix acme matched acmecorp")
			}
			// Read-only scoped token reads inside, cannot push.
			MustGit(t, t.TempDir(), "ls-remote", withCreds(t, base, tokAcmeRO)+"/acme/web.git")
			MustGit(t, w, "remote", "set-url", "origin", withCreds(t, base, tokAcmeRO)+"/acme/web.git")
			Commit(t, w, "m.txt", "m")
			if _, err := Git(t, w, "push", "-q", "origin", "main"); err == nil {
				t.Fatal("scoped read token pushed")
			}
		})
	}
}

func do(t *testing.T, method, u, tok string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, u, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestAdminEndpointsGated(t *testing.T) {
	e := newEnv(t, policy(t, auth.Options{}), nil)
	n1 := e.srv["n1"].URL
	for _, c := range []struct {
		method, path, tok string
		want              int
	}{
		{"GET", "/admin/status", "", 401},
		{"GET", "/admin/status", tokRead, 403},
		{"GET", "/admin/status", tokWrite, 403},
		{"GET", "/admin/status", tokAcme, 403},
		{"GET", "/admin/status", tokAdmin, 200},
		{"POST", "/admin/fault/kill", tokWrite, 403},
		{"POST", "/admin/fault/gossip", tokAdmin, 409}, // authorized; gossip not enabled in this node
		{"POST", "/admin/fault/bogus", tokAdmin, 400},
		{"POST", "/admin/rebuild/x/y", tokRead, 403},
		{"GET", "/healthz", "", 200},
		{"GET", "/metrics", "", 200},
	} {
		if got, _, _ := do(t, c.method, n1+c.path, c.tok); got != c.want {
			t.Errorf("node %s %s token=%q: got %d want %d", c.method, c.path, c.tok, got, c.want)
		}
	}
	// The unauthorized kill really did nothing.
	if e.nodes["n1"].Disabled() {
		t.Fatal("node was killed by an unauthorized request")
	}
	// Gateway status is an admin surface; healthz is open.
	for _, c := range []struct {
		path, tok string
		want      int
	}{{"/gateway/status", "", 401}, {"/gateway/status", tokRead, 403}, {"/gateway/status", tokAdmin, 200}, {"/healthz", "", 200}} {
		if got, _, _ := do(t, "GET", e.gw.URL+c.path, c.tok); got != c.want {
			t.Errorf("gateway %s token=%q: got %d want %d", c.path, c.tok, got, c.want)
		}
	}
	// Challenge headers: Basic on git paths, Bearer on API paths.
	_, _, h := do(t, "GET", n1+"/org/r.git/info/refs?service=git-upload-pack", "")
	if !strings.HasPrefix(h.Get("WWW-Authenticate"), "Basic") {
		t.Errorf("git 401 must challenge with Basic: %q", h.Get("WWW-Authenticate"))
	}
	// An authorized kill works, then the node refuses git traffic.
	if got, _, _ := do(t, "POST", n1+"/admin/fault/kill", tokAdmin); got != 200 || !e.nodes["n1"].Disabled() {
		t.Fatalf("admin kill: %d", got)
	}
}

func TestMetricsToken(t *testing.T) {
	e := newEnv(t, policy(t, auth.Options{MetricsToken: tokMetric}), nil)
	n1 := e.srv["n1"].URL
	for _, c := range []struct {
		tok  string
		want int
	}{{"", 401}, {tokRead, 401}, {tokMetric, 200}, {tokAdmin, 200}} {
		if got, _, _ := do(t, "GET", n1+"/metrics", c.tok); got != c.want {
			t.Errorf("metrics token=%q: got %d want %d", c.tok, got, c.want)
		}
	}
	if got, _, _ := do(t, "GET", n1+"/healthz", ""); got != 200 {
		t.Errorf("healthz: %d", got)
	}
}

func TestDefaultOpenModeDisablesAdmin(t *testing.T) {
	// No tokens and DGIT_ADMIN_ENABLED unset: git works anonymously (auth
	// disabled) but admin and fault endpoints are not served.
	e := newEnv(t, auth.New(nil, auth.Options{}), nil)
	seed(t, e.gw.URL, "open/repo", "")
	for _, p := range []string{"/admin/status", "/admin/fault/kill"} {
		m := "GET"
		if strings.Contains(p, "fault") {
			m = "POST"
		}
		if got, body, _ := do(t, m, e.srv["n2"].URL+p, ""); got != 403 || !strings.Contains(body, "DGIT_ADMIN_ENABLED") {
			t.Errorf("%s: got %d %q", p, got, body)
		}
		if got, _, _ := do(t, m, e.gw.URL+p, ""); got != 403 && got != 404 {
			t.Errorf("gateway %s: got %d", p, got)
		}
	}
	if got, _, _ := do(t, "GET", e.gw.URL+"/gateway/status", ""); got != 403 {
		t.Errorf("gateway status must be disabled: %d", got)
	}
	// With the explicit opt-in they are served.
	e2 := newEnv(t, auth.New(nil, auth.Options{AdminEnabled: true}), nil)
	if got, _, _ := do(t, "GET", e2.srv["n1"].URL+"/admin/status", ""); got != 200 {
		t.Errorf("admin enabled: %d", got)
	}
}

func TestFailoverThroughGatewayWithCredentials(t *testing.T) {
	e := newEnv(t, policy(t, auth.Options{}), nil)
	repo := "team/failover"
	w := seed(t, e.gw.URL, repo, tokWrite)
	primary := scheduler.Rank(repo, e.reg.Names())[0]
	e.nodes[primary].SetDisabled(true)

	Commit(t, w, "b.txt", "2")
	MustGit(t, w, "push", "-q", "origin", "main") // credentials survive the retry on the next node
	head := MustGit(t, w, "rev-parse", "HEAD")
	dst := filepath.Join(t.TempDir(), "d")
	MustGit(t, t.TempDir(), "clone", "-q", withCreds(t, e.gw.URL, tokRead)+"/"+repo+".git", dst)
	if got := MustGit(t, dst, "rev-parse", "HEAD"); got != head {
		t.Fatalf("got %s want %s", got, head)
	}
}

func TestCoordinatorGating(t *testing.T) {
	e := newEnv(t, policy(t, auth.Options{}), nil)
	// A node holding a repo, so overview has something to report.
	seed(t, e.srv["n1"].URL, "team/ov", tokWrite)

	reg := scheduler.NewRegistry(time.Hour)
	c := coordinator.New(reg, storage.NewMemory())
	c.ServiceToken = tokAdmin
	cs := httptest.NewServer(c.HandlerWith(e.policy))
	t.Cleanup(cs.Close)

	hb := func(tok string) int {
		body, _ := json.Marshal(scheduler.NodeInfo{Name: "n1", HTTPAddr: e.srv["n1"].URL})
		req, _ := http.NewRequest("POST", cs.URL+"/api/heartbeat", bytes.NewReader(body))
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
	if hb("") != 401 || hb(tokWrite) != 403 || hb(tokAdmin) != 200 {
		t.Fatal("heartbeat must need the admin role")
	}
	// Node, peer and placement lists leak internal addresses: admin only.
	for _, p := range []string{"/api/nodes", "/api/peers", "/api/placement?repo=x"} {
		if got, _, _ := do(t, "GET", cs.URL+p, ""); got != 401 {
			t.Errorf("%s anonymous: %d", p, got)
		}
		if got, _, _ := do(t, "GET", cs.URL+p, tokWrite); got != 403 {
			t.Errorf("%s write token: %d", p, got)
		}
		if got, _, _ := do(t, "GET", cs.URL+p, tokAdmin); got != 200 {
			t.Errorf("%s admin token: %d", p, got)
		}
	}
	// A registry-poll with the service token keeps the gateway working.
	t.Setenv(auth.EnvServiceToken, tokAdmin)
	src := &gateway.CoordinatorSource{URL: cs.URL}
	ctx, cancel := context.WithCancel(context.Background())
	go src.Run(ctx, 50*time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for len(src.Healthy()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if len(src.Healthy()) == 0 {
		t.Error("gateway node source cannot read the node list with the service token")
	}
	// Reserved prefixes win over a ".git/" later in the path.
	for _, p := range []string{"/api/rebuild/n1/x.git/y", "/api/fault/x.git/kill", "/admin/repos/foo.git/index"} {
		if got, _, _ := do(t, "POST", cs.URL+p, tokRead); got != 403 {
			t.Errorf("%s read token: %d", p, got)
		}
		if got, _, _ := do(t, "POST", cs.URL+p, ""); got != 401 {
			t.Errorf("%s anonymous: %d", p, got)
		}
	}
	if code, _, hdr := do(t, "GET", cs.URL+"/api/nodes", tokAdmin); code != 200 || hdr.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("CORS header present: %v", hdr)
	}
	if got, _, _ := do(t, "GET", cs.URL+"/healthz", ""); got != 200 {
		t.Errorf("healthz: %d", got)
	}
	for _, p := range []string{"/api/overview"} {
		if got, _, _ := do(t, "GET", cs.URL+p, ""); got != 401 {
			t.Errorf("%s anonymous: %d", p, got)
		}
		if got, _, _ := do(t, "GET", cs.URL+p, tokRead); got != 403 {
			t.Errorf("%s read token: %d", p, got)
		}
	}
	// Overview with the admin token: the coordinator reaches the (protected)
	// node with its service token and reports it as reachable.
	code, body, _ := do(t, "GET", cs.URL+"/api/overview", tokAdmin)
	if code != 200 || !strings.Contains(body, `"reachable":true`) {
		t.Fatalf("overview: %d %s", code, body)
	}
	// Fault proxy: gated at the coordinator, and credentials reach the node.
	if got, _, _ := do(t, "POST", cs.URL+"/api/fault/n1/kill", tokWrite); got != 403 {
		t.Errorf("fault with write token: %d", got)
	}
	if e.nodes["n1"].Disabled() {
		t.Fatal("killed without permission")
	}
	if got, _, _ := do(t, "POST", cs.URL+"/api/fault/n1/kill", tokAdmin); got != 200 || !e.nodes["n1"].Disabled() {
		t.Errorf("fault with admin token: %d", got)
	}
	if got, _, _ := do(t, "POST", cs.URL+"/api/fault/n1/restart", tokAdmin); got != 200 || e.nodes["n1"].Disabled() {
		t.Errorf("restart: %d", got)
	}
	// Without a service token the caller's own credentials are forwarded.
	c.ServiceToken = ""
	if got, _, _ := do(t, "POST", cs.URL+"/api/fault/n1/restart", tokAdmin); got != 200 {
		t.Errorf("forwarded credentials: %d", got)
	}
}

func gz(t *testing.T, n int) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write(make([]byte, n))
	w.Close()
	return b.Bytes()
}

func TestGzipBombRejected(t *testing.T) {
	// A tiny compressed body that expands far past the limits must get 413,
	// not be inflated into memory.
	e := newEnv(t, auth.Open(), func(c *node.Config) { c.MaxPushBytes = 1 << 20 })
	n := e.srv["n1"].URL
	bomb := gz(t, 70<<20)
	if len(bomb) > 1<<20 {
		t.Fatalf("test bomb too big: %d", len(bomb))
	}
	for _, c := range []struct{ path, name string }{
		{"/org/r.git/git-upload-pack", "upload-pack"},
		{"/org/r.git/git-receive-pack", "receive-pack"},
	} {
		req, _ := http.NewRequest("POST", n+c.path, bytes.NewReader(bomb))
		req.Header.Set("Content-Encoding", "gzip")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 413 && resp.StatusCode != 400 {
			t.Errorf("%s: got %d, want 413 (or 400 for non-pkt-line data)", c.name, resp.StatusCode)
		}
	}
}

func TestGatewayBodyLimitWithRealPush(t *testing.T) {
	e := newEnv(t, policy(t, auth.Options{}), nil)
	e.gw.Config.Handler.(*gateway.Gateway).Limits.MaxBodyBytes = 64 << 10
	w := t.TempDir()
	MustGit(t, w, "init", "-q", "-b", "main")
	// Incompressible content larger than the limit.
	big := make([]byte, 400<<10)
	for i := range big {
		big[i] = byte((i*2654435761)>>13 ^ i>>3)
	}
	Commit(t, w, "small.txt", "x")
	MustGit(t, w, "remote", "add", "origin", withCreds(t, e.gw.URL, tokWrite)+"/team/big.git")
	MustGit(t, w, "push", "-q", "origin", "main") // small push passes
	if err := writeFile(w+"/big.bin", big); err != nil {
		t.Fatal(err)
	}
	MustGit(t, w, "add", ".")
	MustGit(t, w, "commit", "-qm", "big")
	out, err := Git(t, w, "-c", "http.postBuffer=1048576", "push", "origin", "main")
	if err == nil || !strings.Contains(out, "413") {
		t.Fatalf("oversized push through the gateway: err=%v out=%s", err, out)
	}
	// Direct to a node there is no such limit, and the repo is unharmed.
	MustGit(t, w, "remote", "set-url", "origin", withCreds(t, e.srv["n1"].URL, tokWrite)+"/team/big.git")
	MustGit(t, w, "push", "-q", "origin", "main")
}
