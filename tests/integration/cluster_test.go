// Package integration drives real git clients against in-process storage
// nodes that share one object store.
package integration

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

var quiet = func() *slog.Logger {
	if os.Getenv("DGIT_TEST_LOG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}()

type Cluster struct {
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
	n, err := node.New(node.Config{Name: name, Store: c.Store, DataDir: c.t.TempDir(), Log: quiet})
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
