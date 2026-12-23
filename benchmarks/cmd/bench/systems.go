package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// System is one system under test, serving Git smart HTTP.
type System interface {
	URL(repo string) string
	Prepare(repo string) error // create repo storage where the system needs it
	Close()
	StoredBytes() int64
	ObjStats() *ObjStoreIO // nil when the system has no object store
	// DropLocal deletes this system's local repo copies (used by recovery).
}

type sysOpts struct {
	Kind        string
	Quorum      string        // sync-replica: all | majority
	Replicas    int           // sync-replica
	SimLatency  time.Duration // sync-replica one-way / halyard per store op
	UseS3       bool
	Root        string
	GossipNodes int
}

func (o sysOpts) spec() SystemSpec {
	s := SystemSpec{Kind: o.Kind, SimLatencyMS: float64(o.SimLatency) / float64(time.Millisecond), Simulated: o.SimLatency > 0}
	switch o.Kind {
	case "baseline":
		s.ID = "baseline"
		s.Description = "One bare repo served directly by git upload-pack/receive-pack over HTTP. No replication, no WAL."
	case "sync-replica":
		s.ID = "sync-replica"
		s.Description = fmt.Sprintf("%d local bare repos; a push is applied to all in parallel and acknowledged when %s have applied it (Spokes-style model, our own implementation).", o.Replicas, o.Quorum)
		if o.Quorum != "all" {
			s.ID += "-" + o.Quorum
		}
		if o.SimLatency > 0 {
			s.ID += fmt.Sprintf("-sim%gms", s.SimLatencyMS)
			s.Description += fmt.Sprintf(" SIMULATED: %gms one-way delay (sleep) added before and after each remote replica operation; replica 0 is local.", s.SimLatencyMS)
		}
	case "halyard":
		s.ID = "halyard"
		s.Backend = "fs"
		s.Description = "internal/node with WAL + index CAS on an object store (filesystem backend), real git for pack work."
		if o.UseS3 {
			s.ID, s.Backend = "halyard-minio", "s3"
			s.Description = "internal/node with WAL + index CAS on a real S3 compatible store (MinIO via DGIT_S3_ENDPOINT)."
		}
		if o.SimLatency > 0 {
			s.ID += fmt.Sprintf("-sim%gms", s.SimLatencyMS)
			s.Description += fmt.Sprintf(" SIMULATED: %gms delay injected per object store operation via storage.Faulty.", s.SimLatencyMS)
		}
	}
	return s
}

func newSystem(o sysOpts) (System, error) {
	switch o.Kind {
	case "baseline":
		return newBaseline(o.Root)
	case "sync-replica":
		return newSyncReplica(o)
	case "halyard":
		return newHalyard(o)
	}
	return nil, fmt.Errorf("unknown system %q", o.Kind)
}

// ---- counting store ----

// CountingStore counts bytes and calls crossing the object store boundary.
type CountingStore struct {
	Inner    storage.Store
	up, down atomic.Int64
	casFail  atomic.Int64
	mu       sync.Mutex
	ops      map[string]int64
}

func newCounting(in storage.Store) *CountingStore {
	return &CountingStore{Inner: in, ops: map[string]int64{}}
}

func (c *CountingStore) op(n string) { c.mu.Lock(); c.ops[n]++; c.mu.Unlock() }

func (c *CountingStore) Snapshot() *ObjStoreIO {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := &ObjStoreIO{BytesUp: c.up.Load(), BytesDown: c.down.Load(), CASConflicts: c.casFail.Load(), Ops: map[string]int64{}}
	for k, v := range c.ops {
		o.Ops[k] = v
	}
	return o
}

func (c *CountingStore) Get(ctx context.Context, k string) ([]byte, storage.Version, error) {
	c.op("get")
	d, v, err := c.Inner.Get(ctx, k)
	c.down.Add(int64(len(d)))
	return d, v, err
}
func (c *CountingStore) GetIfChanged(ctx context.Context, k string, have storage.Version) ([]byte, storage.Version, bool, error) {
	c.op("get_if_changed")
	d, v, nm, err := c.Inner.GetIfChanged(ctx, k, have)
	c.down.Add(int64(len(d)))
	return d, v, nm, err
}
func (c *CountingStore) Put(ctx context.Context, k string, d []byte) (storage.Version, error) {
	c.op("put")
	c.up.Add(int64(len(d)))
	return c.Inner.Put(ctx, k, d)
}
func (c *CountingStore) PutIf(ctx context.Context, k string, d []byte, e storage.Version) (storage.Version, error) {
	c.op("put_if")
	c.up.Add(int64(len(d)))
	v, err := c.Inner.PutIf(ctx, k, d, e)
	if errors.Is(err, storage.ErrPreconditionFailed) {
		c.casFail.Add(1)
	}
	return v, err
}
func (c *CountingStore) Delete(ctx context.Context, k string) error {
	c.op("delete")
	return c.Inner.Delete(ctx, k)
}
func (c *CountingStore) List(ctx context.Context, p string) ([]string, error) {
	c.op("list")
	return c.Inner.List(ctx, p)
}

// ---- shared smart HTTP helpers (git upload-pack / receive-pack) ----

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

func requestBody(r *http.Request) (io.ReadCloser, error) {
	if r.Header.Get("Content-Encoding") == "gzip" {
		return gzip.NewReader(r.Body)
	}
	return r.Body, nil
}

func gitService(rest string) string {
	switch rest {
	case "git-upload-pack":
		return "upload-pack"
	case "git-receive-pack":
		return "receive-pack"
	}
	return ""
}

func repoAndRest(path string) (string, string, bool) {
	p := strings.TrimPrefix(path, "/")
	i := strings.Index(p, ".git/")
	if i < 0 {
		return "", "", false
	}
	return p[:i], p[i+5:], true
}

func advertise(w http.ResponseWriter, dir, svc string) {
	out, err := exec.Command("git", svc, "--stateless-rpc", "--advertise-refs", dir).Output()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-"+svc+"-advertisement")
	w.Header().Set("Cache-Control", "no-cache")
	io.WriteString(w, pkt("# service=git-"+svc+"\n")+"0000")
	w.Write(out)
}

// serveRPC streams the request into a git service and the output back.
func serveRPC(w http.ResponseWriter, r *http.Request, dir, svc string) {
	body, err := requestBody(r)
	if err != nil {
		http.Error(w, "bad body", 400)
		return
	}
	defer body.Close()
	c := exec.Command("git", svc, "--stateless-rpc", dir)
	c.Stdin, c.Stdout = body, w
	w.Header().Set("Content-Type", "application/x-git-"+svc+"-result")
	w.Header().Set("Cache-Control", "no-cache")
	if err := c.Run(); err != nil {
		slog.Debug("git rpc", "svc", svc, "err", err)
	}
}

func initBare(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if out, err := exec.Command("git", "init", "--bare", "-q", "--initial-branch=main", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %v: %s", err, out)
	}
	// Same server-side git settings as internal/git.Init so that no system
	// pays for automatic maintenance the others skip.
	for _, kv := range [][2]string{{"gc.auto", "0"}, {"receive.autogc", "false"}, {"core.logAllRefUpdates", "false"}} {
		if out, err := exec.Command("git", "-C", dir, "config", kv[0], kv[1]).CombinedOutput(); err != nil {
			return fmt.Errorf("git config: %v: %s", err, out)
		}
	}
	return nil
}

// ---- (a) baseline ----

type baseline struct {
	root string
	srv  *httptest.Server
}

func newBaseline(root string) (*baseline, error) {
	b := &baseline{root: filepath.Join(root, "baseline")}
	if err := os.MkdirAll(b.root, 0o755); err != nil {
		return nil, err
	}
	b.srv = httptest.NewServer(http.HandlerFunc(b.handle))
	return b, nil
}

func (b *baseline) dir(repo string) string    { return filepath.Join(b.root, repo+".git") }
func (b *baseline) URL(repo string) string    { return b.srv.URL + "/" + repo + ".git" }
func (b *baseline) Prepare(repo string) error { return initBare(b.dir(repo)) }
func (b *baseline) Close()                    { b.srv.Close() }
func (b *baseline) StoredBytes() int64        { return dirBytes(b.root) }
func (b *baseline) ObjStats() *ObjStoreIO     { return nil }

func (b *baseline) handle(w http.ResponseWriter, r *http.Request) {
	repo, rest, ok := repoAndRest(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	d := b.dir(repo)
	switch {
	case rest == "info/refs" && r.Method == http.MethodGet:
		advertise(w, d, strings.TrimPrefix(r.URL.Query().Get("service"), "git-"))
	case gitService(rest) != "" && r.Method == http.MethodPost:
		serveRPC(w, r, d, gitService(rest))
	default:
		http.NotFound(w, r)
	}
}

// ---- (b) sync-replica ----

type syncReplica struct {
	roots   []string
	srv     *httptest.Server
	quorum  int
	latency time.Duration
	mu      sync.Mutex
	locks   map[string]*sync.RWMutex
}

func newSyncReplica(o sysOpts) (*syncReplica, error) {
	s := &syncReplica{latency: o.SimLatency, locks: map[string]*sync.RWMutex{}}
	for i := 0; i < o.Replicas; i++ {
		d := filepath.Join(o.Root, fmt.Sprintf("replica%d", i))
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
		s.roots = append(s.roots, d)
	}
	s.quorum = o.Replicas
	if o.Quorum == "majority" {
		s.quorum = o.Replicas/2 + 1
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	return s, nil
}

func (s *syncReplica) rdir(i int, repo string) string { return filepath.Join(s.roots[i], repo+".git") }
func (s *syncReplica) URL(repo string) string         { return s.srv.URL + "/" + repo + ".git" }
func (s *syncReplica) Close()                         { s.srv.Close() }
func (s *syncReplica) StoredBytes() int64             { return dirBytes(s.roots...) }
func (s *syncReplica) ObjStats() *ObjStoreIO          { return nil }
func (s *syncReplica) Prepare(repo string) error {
	for i := range s.roots {
		if err := initBare(s.rdir(i, repo)); err != nil {
			return err
		}
	}
	return nil
}

func (s *syncReplica) lock(repo string) *sync.RWMutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.locks[repo]
	if l == nil {
		l = &sync.RWMutex{}
		s.locks[repo] = l
	}
	return l
}

// readReplica parses an optional "/r<i>" path prefix that selects which
// replica serves reads (used by the scaling study to spread clones).
func readReplica(path string, n int) (int, string) {
	var i int
	if _, err := fmt.Sscanf(path, "/r%d/", &i); err == nil && i >= 0 && i < n {
		return i, path[strings.Index(path[1:], "/")+1:]
	}
	return 0, path
}

func (s *syncReplica) handle(w http.ResponseWriter, r *http.Request) {
	ri, path := readReplica(r.URL.Path, len(s.roots))
	repo, rest, ok := repoAndRest(path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	l := s.lock(repo)
	switch {
	case rest == "info/refs" && r.Method == http.MethodGet:
		l.RLock()
		defer l.RUnlock()
		advertise(w, s.rdir(ri, repo), strings.TrimPrefix(r.URL.Query().Get("service"), "git-"))
	case rest == "git-upload-pack" && r.Method == http.MethodPost:
		l.RLock()
		defer l.RUnlock()
		serveRPC(w, r, s.rdir(ri, repo), "upload-pack")
	case rest == "git-receive-pack" && r.Method == http.MethodPost:
		s.receive(w, r, repo, l)
	default:
		http.NotFound(w, r)
	}
}

type applyResult struct {
	i   int
	out []byte
	ok  bool
}

// receive applies the push on every replica in parallel. Pushes to one repo
// are serialized so that all replicas apply them in the same order (the
// ordering guarantee a replicated design needs); reads share the lock.
func (s *syncReplica) receive(w http.ResponseWriter, r *http.Request, repo string, l *sync.RWMutex) {
	body, err := requestBody(r)
	if err != nil {
		http.Error(w, "bad body", 400)
		return
	}
	data, err := io.ReadAll(body)
	body.Close()
	if err != nil {
		http.Error(w, "bad body", 400)
		return
	}
	l.Lock()
	n := len(s.roots)
	ch := make(chan applyResult, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i > 0 {
				time.Sleep(s.latency) // simulated one-way delay to the remote replica
			}
			c := exec.Command("git", "receive-pack", "--stateless-rpc", s.rdir(i, repo))
			c.Stdin = bytes.NewReader(data)
			var out bytes.Buffer
			c.Stdout = &out
			err := c.Run()
			if i > 0 {
				time.Sleep(s.latency) // simulated one-way delay for the acknowledgement
			}
			ch <- applyResult{i, out.Bytes(), err == nil && !bytes.Contains(out.Bytes(), []byte("ng refs/"))}
		}(i)
	}
	go func() { wg.Wait(); l.Unlock() }() // lock held until every replica has applied
	var okN, got int
	var first []byte
	for got < n && okN < s.quorum {
		res := <-ch
		got++
		if res.ok {
			okN++
			if first == nil || res.i == 0 {
				first = res.out
			}
		} else if first == nil && got == n {
			first = res.out
		}
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	if okN < s.quorum && first == nil {
		http.Error(w, "quorum not reached", 503)
		return
	}
	w.Write(first)
}

// ---- (c) halyard ----

type halyard struct {
	Node   *node.Node
	Store  *CountingStore
	Faulty *storage.Faulty
	srv    *httptest.Server
	root   string
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

func newBackingStore(o sysOpts, dir string) (storage.Store, error) {
	if o.UseS3 {
		return storage.FromEnv("s3")
	}
	return storage.NewFS(dir)
}

func newHalyard(o sysOpts) (*halyard, error) {
	h := &halyard{root: filepath.Join(o.Root, "halyard")}
	base, err := newBackingStore(o, filepath.Join(h.root, "objects"))
	if err != nil {
		return nil, err
	}
	h.Faulty = storage.NewFaulty(base)
	if o.SimLatency > 0 {
		h.Faulty.AddRule(storage.Rule{Op: "*", Delay: o.SimLatency})
	}
	h.Store = newCounting(h.Faulty)
	h.Node, err = node.New(node.Config{Name: "n1", Store: h.Store, DataDir: filepath.Join(h.root, "node"), Log: quietLog})
	if err != nil {
		return nil, err
	}
	h.srv = httptest.NewServer(h.Node.Handler())
	return h, nil
}

func (h *halyard) URL(repo string) string { return h.srv.URL + "/" + repo + ".git" }
func (h *halyard) Prepare(string) error   { return nil }
func (h *halyard) Close()                 { h.srv.Close() }
func (h *halyard) StoredBytes() int64     { return dirBytes(h.root) }
func (h *halyard) ObjStats() *ObjStoreIO  { return h.Store.Snapshot() }
