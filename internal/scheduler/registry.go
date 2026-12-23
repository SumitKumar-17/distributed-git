package scheduler

import (
	"sort"
	"sync"
	"time"
)

// NodeInfo is what a node tells the registry about itself.
type NodeInfo struct {
	Name     string    `json:"name"`
	HTTPAddr string    `json:"http_addr"` // base URL, e.g. http://node1:8080
	Gossip   string    `json:"gossip"`    // host:port for UDP hints
	LastSeen time.Time `json:"last_seen"`
	Healthy  bool      `json:"healthy"`
}

// Registry tracks nodes by heartbeat. A node is healthy if it was seen within
// TTL. It holds no repository state.
type Registry struct {
	TTL time.Duration
	Now func() time.Time

	mu    sync.Mutex
	nodes map[string]NodeInfo
}

func NewRegistry(ttl time.Duration) *Registry {
	return &Registry{TTL: ttl, Now: time.Now, nodes: map[string]NodeInfo{}}
}

// Heartbeat registers or refreshes a node.
func (r *Registry) Heartbeat(n NodeInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n.LastSeen = r.Now()
	r.nodes[n.Name] = n
}

// Remove deregisters a node immediately (graceful shutdown).
func (r *Registry) Remove(name string) { r.mu.Lock(); delete(r.nodes, name); r.mu.Unlock() }

// Nodes returns all known nodes with computed health, sorted by name.
func (r *Registry) Nodes() []NodeInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.Now()
	out := make([]NodeInfo, 0, len(r.nodes))
	for _, n := range r.nodes {
		n.Healthy = now.Sub(n.LastSeen) <= r.TTL
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Healthy returns only healthy nodes.
func (r *Registry) Healthy() []NodeInfo {
	var out []NodeInfo
	for _, n := range r.Nodes() {
		if n.Healthy {
			out = append(out, n)
		}
	}
	return out
}

// Names returns the healthy node names.
func (r *Registry) Names() []string {
	var out []string
	for _, n := range r.Healthy() {
		out = append(out, n.Name)
	}
	return out
}
