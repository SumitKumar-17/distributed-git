package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func fakeNode(t *testing.T, status string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/status" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, status)
	}))
	t.Cleanup(s.Close)
	return s
}

type ovReplica struct {
	Node       string  `json:"node"`
	Held       bool    `json:"held"`
	AppliedSeq uint64  `json:"applied_seq"`
	LagSeq     *uint64 `json:"lag_seq"`
	Reachable  bool    `json:"reachable"`
}

type ovResp struct {
	Nodes []map[string]any `json:"nodes"`
	Repos []struct {
		Repo     string      `json:"repo"`
		LastSeq  uint64      `json:"last_seq"`
		Replicas []ovReplica `json:"replicas"`
	} `json:"repos"`
	Store struct {
		Objects        int   `json:"objects"`
		Bytes          int64 `json:"bytes"`
		BytesTruncated bool  `json:"bytes_truncated"`
	} `json:"store"`
}

func getOverview(t *testing.T, c *Coordinator) ovResp {
	t.Helper()
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/overview", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var o ovResp
	if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOverviewListsEveryNodeAndStoreBytes(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	idx := `{"version":1,"repo":"org/r","last_seq":10,"frontier":0,"entries":[],"refs":{}}`
	st.Put(ctx, "repos/org/r/index.json", []byte(idx))
	st.Put(ctx, "repos/org/r/wal/1", []byte("12345"))
	want := int64(len(idx) + 5)

	holder := fakeNode(t, `{"repos":[{"repo":"org/r","applied_seq":7}],"stats":{"lag_last_ns":5,"lag_avg_ns":9}}`)
	empty := fakeNode(t, `{"repos":[]}`)
	dead := fakeNode(t, `{}`)
	dead.Close() // registered but unreachable

	now := time.Now()
	reg := scheduler.NewRegistry(time.Minute)
	reg.Now = func() time.Time { return now }
	reg.Heartbeat(scheduler.NodeInfo{Name: "a-holder", HTTPAddr: holder.URL})
	reg.Heartbeat(scheduler.NodeInfo{Name: "b-empty", HTTPAddr: empty.URL})
	reg.Heartbeat(scheduler.NodeInfo{Name: "c-dead", HTTPAddr: dead.URL})
	reg.Now = func() time.Time { return now.Add(2 * time.Minute) } // all unhealthy now
	reg.Heartbeat(scheduler.NodeInfo{Name: "d-fresh", HTTPAddr: empty.URL})

	c := New(reg, st)
	o := getOverview(t, c)
	if len(o.Repos) != 1 || len(o.Repos[0].Replicas) != 4 {
		t.Fatalf("want 1 repo with 4 replicas, got %+v", o.Repos)
	}
	by := map[string]ovReplica{}
	for _, r := range o.Repos[0].Replicas {
		by[r.Node] = r
	}
	h := by["a-holder"]
	if !h.Held || h.AppliedSeq != 7 || h.LagSeq == nil || *h.LagSeq != 3 || !h.Reachable {
		t.Fatalf("holder: %+v", h)
	}
	e := by["b-empty"]
	if e.Held || e.AppliedSeq != 0 || e.LagSeq != nil || !e.Reachable {
		t.Fatalf("empty node: %+v", e)
	}
	d := by["c-dead"]
	if d.Held || d.LagSeq != nil || d.Reachable {
		t.Fatalf("dead node: %+v", d)
	}
	if o.Store.Objects != 2 || o.Store.Bytes != want || o.Store.BytesTruncated {
		t.Fatalf("store: %+v want bytes %d", o.Store, want)
	}
	// Node status is passed through unchanged.
	found := false
	for _, n := range o.Nodes {
		if n["name"] == "a-holder" {
			s := n["status"].(map[string]any)["stats"].(map[string]any)
			found = s["lag_last_ns"].(float64) == 5 && s["lag_avg_ns"].(float64) == 9
		}
	}
	if !found {
		t.Fatal("node status stats not passed through")
	}
}

func TestStoreStatsCachedAndTruncated(t *testing.T) {
	ctx := context.Background()
	st := storage.NewMemory()
	st.Put(ctx, "repos/x/a", []byte("abc"))
	var s storeStats
	r := s.get(st, []string{"repos/x/a"}, time.Second)
	if !r.Valid || r.Bytes != 3 {
		t.Fatalf("%+v", r)
	}
	st.Put(ctx, "repos/x/b", []byte("defg"))
	r = s.get(st, []string{"repos/x/a", "repos/x/b"}, time.Second)
	if r.Bytes != 3 { // cached within the TTL
		t.Fatalf("expected cached value, got %+v", r)
	}
	var keys []string
	for i := 0; i < statsMaxObjects+5; i++ {
		keys = append(keys, "repos/x/a")
	}
	var s2 storeStats
	r = s2.get(st, keys, 5*time.Second)
	if !r.Truncated || r.Bytes != 3*statsMaxObjects {
		t.Fatalf("%+v", r)
	}
}
