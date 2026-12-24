// Package coordinator serves the node registry and the aggregated read API
// used by the dashboard. It is not on the correctness path: it only observes
// nodes and the object store.
package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

type Coordinator struct {
	Reg    *scheduler.Registry
	Store  storage.Store
	Client *http.Client
	// ServiceToken is sent (Bearer) on calls from the coordinator to nodes.
	// When empty and authentication is on, the caller's own Authorization
	// header (already checked as admin) is forwarded instead, and only to
	// nodes in the registry. With authentication off nothing is forwarded.
	ServiceToken string

	authOn bool

	stats storeStats
}

func New(reg *scheduler.Registry, st storage.Store) *Coordinator {
	return &Coordinator{Reg: reg, Store: st, Client: &http.Client{Timeout: 2 * time.Second}}
}

var nodeNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// validNode checks a heartbeat: a plain node name and an http(s) address.
func validNode(n scheduler.NodeInfo) bool {
	if !nodeNameRe.MatchString(n.Name) || n.Name == "." || n.Name == ".." {
		return false
	}
	u, err := url.Parse(n.HTTPAddr)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// Handler serves the API with no authentication and the admin and fault
// endpoints enabled (in-process use and tests). Binaries use HandlerWith.
func (c *Coordinator) Handler() http.Handler { return c.HandlerWith(auth.Open()) }

// HandlerWith serves the API behind an auth policy: heartbeat, overview,
// node, peer and placement lists, fault and rebuild need the admin role (or
// the service token) when tokens are configured. Only /healthz stays open.
// With authentication off anyone can register a node through the heartbeat
// and so receive traffic; run that mode only on trusted networks.
func (c *Coordinator) HandlerWith(p *auth.Policy) http.Handler {
	c.authOn = p.Enabled()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("POST /api/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var n scheduler.NodeInfo
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&n); err != nil || !validNode(n) {
			http.Error(w, "bad heartbeat", http.StatusBadRequest)
			return
		}
		c.Reg.Heartbeat(n)
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /api/nodes", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, c.Reg.Nodes()) })
	mux.HandleFunc("GET /api/peers", func(w http.ResponseWriter, _ *http.Request) {
		// Gossip peer map for healthy nodes (name -> udp address).
		m := map[string]string{}
		for _, n := range c.Reg.Healthy() {
			if n.Gossip != "" {
				m[n.Name] = n.Gossip
			}
		}
		writeJSON(w, 200, m)
	})
	mux.HandleFunc("GET /api/placement", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n <= 0 {
			n = 3
		}
		writeJSON(w, 200, scheduler.Place(r.URL.Query().Get("repo"), c.Reg.Names(), n))
	})
	mux.HandleFunc("GET /api/overview", c.overview)
	mux.HandleFunc("POST /api/fault/{node}/{action}", c.fault)
	mux.HandleFunc("POST /api/rebuild/{node}/{repo...}", c.rebuild)
	return p.Middleware(mux)
}

// setAuth adds credentials for a call to a node.
func (c *Coordinator) setAuth(req *http.Request, caller *http.Request) {
	switch {
	case c.ServiceToken != "":
		req.Header.Set("Authorization", "Bearer "+c.ServiceToken)
	case c.authOn && caller != nil && caller.Header.Get("Authorization") != "":
		req.Header.Set("Authorization", caller.Header.Get("Authorization"))
	}
}

func (c *Coordinator) get(ctx context.Context, base, path string, out any) error {
	return c.getFor(ctx, nil, base, path, out)
}

func (c *Coordinator) getFor(ctx context.Context, caller *http.Request, base, path string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(base, "/")+path, nil)
	c.setAuth(req, caller)
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Coordinator) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	nodes := c.Reg.Nodes()
	type st struct {
		Repos []struct {
			Repo       string `json:"repo"`
			AppliedSeq uint64 `json:"applied_seq"`
		} `json:"repos"`
	}
	res := make([]map[string]any, len(nodes))
	applied := make([]map[string]uint64, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Add(1)
		go func(i int, n scheduler.NodeInfo) {
			defer wg.Done()
			var raw json.RawMessage
			err := c.getFor(ctx, r, n.HTTPAddr, "/admin/status", &raw)
			m := map[string]any{"name": n.Name, "http_addr": n.HTTPAddr, "gossip": n.Gossip, "last_seen": n.LastSeen, "healthy": n.Healthy, "reachable": err == nil}
			applied[i] = map[string]uint64{}
			if err == nil {
				m["status"] = raw
				var s st
				if json.Unmarshal(raw, &s) == nil {
					for _, rp := range s.Repos {
						applied[i][rp.Repo] = rp.AppliedSeq
					}
				}
			}
			res[i] = m
		}(i, n)
	}
	wg.Wait()

	keys, err := c.Store.List(ctx, "repos/")
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "object store unavailable: " + err.Error(), "nodes": res})
		return
	}
	objects := len(keys)
	// Every known node (healthy or not) is listed for every repo so the
	// dashboard can show per-node lag. held=false means no local copy.
	type replica struct {
		Node       string  `json:"node"`
		Held       bool    `json:"held"`
		AppliedSeq uint64  `json:"applied_seq"`
		LagSeq     *uint64 `json:"lag_seq"`
		Reachable  bool    `json:"reachable"`
		Healthy    bool    `json:"healthy"`
	}
	repos := []map[string]any{}
	for _, k := range keys {
		repo, ok := strings.CutSuffix(strings.TrimPrefix(k, "repos/"), "/index.json")
		if !ok {
			continue
		}
		idx, _, err := index.Load(ctx, c.Store, repo)
		if err != nil {
			continue
		}
		reps := make([]replica, 0, len(nodes))
		for i, n := range nodes {
			rp := replica{Node: n.Name, Reachable: res[i]["reachable"].(bool), Healthy: n.Healthy}
			if a, held := applied[i][repo]; held {
				lag := uint64(0)
				if idx.LastSeq > a {
					lag = idx.LastSeq - a
				}
				rp.Held, rp.AppliedSeq, rp.LagSeq = true, a, &lag
			}
			reps = append(reps, rp)
		}
		repos = append(repos, map[string]any{"repo": repo, "last_seq": idx.LastSeq, "frontier_seq": idx.Frontier,
			"entries": len(idx.Entries), "refs": len(idx.Refs), "replicas": reps, "updated_at": idx.UpdatedAt})
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i]["repo"].(string) < repos[j]["repo"].(string) })
	store := map[string]any{"objects": objects}
	if sz := c.stats.get(c.Store, keys, statsWait); sz.Valid {
		store["bytes"] = sz.Bytes
		store["bytes_truncated"] = sz.Truncated
	} else {
		// First computation still running: report what we know.
		store["bytes"] = 0
		store["bytes_truncated"] = true
	}
	writeJSON(w, 200, map[string]any{"nodes": res, "repos": repos, "store": store})
}

func (c *Coordinator) nodeAddr(name string) (string, bool) {
	for _, n := range c.Reg.Nodes() {
		if n.Name == name {
			return n.HTTPAddr, true
		}
	}
	return "", false
}

// escapePath joins path segments with each one escaped, so a "?", "#", "%"
// or "/" inside a value cannot change the query or the path structure.
func escapePath(segs ...string) (string, bool) {
	var b strings.Builder
	for _, seg := range segs {
		for _, p := range strings.Split(seg, "/") {
			if p == "" || p == "." || p == ".." {
				return "", false
			}
			b.WriteByte('/')
			b.WriteString(url.PathEscape(p))
		}
	}
	return b.String(), true
}

func (c *Coordinator) proxyPost(w http.ResponseWriter, r *http.Request, node, path string, q url.Values) {
	base, ok := c.nodeAddr(node)
	if !ok {
		http.Error(w, "unknown node", http.StatusNotFound)
		return
	}
	u := strings.TrimRight(base, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, _ := http.NewRequestWithContext(r.Context(), "POST", u, nil)
	c.setAuth(req, r)
	cl := &http.Client{Timeout: 5 * time.Minute}
	resp, err := cl.Do(req)
	if err != nil {
		http.Error(w, "node unreachable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func (c *Coordinator) fault(w http.ResponseWriter, r *http.Request) {
	p, ok := escapePath("admin/fault", r.PathValue("action"))
	if !ok {
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	c.proxyPost(w, r, r.PathValue("node"), p, r.URL.Query())
}

func (c *Coordinator) rebuild(w http.ResponseWriter, r *http.Request) {
	p, ok := escapePath("admin/rebuild", r.PathValue("repo"))
	if !ok {
		http.Error(w, "bad repository", http.StatusBadRequest)
		return
	}
	c.proxyPost(w, r, r.PathValue("node"), p, nil)
}
