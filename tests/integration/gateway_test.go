package integration

import (
	. "github.com/SumitKumar-17/distributed-git/internal/testkit"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/gateway"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func gatewayFor(t *testing.T, c *Cluster) (*httptest.Server, *scheduler.Registry) {
	reg := scheduler.NewRegistry(testTTL)
	for name, s := range c.Srv {
		reg.Heartbeat(scheduler.NodeInfo{Name: name, HTTPAddr: s.URL})
	}
	gw := httptest.NewServer(gateway.New(reg, Quiet))
	t.Cleanup(gw.Close)
	return gw, reg
}

func TestGatewayFailsOverWhenPreferredNodeDies(t *testing.T) {
	c := NewCluster(t, storage.NewMemory(), "n1", "n2", "n3")
	gw, reg := gatewayFor(t, c)
	url := gw.URL + "/org/app.git"

	w := t.TempDir()
	MustGit(t, w, "init", "-q", "-b", "main")
	MustGit(t, w, "remote", "add", "origin", url)
	Commit(t, w, "a", "1")
	MustGit(t, w, "push", "-q", "origin", "main")

	// Kill the preferred primary for this repo. The registry still lists it
	// as healthy (heartbeat TTL not elapsed), so the gateway must detect it.
	primary := scheduler.Rank("org/app", reg.Names())[0]
	c.Nodes[primary].SetDisabled(true)

	h := Commit(t, w, "b", "2")
	MustGit(t, w, "push", "-q", "origin", "main")
	dst := filepath.Join(t.TempDir(), "d")
	MustGit(t, t.TempDir(), "clone", "-q", url, dst)
	if got := MustGit(t, dst, "rev-parse", "HEAD"); got != h {
		t.Fatalf("got %s want %s", got, h)
	}

	// Bring the dead node back with a wiped disk; it rebuilds from the store.
	c.Nodes[primary].Wipe()
	c.Nodes[primary].SetDisabled(false)
	lr, err := c.Nodes[primary].Fresh(t.Context(), "org/app")
	if err != nil {
		t.Fatal(err)
	}
	refs, _ := lr.Refs(t.Context())
	if refs["refs/heads/main"] != h {
		t.Fatal("rebuilt node is behind")
	}
}

const testTTL = time.Hour
