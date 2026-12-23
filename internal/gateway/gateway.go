// Package gateway is the stateless Git smart HTTP front door. It ranks
// healthy nodes per repository with rendezvous hashing and fails over to the
// next rank on connection errors or 5xx responses. It never touches storage.
package gateway

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
)

// NodeSource lists currently healthy nodes (name -> base URL).
type NodeSource interface {
	Healthy() []scheduler.NodeInfo
}

type Decision struct {
	Time   time.Time `json:"time"`
	Repo   string    `json:"repo"`
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Tried  []string  `json:"tried"`
	Served string    `json:"served"`
	Status int       `json:"status"`
}

type Gateway struct {
	Nodes  NodeSource
	Client *http.Client
	Log    *slog.Logger
	// Cooldown is how long a node that failed a request is skipped.
	Cooldown time.Duration

	mu     sync.Mutex
	down   map[string]time.Time
	recent []Decision
}

func New(src NodeSource, log *slog.Logger) *Gateway {
	if log == nil {
		log = slog.Default()
	}
	return &Gateway{Nodes: src, Log: log, Cooldown: 2 * time.Second, down: map[string]time.Time{},
		Client: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func repoOf(path string) string {
	p := strings.TrimPrefix(path, "/")
	if i := strings.Index(p, ".git/"); i >= 0 {
		return p[:i]
	}
	return ""
}

func (g *Gateway) mark(name string, failed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if failed {
		g.down[name] = time.Now().Add(g.Cooldown)
	} else {
		delete(g.down, name)
	}
}

func (g *Gateway) candidates(repo string) []scheduler.NodeInfo {
	byName := map[string]scheduler.NodeInfo{}
	var names []string
	for _, n := range g.Nodes.Healthy() {
		byName[n.Name] = n
		names = append(names, n.Name)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var preferred, cooling []scheduler.NodeInfo
	for _, n := range scheduler.Rank(repo, names) {
		if until, bad := g.down[n]; bad && time.Now().Before(until) {
			cooling = append(cooling, byName[n])
		} else {
			preferred = append(preferred, byName[n])
		}
	}
	return append(preferred, cooling...) // cooling nodes are a last resort
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		io.WriteString(w, "ok\n")
		return
	}
	if r.URL.Path == "/gateway/status" {
		g.status(w)
		return
	}
	repo := repoOf(r.URL.Path)
	if repo == "" {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	d := Decision{Time: time.Now(), Repo: repo, Method: r.Method, Path: r.URL.Path}
	defer func() { g.record(d) }()
	cands := g.candidates(repo)
	if len(cands) == 0 {
		d.Status = http.StatusServiceUnavailable
		http.Error(w, "no healthy storage nodes", http.StatusServiceUnavailable)
		return
	}
	for _, n := range cands {
		d.Tried = append(d.Tried, n.Name)
		resp, err := g.forward(r.Context(), n.HTTPAddr, r, body)
		if err != nil || resp.StatusCode >= 500 {
			if resp != nil {
				resp.Body.Close()
			}
			g.mark(n.Name, true)
			g.Log.Warn("node failed, failing over", "node", n.Name, "repo", repo, "err", err)
			continue
		}
		g.mark(n.Name, false)
		d.Served, d.Status = n.Name, resp.StatusCode
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
		resp.Body.Close()
		return
	}
	d.Status = http.StatusBadGateway
	http.Error(w, "all storage nodes failed", http.StatusBadGateway)
}

// forward replays the (buffered) request. Buffering makes retries on another
// node safe: pushes are idempotent per publication (see node.Push).
func (g *Gateway) forward(ctx context.Context, base string, r *http.Request, body []byte) (*http.Response, error) {
	u := strings.TrimRight(base, "/") + r.URL.RequestURI()
	req, err := http.NewRequestWithContext(ctx, r.Method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for _, h := range []string{"Content-Type", "Content-Encoding", "Accept", "Git-Protocol", "User-Agent"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	return g.Client.Do(req)
}

func (g *Gateway) record(d Decision) {
	if strings.HasSuffix(d.Path, "info/refs") && d.Status == 200 && len(d.Tried) == 1 {
		return // keep the ring buffer focused on pushes, fetches and failovers
	}
	g.mu.Lock()
	g.recent = append(g.recent, d)
	if len(g.recent) > 200 {
		g.recent = g.recent[len(g.recent)-200:]
	}
	g.mu.Unlock()
}

func (g *Gateway) status(w http.ResponseWriter) {
	g.mu.Lock()
	out := append([]Decision(nil), g.recent...)
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	writeDecisions(w, out)
}
