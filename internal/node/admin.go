package node

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
)

// RepoStatus is one repository's replica state on this node.
type RepoStatus struct {
	Repo       string `json:"repo"`
	AppliedSeq uint64 `json:"applied_seq"`
	ETag       string `json:"etag"`
}

// Status is the JSON served at /admin/status (see docs/admin-api.md).
type Status struct {
	Name     string         `json:"name"`
	Disabled bool           `json:"disabled"`
	Repos    []RepoStatus   `json:"repos"`
	Stats    map[string]any `json:"stats"`
	Gossip   map[string]any `json:"gossip"`
}

func (n *Node) Status() Status {
	s := &n.Stats
	st := Status{Name: n.Cfg.Name, Disabled: n.Disabled(), Repos: []RepoStatus{}}
	for _, r := range n.Repos() {
		ls := n.Replica.LoadState(r)
		st.Repos = append(st.Repos, RepoStatus{Repo: r, AppliedSeq: ls.AppliedSeq, ETag: string(ls.ETag)})
	}
	avg := int64(0)
	if c := s.LagCount.Load(); c > 0 {
		avg = s.LagSumNanos.Load() / c
	}
	st.Stats = map[string]any{
		"pushes": s.Pushes.Load(), "push_conflicts": s.PushConflicts.Load(), "push_errors": s.PushErrors.Load(),
		"fetches": s.Fetches.Load(), "syncs": s.Syncs.Load(), "sync_fresh": s.Fresh.Load(), "rebuilds": s.Rebuilds.Load(), "push_retries": s.PushRetries.Load(),
		"batches": n.Refs.Batches.Load(), "batched_entries": n.Refs.BatchedEntries.Load(), "evictions": s.Evictions.Load(), "scrub_repairs": s.ScrubRepairs.Load(), "compactions": s.Compactions.Load(), "compaction_errors": s.CompactionErrors.Load(), "compact_ns": s.CompactNanos.Load(),
		"hints_acted": s.HintsActed.Load(), "anti_entropy_runs": s.AntiEntropyRuns.Load(),
		"push_p50_s": n.Lat.Push.Quantile(0.5), "push_p99_s": n.Lat.Push.Quantile(0.99), "persist_p50_s": n.Lat.Stage.Quantile(0.5), "publish_p50_s": n.Lat.Publish.Quantile(0.5),
		"lag_last_ns": s.LagLastNanos.Load(), "lag_max_ns": s.LagMaxNanos.Load(), "lag_avg_ns": avg,
	}
	st.Gossip = map[string]any{}
	if g := n.gossip; g != nil {
		drop, delay := g.Faults()
		st.Gossip = map[string]any{
			"sent": g.Sent.Load(), "received": g.Received.Load(), "dropped": g.Dropped.Load(),
			"duplicates": g.Duplicates.Load(), "stale": g.Stale.Load(), "malformed": g.Malformed.Load(),
			"drop_rate": drop, "delay_ms": delay.Milliseconds(),
		}
	}
	return st
}

// Wipe deletes every local repository, simulating total local disk loss.
//
// Semantics under concurrent requests: Wipe is serialized with catch-up,
// scrub, eviction and rebuild of every repository this node has touched (it
// takes their locks) and waits for request leases (see Acquire). Each
// repository then disappears atomically (renamed into a trash directory that
// is deleted after Replica.Grace), so a request is never answered from a
// half-deleted repository. A request that already started a git process
// finishes against the trashed copy; a request that starts later finds no
// repository and rebuilds it from object storage. A push that was between
// preparing its local ref transaction and committing it loses only that local
// application (the published log is the source of truth, the next catch-up
// reapplies it). An unleased reader holding a stale handle gets an error, not
// an empty answer.
func (n *Node) Wipe() error {
	if err := n.Replica.WipeAll(); err != nil {
		return err
	}
	for _, r := range n.Repos() {
		n.known.Delete(r)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (n *Node) registerAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, n.Status()) })
	mux.HandleFunc("GET /admin/repos/{repo...}", func(w http.ResponseWriter, r *http.Request) {
		repo, ok := strings.CutSuffix(r.PathValue("repo"), "/index")
		if !ok || !ValidRepo(repo) {
			http.NotFound(w, r)
			return
		}
		idx, ver, err := index.Load(r.Context(), n.Cfg.Store, repo)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, 200, map[string]any{"etag": ver, "index": idx})
	})
	mux.HandleFunc("POST /admin/fault/{action}", func(w http.ResponseWriter, r *http.Request) {
		switch a := r.PathValue("action"); a {
		case "kill":
			n.SetDisabled(true)
		case "restart":
			n.SetDisabled(false)
		case "wipe":
			if err := n.Wipe(); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
		case "gossip":
			if n.gossip == nil {
				http.Error(w, "gossip not enabled", http.StatusConflict)
				return
			}
			drop, _ := strconv.ParseFloat(r.URL.Query().Get("drop"), 64)
			ms, _ := strconv.Atoi(r.URL.Query().Get("delay_ms"))
			n.gossip.SetFaults(drop, time.Duration(ms)*time.Millisecond, 0)
		default:
			http.Error(w, "unknown action", http.StatusBadRequest)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /admin/rebuild/{repo...}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("repo")
		if !ValidRepo(repo) {
			http.NotFound(w, r)
			return
		}
		unlock := n.Replica.Lock(repo)
		defer unlock()
		_, res, err := n.Replica.Rebuild(r.Context(), repo)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		n.known.Store(repo, struct{}{})
		writeJSON(w, 200, map[string]any{"entries": res.Applied, "millis": res.Duration.Milliseconds()})
	})
}
