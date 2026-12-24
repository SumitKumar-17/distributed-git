package node

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/git"
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// Handler serves Git smart HTTP plus /healthz and /metrics. Upload-pack
// speaks protocol v0, v1 and v2 (the version a client requests in the
// Git-Protocol header is passed to git through GIT_PROTOCOL); receive-pack is
// always v0, as in git itself.
//
// Handler applies no authentication and serves the admin API; it is for
// in-process use and tests. Binaries use HandlerWith(auth.OSEnv()).
func (n *Node) Handler() http.Handler { return n.HandlerWith(auth.Open()) }

// HandlerWith is Handler behind an authentication and authorization policy
// (see internal/auth and docs/security.md).
func (n *Node) HandlerWith(p *auth.Policy) http.Handler {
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
	return p.Middleware(mux)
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
	lr, release, err := n.readRepo(r.Context(), repo)
	if err != nil {
		n.fail(w, "freshness check failed", err)
		return
	}
	defer release()
	proto := git.SanitizeProtocol(r.Header.Get("Git-Protocol"))
	body, err := lr.AdvertiseProto(r.Context(), svc, proto)
	if err != nil {
		n.fail(w, "advertise failed", err)
		return
	}
	noCache(w)
	w.Header().Set("Content-Type", "application/x-"+svc+"-advertisement")
	// Protocol v2 responses carry no "# service=" preamble (as in git-http-backend).
	if svc == "git-upload-pack" && git.ProtocolVersion(proto) == 2 {
		w.Write(body)
		return
	}
	hdr := git.AppendPkt(nil, "# service="+svc+"\n")
	hdr = git.AppendFlush(hdr)
	w.Write(hdr)
	w.Write(body)
}

// limitedBody returns the request body bounded to limit bytes both on the
// wire and, for gzip, after decompression (so a small compressed body cannot
// expand without bound). Exceeding either yields a *http.MaxBytesError.
func limitedBody(w http.ResponseWriter, r *http.Request, limit int64) (io.Reader, func(), error) {
	var rd io.Reader = http.MaxBytesReader(w, r.Body, limit)
	if r.Header.Get("Content-Encoding") != "gzip" {
		return rd, func() {}, nil
	}
	gz, err := gzip.NewReader(rd)
	if err != nil {
		return nil, nil, err
	}
	return http.MaxBytesReader(w, io.NopCloser(gz), limit), func() { gz.Close() }, nil
}

func body(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	rd, done, err := limitedBody(w, r, limit)
	if err != nil {
		return nil, err
	}
	defer done()
	return io.ReadAll(rd)
}

func (n *Node) uploadPack(w http.ResponseWriter, r *http.Request, repo string) {
	in, err := body(w, r, 64<<20)
	if err != nil {
		bodyError(w, err, "bad request")
		return
	}
	lr, release, err := n.readRepo(r.Context(), repo)
	if err != nil {
		n.fail(w, "freshness check failed", err)
		return
	}
	defer release() // the lease spans the whole (possibly slow) transfer
	n.Stats.Fetches.Add(1)
	noCache(w)
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	// Every POST (each v2 command is its own request) passed Fresh above.
	proto := git.SanitizeProtocol(r.Header.Get("Git-Protocol"))
	if err := lr.ServeUploadPackProto(r.Context(), proto, bytes.NewReader(in), w); err != nil {
		n.log.Warn("upload-pack", "repo", repo, "err", err)
	}
}

func (n *Node) receivePack(w http.ResponseWriter, r *http.Request, repo string) {
	limit := n.Cfg.MaxPushBytes
	if r.ContentLength > limit {
		http.Error(w, "push too large", http.StatusRequestEntityTooLarge)
		return
	}
	gzipped := r.Header.Get("Content-Encoding") == "gzip"
	rd, done, err := limitedBody(w, r, limit)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	defer done()
	// The command list is parsed from the stream; the pack that follows is
	// then read once, preallocated when the length is known, rather than
	// buffered and copied again.
	hdr, err := git.ReadReceivePackHeader(rd)
	if err != nil {
		bodyError(w, err, "bad receive-pack request")
		return
	}
	if len(hdr.Commands) == 0 {
		// Git sends a bare "0000" probe before a chunked push, to learn
		// whether authentication is needed. Nothing to do: answer 200.
		noCache(w)
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		return
	}
	var pb bytes.Buffer
	if !gzipped && r.ContentLength > 0 {
		pb.Grow(int(r.ContentLength))
	}
	if _, err := pb.ReadFrom(rd); err != nil {
		bodyError(w, err, "bad receive-pack request")
		return
	}
	if len(hdr.PushOptions) > 0 {
		// No hooks run on this server, so push options are accepted and ignored.
		n.log.Info("push options ignored", "repo", repo, "options", hdr.PushOptions)
	}
	caps, cmds := hdr.Caps, hdr.Commands
	res, err := n.Push(r.Context(), repo, cmds, pb.Bytes())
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

// bodyError maps a request-body read error to 413 (limit exceeded) or 400.
func bodyError(w http.ResponseWriter, err error, msg string) {
	var mb *http.MaxBytesError
	if errors.As(err, &mb) {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, msg, http.StatusBadRequest)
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
	c("index_batches_total", n.Refs.Batches.Load())
	c("index_batched_entries_total", n.Refs.BatchedEntries.Load())
	c("hints_acted_total", s.HintsActed.Load())
	c("anti_entropy_runs_total", s.AntiEntropyRuns.Load())
	g := func(name string, v int64) {
		fmt.Fprintf(w, "# TYPE dgit_%s gauge\ndgit_%s{node=%q} %d\n", name, name, n.Cfg.Name, v)
	}
	lbl := fmt.Sprintf("node=%q", n.Cfg.Name)
	n.Lat.Push.Write(w, "dgit_push_duration_seconds", "End to end push handling time including durable persistence and publication.", lbl)
	n.Lat.Sync.Write(w, "dgit_sync_duration_seconds", "Freshness check and catch-up time before serving a request (a 304 is the fast case).", lbl)
	n.Lat.Stage.Write(w, "dgit_wal_persist_duration_seconds", "Time to durably upload a push's pack and WAL entry to object storage.", lbl)
	n.Lat.Publish.Write(w, "dgit_index_publish_duration_seconds", "Time to publish a staged entry through the index CAS, including group commit queueing.", lbl)
	g("replication_lag_last_nanoseconds", s.LagLastNanos.Load())
	g("replication_lag_max_nanoseconds", s.LagMaxNanos.Load())
	g("replication_lag_sum_nanoseconds", s.LagSumNanos.Load())
	g("replication_lag_count", s.LagCount.Load())
}
