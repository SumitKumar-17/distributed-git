package faultinjection

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/compaction"
	"github.com/SumitKumar-17/distributed-git/internal/gateway"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/replication"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
)

func gatewayFor(h *H) *httptest.Server {
	reg := scheduler.NewRegistry(time.Hour)
	for name, s := range h.C.Srv {
		reg.Heartbeat(scheduler.NodeInfo{Name: name, HTTPAddr: s.URL})
	}
	gw := httptest.NewServer(gateway.New(reg, testkit.Quiet))
	h.t.Cleanup(gw.Close)
	return gw
}

func cloneOK(h *H, url string) error {
	_, err := testkit.Git(h.t, h.t.TempDir(), "clone", "-q", url, filepath.Join(h.t.TempDir(), "c"))
	return err
}

// 1. A node crashes while a push is in flight.
func TestS01NodeCrashDuringPush(t *testing.T) {
	h := newH(t, 1, "node crash during push",
		"The interrupted push is either not published or published exactly once; a retry through another node succeeds without duplicating it; the crashed node recovers after restart (stale ref locks are cleaned).",
		"n1", "n2")
	seed := seedRepo(h, "n1")
	// Slow the index CAS so the crash lands between upload and publication.
	h.F.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json", Delay: 400 * time.Millisecond, Times: 1})
	seed.Commit()
	done := make(chan error, 1)
	go func() { _, _, err := seed.Push(); done <- err }()
	time.Sleep(150 * time.Millisecond)
	h.C.Nodes["n1"].SetDisabled(true)
	h.C.Srv["n1"].CloseClientConnections()
	// Residue of a killed process: a leftover lock file in the local repo.
	os.WriteFile(filepath.Join(h.C.Nodes["n1"].Replica.Dir(h.Repo), "refs", "heads", "main.lock"), nil, 0o644)
	if err := <-done; err == nil {
		t.Fatal("push should have failed from the client's point of view")
	}
	seed.SetURL(h.C.URL("n2", h.Repo))
	if _, out, err := seed.Push(); err != nil {
		t.Fatalf("retry via n2: %v\n%s", err, out)
	}
	h.C.Nodes["n1"].SetDisabled(false)
	seed.SetURL(h.C.URL("n1", h.Repo))
	h.Recover(func() error { _, _, err := seed.CommitPush(); return err })
	h.Verify(-1)
	h.Done("interrupted push retried via a healthy node; restarted node cleaned its stale lock and accepted writes")
}

// 2. Objects are uploaded but the index publication fails.
func TestS02UploadOKIndexPublishFails(t *testing.T) {
	h := newHTuned(t, 2, "upload succeeds, index publication fails",
		"The push fails cleanly, no ref changes, orphaned objects are unreachable and collectable; a retry after the fault clears succeeds.",
		func(c *node.Config) { c.Index = index.Options{MaxAttempts: 3, BaseBackoff: time.Millisecond} }, "n1")
	c := seedRepo(h, "n1")
	before, _, _ := index.Load(context.Background(), h.Mem, h.Repo)
	h.F.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json"}) // always fails
	c.Commit()
	if _, _, err := c.Push(); err == nil {
		t.Fatal("push must fail while the index cannot be published")
	}
	mid, _, _ := index.Load(context.Background(), h.Mem, h.Repo)
	if mid.LastSeq != before.LastSeq {
		t.Fatalf("failed push changed the index: %d -> %d", before.LastSeq, mid.LastSeq)
	}
	h.F.ClearRules()
	h.Recover(func() error { _, _, err := c.Push(); return err })
	// Orphans from the failed attempt are collected, live objects are not.
	comp := &compaction.Compactor{Store: h.Mem, Replica: h.C.Nodes["n1"].Replica, Node: "gc", Log: testkit.Quiet, Unsafe: true}
	n, err := comp.Collect(context.Background(), h.Repo, 0)
	if err != nil || n == 0 {
		t.Fatalf("expected orphan collection, got %d %v", n, err)
	}
	h.Verify(2)
	h.Done(fmt.Sprintf("failed push left the index untouched; %d orphan objects collected; retry succeeded", n))
}

// 3. The index is published but the gateway dies before answering.
func TestS03PublishedButGatewayDiesBeforeResponding(t *testing.T) {
	h := newH(t, 3, "index published, gateway crashes before responding",
		"The client sees a failure, a retry is recognised as already applied: exactly one WAL entry for the push.", "n1", "n2")
	gw := gatewayFor(h)
	var once sync.Once
	var crashed bool
	crashy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && filepath.Base(r.URL.Path) == "git-receive-pack" {
			crash := false
			once.Do(func() { crash = true; crashed = true })
			if crash {
				gw.Config.Handler.ServeHTTP(httptest.NewRecorder(), r) // push is published, response discarded
				hj, _ := w.(http.Hijacker)
				conn, _, _ := hj.Hijack()
				conn.Close()
				return
			}
		}
		gw.Config.Handler.ServeHTTP(w, r)
	}))
	defer crashy.Close()
	c := h.NewClient(crashy.URL + "/" + h.Repo + ".git")
	c.Commit()
	// Depending on connection reuse, libcurl either surfaces the dropped
	// response as an error or transparently resends the POST. Both paths must
	// leave exactly one WAL entry: the node recognises the replayed update.
	_, _, firstErr := c.Push()
	if !crashed {
		t.Fatal("fault was not injected")
	}
	h.Recover(func() error { _, _, err := c.Push(); return err })
	idx := h.Verify(1)
	h.Done(fmt.Sprintf("one WAL entry after dropped response (client saw error: %v, last_seq=%d)", firstErr != nil, idx.LastSeq))
}

// 4. Two concurrent pushes update the same branch.
func TestS04ConcurrentSameBranch(t *testing.T) {
	h := newH(t, 4, "two concurrent pushes to the same branch",
		"Exactly one push wins per round; the loser is rejected, rebases and succeeds; no acknowledged commit is lost.", "n1", "n2")
	seed := seedRepo(h, "n1")
	const rounds = 12
	rejected := 0
	for r := 0; r < rounds; r++ {
		a := h.NewClient(h.C.URL("n1", h.Repo))
		b := h.NewClient(h.C.URL("n2", h.Repo))
		for _, c := range []*Client{a, b} {
			testkit.MustGit(t, c.Dir, "pull", "-q", "origin", "main")
			c.Commit()
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		start := make(chan struct{})
		for i, c := range []*Client{a, b} {
			wg.Add(1)
			go func(i int, c *Client) {
				defer wg.Done()
				<-start
				_, _, errs[i] = c.Push()
			}(i, c)
		}
		close(start)
		wg.Wait()
		wins := 0
		for i, e := range errs {
			if e == nil {
				wins++
			} else {
				rejected++
				loser := []*Client{a, b}[i]
				testkit.MustGit(t, loser.Dir, "pull", "-q", "--rebase", "origin", "main")
				if _, out, err := loser.Push(); err != nil {
					t.Fatalf("loser could not push after rebase: %v\n%s", err, out)
				}
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: want exactly one winner, got %d", r, wins)
		}
	}
	_ = seed
	h.Verify(1 + 2*rounds)
	h.Done(fmt.Sprintf("%d rounds, one winner each, %d losers rejected then rebased and accepted", rounds, rejected))
}

// 5. Gossip packets are lost.
func TestS05GossipLost(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := newH(t, 5, "gossip packets lost", "Replicas converge through anti-entropy alone, and reads stay fresh.", "n1", "n2")
	gs := h.C.EnableGossip(ctx)
	gs["n2"].SetFaults(1, 0, 0)
	c := seedRepo(h, "n1")
	testkit.MustGit(t, t.TempDir(), "clone", "-q", h.C.URL("n2", h.Repo), filepath.Join(t.TempDir(), "x")) // materialize on n2
	go h.C.Nodes["n2"].RunAntiEntropy(ctx, 40*time.Millisecond)
	for i := 0; i < 5; i++ {
		c.CommitPush()
	}
	h.Recover(func() error {
		if h.C.Nodes["n2"].Replica.LoadState(h.Repo).AppliedSeq < 6 {
			return errors.New("n2 behind")
		}
		return nil
	})
	if gs["n2"].Dropped.Load() == 0 {
		t.Fatal("no datagrams were dropped")
	}
	h.Verify(6)
	h.Done(fmt.Sprintf("n2 dropped %d datagrams and still converged via anti-entropy", gs["n2"].Dropped.Load()))
}

// 6. Gossip packets arrive out of order.
func TestS06GossipOutOfOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := newH(t, 6, "gossip packets out of order", "Heavy reordering never regresses a replica; it converges to the latest sequence.", "n1", "n2")
	gs := h.C.EnableGossip(ctx)
	gs["n2"].SetFaults(0, 0, 120*time.Millisecond) // random per-packet delay reorders
	c := seedRepo(h, "n1")
	testkit.MustGit(t, t.TempDir(), "clone", "-q", h.C.URL("n2", h.Repo), filepath.Join(t.TempDir(), "x"))
	for i := 0; i < 10; i++ {
		c.CommitPush()
	}
	h.Recover(func() error {
		if h.C.Nodes["n2"].Replica.LoadState(h.Repo).AppliedSeq < 11 {
			return errors.New("n2 behind")
		}
		return nil
	})
	// Replay old hints in a scrambled order, as a reordering network would.
	for _, seq := range []uint64{11, 5, 8, 11, 3} {
		gs["n1"].Broadcast(replication.Hint{Repo: h.Repo, Seq: seq})
		time.Sleep(5 * time.Millisecond)
	}
	h.Recover(func() error {
		if gs["n2"].Stale.Load() < 2 {
			return errors.New("reordered hints not yet processed")
		}
		return nil
	})
	if got := h.C.Nodes["n2"].Replica.LoadState(h.Repo).AppliedSeq; got != 11 {
		t.Fatalf("reordered hints moved n2 to seq %d", got)
	}
	h.Verify(11)
	h.Done(fmt.Sprintf("n2 saw %d stale and %d duplicate hints, converged to seq 11", gs["n2"].Stale.Load(), gs["n2"].Duplicates.Load()))
}

// 7. A replica is offline during multiple pushes.
func TestS07ReplicaOfflineDuringPushes(t *testing.T) {
	h := newH(t, 7, "replica offline during multiple pushes", "On return the replica catches up incrementally (no rebuild) and serves the latest commit.", "n1", "n2")
	c := seedRepo(h, "n1")
	testkit.MustGit(t, t.TempDir(), "clone", "-q", h.C.URL("n2", h.Repo), filepath.Join(t.TempDir(), "x"))
	h.C.Nodes["n2"].SetDisabled(true)
	for i := 0; i < 6; i++ {
		c.CommitPush()
	}
	h.C.Nodes["n2"].SetDisabled(false)
	before := h.C.Nodes["n2"].Stats.Rebuilds.Load()
	h.Recover(func() error { return cloneOK(h, h.C.URL("n2", h.Repo)) })
	if h.C.Nodes["n2"].Stats.Rebuilds.Load() != before {
		t.Fatal("catch up should be incremental, not a rebuild")
	}
	if h.C.Nodes["n2"].Replica.LoadState(h.Repo).AppliedSeq != 7 {
		t.Fatal("n2 not at seq 7")
	}
	h.Verify(7)
	h.Done("n2 applied 6 missed entries incrementally on first read")
}

// 8. A replica returns with stale local state after the log was compacted and collected.
func TestS08StaleReplicaAfterCompaction(t *testing.T) {
	h := newH(t, 8, "replica returns with stale local state", "The stale replica recovers (incrementally via a compaction pointer or by rebuild) and serves the latest commit.", "n1", "n2")
	c := seedRepo(h, "n1")
	testkit.MustGit(t, t.TempDir(), "clone", "-q", h.C.URL("n2", h.Repo), filepath.Join(t.TempDir(), "x"))
	h.C.Nodes["n2"].SetDisabled(true)
	for i := 0; i < 12; i++ {
		c.CommitPush()
	}
	comp := &compaction.Compactor{Store: h.Mem, Replica: h.C.Nodes["n1"].Replica, Node: "n1", Log: testkit.Quiet, MinMerge: 2, BaseBytes: 1 << 20, Unsafe: true}
	res, err := comp.Compact(context.Background(), h.Repo)
	if err != nil || res.Skipped {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := comp.Collect(context.Background(), h.Repo, 0); err != nil {
		t.Fatal(err)
	}
	c.CommitPush()
	h.C.Nodes["n2"].SetDisabled(false)
	h.Recover(func() error { return cloneOK(h, h.C.URL("n2", h.Repo)) })
	h.Verify(14)
	h.Done(fmt.Sprintf("log compacted (%d merges) and collected while n2 was away; n2 converged", res.Merges))
}

// 9. A local Git repository becomes corrupted.
func TestS09LocalRepoCorrupted(t *testing.T) {
	h := newH(t, 9, "local repository corrupted", "A scrub detects the damage and rebuilds the repository from object storage; clones succeed afterwards.", "n1")
	c := seedRepo(h, "n1")
	for i := 0; i < 3; i++ {
		c.CommitPush()
	}
	n := h.C.Nodes["n1"]
	packs, _ := filepath.Glob(filepath.Join(n.Replica.Dir(h.Repo), "objects", "pack", "*.pack"))
	if len(packs) == 0 {
		t.Fatal("no packs to corrupt")
	}
	for _, p := range packs { // git packs are read-only; bit-rot ignores that
		os.Chmod(p, 0o644)
		if err := os.WriteFile(p, []byte("corrupt"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	rebuilt, err := n.Scrub(context.Background(), h.Repo)
	if err != nil || !rebuilt {
		t.Fatalf("scrub: rebuilt=%v err=%v", rebuilt, err)
	}
	h.rec.RecoveryMS = float64(time.Since(start).Microseconds()) / 1000
	if err := cloneOK(h, h.C.URL("n1", h.Repo)); err != nil {
		t.Fatal(err)
	}
	h.Verify(4)
	h.Done("scrub found corrupt packs, rebuilt from object storage")
}

// 10. Compaction crashes halfway.
func TestS10CompactionCrashHalfway(t *testing.T) {
	h := newH(t, 10, "compaction crashes halfway", "Index is unchanged by the crashed compaction, the repo stays fully usable, and a retry completes.", "n1")
	c := seedRepo(h, "n1")
	for i := 0; i < 9; i++ {
		c.CommitPush()
	}
	before, _, _ := index.Load(context.Background(), h.Mem, h.Repo)
	comp := &compaction.Compactor{Store: h.F, Replica: h.C.Nodes["n1"].Replica, Node: "n1", Log: testkit.Quiet, MinMerge: 2, BaseBytes: 1 << 20, Unsafe: true}
	// Die after the merged entry and pack are uploaded, before the index CAS.
	rule := h.F.AddRule(storage.Rule{Op: "putif", KeyContains: "index.json", Times: 1})
	_ = rule
	if _, err := comp.Compact(context.Background(), h.Repo); err == nil {
		t.Fatal("compaction should have crashed")
	}
	after, _, _ := index.Load(context.Background(), h.Mem, h.Repo)
	if after.LastSeq != before.LastSeq || len(after.Entries) != len(before.Entries) {
		t.Fatal("crashed compaction altered the index")
	}
	if err := cloneOK(h, h.C.URL("n1", h.Repo)); err != nil {
		t.Fatal(err)
	}
	h.F.ClearRules()
	h.Recover(func() error { _, err := comp.Compact(context.Background(), h.Repo); return err })
	done, _, _ := index.Load(context.Background(), h.Mem, h.Repo)
	if len(done.Entries) >= len(before.Entries) {
		t.Fatalf("retry did not compact: %d -> %d pointers", len(before.Entries), len(done.Entries))
	}
	c.CommitPush()
	h.Verify(11)
	h.Done(fmt.Sprintf("crash left index intact; retry merged %d pointers into %d", len(before.Entries), len(done.Entries)))
}

// 11. Object storage becomes temporarily unavailable.
func TestS11ObjectStoreOutage(t *testing.T) {
	h := newHTuned(t, 11, "object storage temporarily unavailable",
		"Writes fail cleanly (no partial state) and reads fail closed rather than serving unverified data; after the outage everything works and no acknowledged commit is lost.",
		func(c *node.Config) { c.Index = index.Options{MaxAttempts: 3, BaseBackoff: time.Millisecond} }, "n1")
	c := seedRepo(h, "n1")
	c.CommitPush()
	h.F.SetDown(true)
	c.Commit()
	if _, _, err := c.Push(); err == nil {
		t.Fatal("push must fail during an outage")
	}
	if err := cloneOK(h, h.C.URL("n1", h.Repo)); err == nil {
		t.Fatal("reads must fail closed when freshness cannot be verified")
	}
	h.F.SetDown(false)
	h.Recover(func() error { _, _, err := c.Push(); return err })
	if err := cloneOK(h, h.C.URL("n1", h.Repo)); err != nil {
		t.Fatal(err)
	}
	h.Verify(3)
	h.Done("writes failed cleanly, reads failed closed, full recovery after outage")
}

// 12. Two gateways concurrently attempt reference publication.
func TestS12TwoGatewaysConcurrent(t *testing.T) {
	h := newH(t, 12, "two gateways publish concurrently", "Same branch: exactly one wins. Distinct branches: all succeed with a dense sequence.", "n1", "n2", "n3")
	gw1, gw2 := gatewayFor(h), gatewayFor(h)
	seed := h.NewClient(gw1.URL + "/" + h.Repo + ".git")
	seed.Commit()
	if _, out, err := seed.Push(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Same branch through two gateways.
	a, b := h.NewClient(gw1.URL+"/"+h.Repo+".git"), h.NewClient(gw2.URL+"/"+h.Repo+".git")
	for _, c := range []*Client{a, b} {
		testkit.MustGit(t, c.Dir, "pull", "-q", "origin", "main")
		c.Commit()
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	go func() {}()
	for i, c := range []*Client{a, b} {
		wg.Add(1)
		go func(i int, c *Client) { defer wg.Done(); _, _, errs[i] = c.Push() }(i, c)
	}
	wg.Wait()
	wins := 0
	for _, e := range errs {
		if e == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("same-branch race through two gateways: %d winners", wins)
	}
	// Distinct branches in parallel.
	base := testkit.MustGit(t, a.Dir, "rev-parse", "origin/main")
	_ = base
	var bw sync.WaitGroup
	for i := 0; i < 8; i++ {
		bw.Add(1)
		go func(i int) {
			defer bw.Done()
			gw := []*httptest.Server{gw1, gw2}[i%2]
			c := h.NewClient(gw.URL + "/" + h.Repo + ".git")
			testkit.MustGit(t, c.Dir, "pull", "-q", "origin", "main")
			testkit.Commit(t, c.Dir, fmt.Sprintf("br%d", i), "x")
			if out, err := testkit.Git(t, c.Dir, "push", "origin", fmt.Sprintf("HEAD:refs/heads/b%d", i)); err != nil {
				t.Errorf("branch %d: %v\n%s", i, err, out)
			}
		}(i)
	}
	bw.Wait()
	// The winner of the same-branch race was acknowledged.
	for i, e := range errs {
		if e == nil {
			sha := testkit.MustGit(t, []*Client{a, b}[i].Dir, "rev-parse", "HEAD")
			h.Ack(sha)
		}
	}
	h.Verify(1 + 1 + 8)
	h.Done("same-branch race had one winner; 8 parallel branch creations all published")
}
