package node

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/SumitKumar-17/distributed-git/internal/git"
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// Handler serves Git smart HTTP (protocol v0/v1 only; a client that offers
// v2 transparently falls back) plus /healthz and /metrics.
func (n *Node) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if n.Disabled() {
			http.Error(w, "disabled", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/metrics", n.metrics)
	n.registerAdmin(mux)
	mux.HandleFunc("/", n.git)
	return mux
}

// parse extracts (repo, rest) from "/<repo>.git/<rest>".
func parse(path string) (repo, rest string, ok bool) {
	p := strings.TrimPrefix(path, "/")
	i := strings.Index(p, ".git/")
	if i < 0 {
		return "", "", false
	}
	repo, rest = p[:i], p[i+len(".git/"):]
	return repo, rest, ValidRepo(repo)
}

func (n *Node) git(w http.ResponseWriter, r *http.Request) {
	if n.Disabled() {
		http.Error(w, "node disabled", http.StatusServiceUnavailable)
		return
	}
	repo, rest, ok := parse(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case rest == "info/refs" && r.Method == http.MethodGet:
		n.advertise(w, r, repo)
	case rest == "git-upload-pack" && r.Method == http.MethodPost:
		n.uploadPack(w, r, repo)
	case rest == "git-receive-pack" && r.Method == http.MethodPost:
		n.receivePack(w, r, repo)
	default:
		http.NotFound(w, r)
	}
}

func noCache(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
}

func (n *Node) advertise(w http.ResponseWriter, r *http.Request, repo string) {
	svc := r.URL.Query().Get("service")
	if svc != "git-upload-pack" && svc != "git-receive-pack" {
		http.Error(w, "dumb protocol not supported", http.StatusForbidden)
		return
	}
	lr, err := n.Fresh(r.Context(), repo)
	if err != nil {
		n.fail(w, "freshness check failed", err)
		return
	}
	body, err := lr.Advertise(r.Context(), svc)
	if err != nil {
		n.fail(w, "advertise failed", err)
		return
	}
	noCache(w)
	w.Header().Set("Content-Type", "application/x-"+svc+"-advertisement")
	hdr := git.AppendPkt(nil, "# service="+svc+"\n")
	hdr = git.AppendFlush(hdr)
	w.Write(hdr)
	w.Write(body)
}

func body(r *http.Request, limit int64) ([]byte, error) {
	var rd io.Reader = http.MaxBytesReader(nil, r.Body, limit)
	if r.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(rd)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		rd = gz
	}
	return io.ReadAll(rd)
}

func (n *Node) uploadPack(w http.ResponseWriter, r *http.Request, repo string) {
	in, err := body(r, 64<<20)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	lr, err := n.Fresh(r.Context(), repo)
	if err != nil {
		n.fail(w, "freshness check failed", err)
		return
	}
	n.Stats.Fetches.Add(1)
	noCache(w)
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	if err := lr.ServeUploadPack(r.Context(), bytes.NewReader(in), w); err != nil {
		n.log.Warn("upload-pack", "repo", repo, "err", err)
	}
}

func (n *Node) receivePack(w http.ResponseWriter, r *http.Request, repo string) {
	in, err := body(r, n.Cfg.MaxPushBytes)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	cmds, caps, pack, err := git.ParseReceivePack(in)
	if err != nil || len(cmds) == 0 {
		http.Error(w, "bad receive-pack request", http.StatusBadRequest)
		return
	}
	res, err := n.Push(r.Context(), repo, cmds, pack)
	if err != nil {
		n.fail(w, "push failed", err)
		return
	}
	noCache(w)
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	if git.HasCap(caps, "report-status") || git.HasCap(caps, "report-status-v2") {
		w.Write(git.ReportStatus(cmds, res.Failed, res.UnpackErr, git.HasCap(caps, "side-band-64k")))
	}
}

func (n *Node) fail(w http.ResponseWriter, msg string, err error) {
	n.log.Error(msg, "err", err)
	http.Error(w, msg, http.StatusServiceUnavailable)
}

func (n *Node) metrics(w http.ResponseWriter, _ *http.Request) {
	s := &n.Stats
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	c := func(name string, v int64) {
		fmt.Fprintf(w, "# TYPE dgit_%s counter\ndgit_%s{node=%q} %d\n", name, name, n.Cfg.Name, v)
	}
	c("pushes_total", s.Pushes.Load())
	c("push_conflicts_total", s.PushConflicts.Load())
	c("push_errors_total", s.PushErrors.Load())
	c("fetches_total", s.Fetches.Load())
	c("syncs_total", s.Syncs.Load())
	c("sync_fresh_total", s.Fresh.Load())
	c("rebuilds_total", s.Rebuilds.Load())
	c("sync_nanoseconds_total", s.SyncNanos.Load())
	c("hints_acted_total", s.HintsActed.Load())
	c("anti_entropy_runs_total", s.AntiEntropyRuns.Load())
	g := func(name string, v int64) {
		fmt.Fprintf(w, "# TYPE dgit_%s gauge\ndgit_%s{node=%q} %d\n", name, name, n.Cfg.Name, v)
	}
	g("replication_lag_last_nanoseconds", s.LagLastNanos.Load())
	g("replication_lag_max_nanoseconds", s.LagMaxNanos.Load())
	g("replication_lag_sum_nanoseconds", s.LagSumNanos.Load())
	g("replication_lag_count", s.LagCount.Load())
}
