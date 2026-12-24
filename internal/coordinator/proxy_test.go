package coordinator

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

type seen struct {
	mu    sync.Mutex
	paths []string // RequestURI
	auth  []string
}

func recordingNode(t *testing.T) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.RequestURI)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.mu.Unlock()
		w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

func newCoord(t *testing.T, nodeURL string) *Coordinator {
	c := New(scheduler.NewRegistry(time.Hour), storage.NewMemory())
	c.Reg.Heartbeat(scheduler.NodeInfo{Name: "n1", HTTPAddr: nodeURL})
	return c
}

func TestProxyEscapesPathAndQuery(t *testing.T) {
	srv, s := recordingNode(t)
	c := newCoord(t, srv.URL)
	h := c.Handler()
	for _, repo := range []string{"a%3Fb=1", "a%23frag", "a%25zz/b"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/rebuild/n1/"+repo, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d", repo, rec.Code)
		}
	}
	want := []string{"/admin/rebuild/a%3Fb=1", "/admin/rebuild/a%23frag", "/admin/rebuild/a%25zz/b"}
	for i, w := range want {
		if s.paths[i] != w {
			t.Errorf("got %q want %q", s.paths[i], w)
		}
	}
	// Dot segments are refused, not forwarded.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/rebuild/n1/a/%2e%2e/b", nil))
	if rec.Code != 400 || len(s.paths) != 3 {
		t.Errorf("dot segment: %d, forwarded %d", rec.Code, len(s.paths))
	}
}

func TestNoCORSHeaders(t *testing.T) {
	srv, _ := recordingNode(t)
	c := newCoord(t, srv.URL)
	h := c.Handler()
	for _, rq := range []*http.Request{
		httptest.NewRequest("GET", "/api/nodes", nil),
		httptest.NewRequest("POST", "/api/fault/n1/kill", nil),
		httptest.NewRequest("POST", "/api/rebuild/n1/x", nil),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, rq)
		if v := rec.Header().Get("Access-Control-Allow-Origin"); v != "" {
			t.Errorf("%s: unexpected CORS header %q", rq.URL.Path, v)
		}
	}
}

func TestCredentialForwarding(t *testing.T) {
	srv, s := recordingNode(t)
	c := newCoord(t, srv.URL)
	toks, _ := auth.Parse("admin-token-0000001:admin")

	post := func(h http.Handler, node string) {
		rq := httptest.NewRequest("POST", "/api/fault/"+node+"/kill", nil)
		rq.Header.Set("Authorization", "Bearer admin-token-0000001")
		h.ServeHTTP(httptest.NewRecorder(), rq)
	}
	// Auth on, no service token: the admin caller's credentials go to a registered node.
	post(c.HandlerWith(auth.New(toks, auth.Options{})), "n1")
	if len(s.auth) != 1 || s.auth[0] != "Bearer admin-token-0000001" {
		t.Fatalf("auth on: %v", s.auth)
	}
	// Unknown node: nothing is sent anywhere.
	post(c.HandlerWith(auth.New(toks, auth.Options{})), "ghost")
	if len(s.auth) != 1 {
		t.Fatalf("forwarded to unregistered node: %v", s.auth)
	}
	// Auth off: client credentials are never forwarded.
	post(c.HandlerWith(auth.Open()), "n1")
	if len(s.auth) != 2 || s.auth[1] != "" {
		t.Fatalf("auth off must not forward credentials: %v", s.auth)
	}
}

func TestHeartbeatValidation(t *testing.T) {
	c := New(scheduler.NewRegistry(time.Hour), storage.NewMemory())
	h := c.Handler()
	for body, want := range map[string]int{
		`{"name":"n1","http_addr":"http://10.0.0.1:8001"}`:                    200,
		`{"name":"","http_addr":"http://10.0.0.1:8001"}`:                      400,
		`{"name":"a/b","http_addr":"http://10.0.0.1:8001"}`:                   400,
		`{"name":"..","http_addr":"http://10.0.0.1:8001"}`:                    400,
		`{"name":"n2","http_addr":"file:///etc/passwd"}`:                      400,
		`{"name":"n2","http_addr":"http://u:p@10.0.0.1:8001"}`:                400,
		`{"name":"n2","http_addr":"not a url"}`:                               400,
		`{"name":"` + strings.Repeat("a", 65) + `","http_addr":"http://h:1"}`: 400,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/heartbeat", strings.NewReader(body)))
		if rec.Code != want {
			t.Errorf("%s: got %d want %d", body, rec.Code, want)
		}
	}
}

func TestOpenSurfacesNeedAdminWhenAuthOn(t *testing.T) {
	c := New(scheduler.NewRegistry(time.Hour), storage.NewMemory())
	toks, _ := auth.Parse("read-token-00000001:read,admin-token-0000001:admin")
	h := c.HandlerWith(auth.New(toks, auth.Options{}))
	for _, p := range []string{"/api/nodes", "/api/peers", "/api/placement?repo=x"} {
		for tok, want := range map[string]int{"": 401, "read-token-00000001": 403, "admin-token-0000001": 200} {
			rq := httptest.NewRequest("GET", p, nil)
			if tok != "" {
				rq.Header.Set("Authorization", "Bearer "+tok)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, rq)
			if rec.Code != want {
				t.Errorf("%s token %q: got %d want %d", p, tok, rec.Code, want)
			}
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 {
		t.Errorf("healthz %d", rec.Code)
	}
	hb := httptest.NewRecorder()
	h.ServeHTTP(hb, httptest.NewRequest("POST", "/api/heartbeat", strings.NewReader(`{"name":"evil","http_addr":"http://evil:1"}`)))
	if hb.Code != 401 || len(c.Reg.Nodes()) != 0 {
		t.Errorf("anonymous heartbeat: %d, nodes %d", hb.Code, len(c.Reg.Nodes()))
	}
}
