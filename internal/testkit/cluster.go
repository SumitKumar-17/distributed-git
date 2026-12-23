// Package testkit provides in-process clusters and real git clients for
// integration, concurrency and fault-injection tests.
package testkit

import (
	"context"
	"github.com/SumitKumar-17/distributed-git/internal/replication"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

var Quiet = func() *slog.Logger {
	if os.Getenv("DGIT_TEST_LOG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}()

type Cluster struct {
	// Tune, if set, adjusts every node's config before it is created.
	Tune  func(*node.Config)
	t     *testing.T
	Store storage.Store
	Nodes map[string]*node.Node
	Srv   map[string]*httptest.Server
}

func NewCluster(t *testing.T, st storage.Store, names ...string) *Cluster {
	c := &Cluster{t: t, Store: st, Nodes: map[string]*node.Node{}, Srv: map[string]*httptest.Server{}}
	for _, nm := range names {
		c.AddNode(nm)
	}
	return c
}

func (c *Cluster) AddNode(name string) *node.Node {
	cfg := node.Config{Name: name, Store: c.Store, DataDir: c.t.TempDir(), Log: Quiet}
	if c.Tune != nil {
		c.Tune(&cfg)
	}
	n, err := node.New(cfg)
	if err != nil {
		c.t.Fatal(err)
	}
	c.Nodes[name] = n
	c.Srv[name] = httptest.NewServer(n.Handler())
	c.t.Cleanup(c.Srv[name].Close)
	return n
}

func (c *Cluster) URL(nodeName, repo string) string { return c.Srv[nodeName].URL + "/" + repo + ".git" }

// Git runs git as a user in dir and returns trimmed combined output.
func Git(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func MustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := Git(t, dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// Commit writes a file and commits it, returning the new HEAD sha.
func Commit(t *testing.T, dir, file, content string) string {
	t.Helper()
	if err := os.WriteFile(dir+"/"+file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	MustGit(t, dir, "add", ".")
	MustGit(t, dir, "commit", "-qm", "add "+file)
	return MustGit(t, dir, "rev-parse", "HEAD")
}

// EnableGossip starts a UDP gossiper per node, fully meshed.
func (c *Cluster) EnableGossip(ctx context.Context) map[string]*replication.Gossiper {
	gs := map[string]*replication.Gossiper{}
	peers := map[string]string{}
	for name, n := range c.Nodes {
		nn := n
		g, err := replication.NewGossiper(name, "127.0.0.1:0", nn.HandleHint)
		if err != nil {
			c.t.Fatal(err)
		}
		go g.Run(ctx)
		nn.AttachGossip(ctx, g)
		gs[name] = g
		peers[name] = g.Addr()
	}
	for _, g := range gs {
		g.SetPeers(peers)
	}
	return gs
}

// WaitSeq waits until the node's local replica applied at least seq.
func (c *Cluster) WaitSeq(name, repo string, seq uint64, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if c.Nodes[name].Replica.LoadState(repo).AppliedSeq >= seq {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// NewClusterTuned is NewCluster with a per-node config hook applied first.
func NewClusterTuned(t *testing.T, st storage.Store, tune func(*node.Config), names ...string) *Cluster {
	c := &Cluster{t: t, Store: st, Nodes: map[string]*node.Node{}, Srv: map[string]*httptest.Server{}, Tune: tune}
	for _, nm := range names {
		c.AddNode(nm)
	}
	return c
}
