package integration

import (
	. "github.com/SumitKumar-17/distributed-git/internal/testkit"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func TestCloneFetchPushAcrossNodes(t *testing.T) {
	c := NewCluster(t, storage.NewMemory(), "n1", "n2")
	alice := t.TempDir()
	MustGit(t, alice, "init", "-q", "-b", "main")
	MustGit(t, alice, "remote", "add", "origin", c.URL("n1", "org/repo"))
	h1 := Commit(t, alice, "a.txt", "one\n")
	MustGit(t, alice, "push", "-q", "origin", "main")

	// A clone through a different node must see the push (freshness via the index).
	bob := filepath.Join(t.TempDir(), "bob")
	MustGit(t, t.TempDir(), "clone", "-q", c.URL("n2", "org/repo"), bob)
	if got := MustGit(t, bob, "rev-parse", "HEAD"); got != h1 {
		t.Fatalf("clone via n2: %s != %s", got, h1)
	}

	// Bob pushes through n2, Alice fetches through n1.
	h2 := Commit(t, bob, "b.txt", "two\n")
	MustGit(t, bob, "push", "-q", "origin", "main")
	MustGit(t, alice, "remote", "set-url", "origin", c.URL("n1", "org/repo"))
	MustGit(t, alice, "pull", "-q", "--ff-only", "origin", "main")
	if got := MustGit(t, alice, "rev-parse", "HEAD"); got != h2 {
		t.Fatalf("pull via n1: %s != %s", got, h2)
	}
	if _, err := os.Stat(filepath.Join(alice, "b.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestPushRejectedWhenBehind(t *testing.T) {
	c := NewCluster(t, storage.NewMemory(), "n1", "n2")
	a := t.TempDir()
	MustGit(t, a, "init", "-q", "-b", "main")
	MustGit(t, a, "remote", "add", "origin", c.URL("n1", "o/r"))
	Commit(t, a, "a", "1")
	MustGit(t, a, "push", "-q", "origin", "main")

	b := filepath.Join(t.TempDir(), "b")
	MustGit(t, t.TempDir(), "clone", "-q", c.URL("n2", "o/r"), b)
	Commit(t, b, "b", "2")
	MustGit(t, b, "push", "-q", "origin", "main")

	Commit(t, a, "c", "3") // diverges from b's push
	if out, err := Git(t, a, "push", "origin", "main"); err == nil {
		t.Fatalf("diverged push must be rejected:\n%s", out)
	}
}

func TestKillNodeContinueOnOtherAndRebuild(t *testing.T) {
	c := NewCluster(t, storage.NewMemory(), "n1", "n2")
	w := t.TempDir()
	MustGit(t, w, "init", "-q", "-b", "main")
	MustGit(t, w, "remote", "add", "origin", c.URL("n1", "o/r"))
	Commit(t, w, "a", "1")
	MustGit(t, w, "push", "-q", "origin", "main")

	// "Kill" n1 and destroy its disk.
	c.Nodes["n1"].SetDisabled(true)
	os.RemoveAll(c.Nodes["n1"].Replica.Dir("o/r"))
	if _, err := Git(t, w, "push", "origin", "main"); err == nil {
		// nothing to push is fine; the real check is below
	}
	MustGit(t, w, "remote", "set-url", "origin", c.URL("n2", "o/r"))
	h := Commit(t, w, "b", "2")
	MustGit(t, w, "push", "-q", "origin", "main")

	// Bring n1 back with an empty disk: it must reconstruct from object storage.
	c.Nodes["n1"].SetDisabled(false)
	out := t.TempDir()
	MustGit(t, out, "clone", "-q", c.URL("n1", "o/r"), filepath.Join(out, "x"))
	if got := MustGit(t, filepath.Join(out, "x"), "rev-parse", "HEAD"); got != h {
		t.Fatalf("rebuilt node serves %s, want %s", got, h)
	}
	lr, err := c.Nodes["n1"].Fresh(t.Context(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if err := lr.Fsck(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMetricsExposeLatencyHistograms(t *testing.T) {
	c := NewCluster(t, storage.NewMemory(), "n1")
	w := t.TempDir()
	MustGit(t, w, "init", "-q", "-b", "main")
	MustGit(t, w, "remote", "add", "origin", c.URL("n1", "o/r"))
	Commit(t, w, "a", "1")
	MustGit(t, w, "push", "-q", "origin", "main")
	resp, err := http.Get(c.Srv["n1"].URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	for _, want := range []string{
		`dgit_push_duration_seconds_count{node="n1"} 1`,
		`dgit_wal_persist_duration_seconds_count{node="n1"} 1`,
		`dgit_index_publish_duration_seconds_count{node="n1"} 1`,
		`dgit_pushes_total{node="n1"} 1`,
		`le="+Inf"`,
	} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("metrics missing %q:\n%s", want, b)
		}
	}
}
