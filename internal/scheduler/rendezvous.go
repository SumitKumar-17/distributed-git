// Package scheduler implements repository placement with rendezvous
// (highest random weight) hashing and a heartbeat based node registry.
// Placement is advisory: any node can serve any repository, so a stale or
// disagreeing view costs efficiency (extra CAS retries), never correctness.
package scheduler

import (
	"crypto/sha256"
	"encoding/binary"
	"sort"
)

func weight(node, repo string) uint64 {
	h := sha256.Sum256([]byte(node + "\x00" + repo))
	return binary.BigEndian.Uint64(h[:8])
}

// Rank returns node ids ordered from most to least preferred for repo.
func Rank(repo string, nodes []string) []string {
	out := append([]string(nil), nodes...)
	sort.Slice(out, func(i, j int) bool {
		wi, wj := weight(out[i], repo), weight(out[j], repo)
		if wi != wj {
			return wi > wj
		}
		return out[i] < out[j]
	})
	return out
}

// Place returns the top n nodes for repo (the preferred primary first).
func Place(repo string, nodes []string, n int) []string {
	r := Rank(repo, nodes)
	if n < len(r) {
		r = r[:n]
	}
	return r
}

// Move describes a repository whose replica set changed.
type Move struct {
	Repo     string
	Added    []string // nodes that must now hold the repo
	Removed  []string // nodes that no longer need it
	NewFirst bool     // the preferred primary changed
}

// Rebalance computes the moves needed when the node set changes from before
// to after, for the given repositories and replication factor.
func Rebalance(repos, before, after []string, replicas int) []Move {
	var out []Move
	for _, r := range repos {
		b, a := Place(r, before, replicas), Place(r, after, replicas)
		m := Move{Repo: r, Added: diff(a, b), Removed: diff(b, a)}
		m.NewFirst = len(a) > 0 && (len(b) == 0 || a[0] != b[0])
		if len(m.Added) > 0 || len(m.Removed) > 0 || m.NewFirst {
			out = append(out, m)
		}
	}
	return out
}

func diff(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	var out []string
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	return out
}
