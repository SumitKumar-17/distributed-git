// Package gateway is the stateless Git smart HTTP front door. It ranks
// healthy nodes per repository with rendezvous hashing and fails over to the
// next rank on connection errors or 5xx responses. It never touches storage.
package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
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
	// Limits bounds request sizes, concurrency and time (see Limits).
	Limits Limits
	// Auth, if set, is enforced before any request is forwarded; when it is
	// enabled the client's Authorization header is also passed to the nodes,
	// which enforce their own policy. With authentication off the header is
	// dropped, so a node that registered itself through an open heartbeat
	// cannot harvest client credentials.
	Auth *auth.Policy

	sweepOnce sync.Once
	inflight  atomic.Int64
	rejected  atomic.Int64

	mu     sync.Mutex
	down   map[string]time.Time
	recent []Decision
}

func New(src NodeSource, log *slog.Logger) *Gateway {
	if log == nil {
		log = slog.Default()
	}
	return &Gateway{Nodes: src, Log: log, Cooldown: 2 * time.Second, down: map[string]time.Time{}, Limits: DefaultLimits(),
		Client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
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
	// Remove spool files left by a previous, killed gateway (once, on the
	// first request after start; anything younger than the longest request
	// is left alone).
	g.sweepOnce.Do(func() {
		age := g.Limits.RequestTimeout + g.Limits.BodyTimeout
		if age < time.Hour {
			age = time.Hour
		}
		if n := SweepSpool(g.Limits.SpoolDir, age); n > 0 {
			g.Log.Info("removed stale spool files", "count", n)
		}
	})
	if r.URL.Path == "/healthz" {
		io.WriteString(w, "ok\n")
		return
	}
	// Authenticate before anything costs resources (body buffering, slots).
	if d := g.Auth.Authorize(r); !d.Allowed {
		auth.Deny(w, d)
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
	if max := g.Limits.MaxInflight; max > 0 {
		if g.inflight.Add(1) > int64(max) {
			g.inflight.Add(-1)
			g.rejected.Add(1)
			w.Header().Set("Retry-After", "1")
			http.Error(w, "gateway overloaded, retry shortly", http.StatusServiceUnavailable)
			return
		}
		defer g.inflight.Add(-1)
	}
	rb, err := g.readBody(w, r)
	if err != nil {
		code, msg := http.StatusBadRequest, "read body"
		var mb *http.MaxBytesError
		switch {
		case errors.As(err, &mb):
			code, msg = http.StatusRequestEntityTooLarge, "request body too large"
		case errors.Is(err, os.ErrDeadlineExceeded):
			code, msg = http.StatusRequestTimeout, "request body timed out"
		}
		http.Error(w, msg, code)
		return
	}
	defer rb.Close()
	ctx := r.Context()
	if t := g.Limits.RequestTimeout; t > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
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
		resp, cancel, err := g.forward(ctx, n.HTTPAddr, r, rb)
		if err != nil || resp.StatusCode >= 500 {
			if resp != nil {
				resp.Body.Close()
			}
			cancel()
			if ctx.Err() != nil {
				// The client went away or the request deadline passed: the
				// node is not at fault, so do not mark it down or keep trying.
				d.Status = http.StatusGatewayTimeout
				if r.Context().Err() == nil {
					http.Error(w, "request deadline exceeded", http.StatusGatewayTimeout)
				}
				return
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
		cancel()
		return
	}
	d.Status = http.StatusBadGateway
	http.Error(w, "all storage nodes failed", http.StatusBadGateway)
}

// forward replays the request to one node. The body comes from rb, which can
// be re-opened for every attempt: that is what makes failover of a POST safe
// to retry (pushes are idempotent per publication, see node.Push). The
// returned cancel must be called once the response has been consumed; the
// per-attempt UpstreamTimeout only bounds the wait for response headers.
// With authentication on, the client's Authorization header is passed
// through unchanged, never replaced by a gateway credential.
func (g *Gateway) forward(ctx context.Context, base string, r *http.Request, rb *replayBody) (*http.Response, context.CancelFunc, error) {
	actx, cancel := context.WithCancel(ctx)
	u := strings.TrimRight(base, "/") + r.URL.RequestURI()
	req, err := http.NewRequestWithContext(actx, r.Method, u, rb.open())
	if err != nil {
		cancel()
		return nil, func() {}, err
	}
	req.ContentLength = rb.size
	hdrs := []string{"Content-Type", "Content-Encoding", "Accept", "Git-Protocol", "User-Agent"}
	if g.Auth.Enabled() {
		hdrs = append(hdrs, "Authorization")
	}
	for _, h := range hdrs {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	var timer *time.Timer
	if t := g.Limits.UpstreamTimeout; t > 0 {
		timer = time.AfterFunc(t, cancel)
	}
	resp, err := g.Client.Do(req)
	if timer != nil {
		timer.Stop()
	}
	if err != nil {
		cancel()
		return nil, func() {}, err
	}
	return resp, cancel, nil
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
	writeDecisions(w, out, g.inflight.Load(), g.rejected.Load())
}
