package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/compaction"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/replication"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
	"net/http/httptest"
)

func mkScenario(label, system string, params map[string]any, sim bool, reps []map[string]float64, seed uint64, note string) ScenarioRun {
	s := ScenarioRun{Label: label, System: system, Params: params, Simulated: sim, Note: note, Summary: summarizeMetrics(reps, seed)}
	for _, r := range reps {
		m := map[string]any{}
		for k, v := range r {
			m[k] = v
		}
		s.Reps = append(s.Reps, m)
	}
	return s
}

// ---- WAL persistence ----

// walScenario times the two halves of an acknowledged push at the storage
// layer: staging (upload pack + WAL entry) and publication (index read + CAS).
// Payloads are random bytes, not valid packs: the WAL layer does not inspect
// them, so this isolates object store cost from git cost.
func walScenario(c *runCfg, lat time.Duration, size, n int) (ScenarioRun, error) {
	var reps []map[string]float64
	for r := -c.warmup; r < c.reps; r++ {
		root, err := os.MkdirTemp(c.workdir, "wal-")
		if err != nil {
			return ScenarioRun{}, err
		}
		m, err := walRep(root, lat, size, n, c.seed, r)
		os.RemoveAll(root)
		if err != nil {
			return ScenarioRun{}, err
		}
		if r >= 0 {
			reps = append(reps, m)
		}
	}
	label := fmt.Sprintf("wal-%dKiB", size>>10)
	if lat > 0 {
		label += fmt.Sprintf("-sim%gms", float64(lat)/float64(time.Millisecond))
	}
	return mkScenario(label, "halyard", map[string]any{"payload_bytes": size, "commits_per_rep": n, "sim_store_latency_ms": float64(lat) / float64(time.Millisecond), "backend": c.backendName()}, lat > 0, reps, c.seed,
		"Storage-layer cost of an acknowledged push: wal.Stage (pack + entry PUT) then index.Publish (index GET + CAS PUT). Payload is random bytes."), nil
}

func walRep(root string, lat time.Duration, size, n int, seed uint64, rep int) (map[string]float64, error) {
	base, err := (sysOpts{UseS3: false}).backing(filepath.Join(root, "obj"))
	if err != nil {
		return nil, err
	}
	f := storage.NewFaulty(base)
	if lat > 0 {
		f.AddRule(storage.Rule{Op: "*", Delay: lat})
	}
	cs := newCounting(f)
	g := newGen(seed, fmt.Sprintf("wal/%d/%d", size, rep))
	ctx := context.Background()
	var stage, pub, total []float64
	prev := wal.ZeroSHA
	for i := 0; i < n; i++ {
		payload := g.random(size)
		next := fmt.Sprintf("%040x", i+1)
		id := fmt.Sprintf("push-%d-%d", rep, i)
		up := []wal.RefUpdate{{Ref: "refs/heads/main", Old: prev, New: next}}
		t0 := time.Now()
		e, err := wal.Stage(ctx, cs, "bench/wal", id, "bench", payload, up)
		if err != nil {
			return nil, err
		}
		t1 := time.Now()
		if _, err := index.Publish(ctx, cs, e, index.Options{Node: "bench"}); err != nil {
			return nil, err
		}
		t2 := time.Now()
		stage, pub, total = append(stage, ms(t1.Sub(t0))), append(pub, ms(t2.Sub(t1))), append(total, ms(t2.Sub(t0)))
		prev = next
	}
	m := map[string]float64{}
	for name, xs := range map[string][]float64{"stage": stage, "publish": pub, "total": total} {
		m[name+"_p50_ms"], m[name+"_p95_ms"], m[name+"_p99_ms"] = pct(xs, 50), pct(xs, 95), pct(xs, 99)
	}
	s := cs.Snapshot()
	m["bytes_up_per_commit"] = float64(s.BytesUp) / float64(n)
	m["bytes_down_per_commit"] = float64(s.BytesDown) / float64(n)
	return m, nil
}

func (o sysOpts) backing(dir string) (storage.Store, error) { return newBackingStore(o, dir) }

// ---- multi-node replication lag ----

type cluster struct {
	store  *CountingStore
	nodes  []*node.Node
	srvs   []*httptest.Server
	cancel context.CancelFunc
}

func (cl *cluster) close() {
	cl.cancel()
	for _, s := range cl.srvs {
		s.Close()
	}
}

func newCluster(root string, count int, rules []storage.Rule, gossip bool, ae time.Duration, s3 bool) (*cluster, error) {
	base, err := newBackingStore(sysOpts{UseS3: s3}, filepath.Join(root, "obj"))
	if err != nil {
		return nil, err
	}
	f := storage.NewFaulty(base)
	for _, r := range rules {
		f.AddRule(r)
	}
	st := newCounting(f)
	ctx, cancel := context.WithCancel(context.Background())
	cl := &cluster{cancel: cancel, store: st}
	peers := map[string]string{}
	var gs []*replication.Gossiper
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("n%d", i+1)
		n, err := node.New(node.Config{Name: name, Store: st, DataDir: filepath.Join(root, name), Log: quietLog})
		if err != nil {
			cancel()
			return nil, err
		}
		cl.nodes = append(cl.nodes, n)
		cl.srvs = append(cl.srvs, httptest.NewServer(n.Handler()))
		if gossip {
			g, err := replication.NewGossiper(name, "127.0.0.1:0", n.HandleHint)
			if err != nil {
				cancel()
				return nil, err
			}
			go g.Run(ctx)
			n.AttachGossip(ctx, g)
			peers[name] = g.Addr()
			gs = append(gs, g)
		}
		if ae > 0 && i > 0 {
			go n.RunAntiEntropy(ctx, ae)
		}
	}
	for _, g := range gs {
		g.SetPeers(peers)
	}
	return cl, nil
}

func replicationScenario(c *runCfg, label string, lat time.Duration, gossip bool, ae time.Duration, rounds int, src string) (ScenarioRun, error) {
	var reps []map[string]float64
	for r := -c.warmup; r < c.reps; r++ {
		m, err := replicationRep(c, lat, gossip, ae, rounds, src, r)
		if err != nil {
			return ScenarioRun{}, fmt.Errorf("replication %s rep %d: %w", label, r, err)
		}
		if r >= 0 {
			reps = append(reps, m)
		}
	}
	return mkScenario(label, "halyard", map[string]any{"nodes": 3, "pushes_per_rep": rounds, "gossip": gossip,
		"anti_entropy_ms": float64(ae) / float64(time.Millisecond), "sim_store_latency_ms": float64(lat) / float64(time.Millisecond), "backend": c.backendName()},
		lat > 0, reps, c.seed,
		"Lag = time from the push being acknowledged by n1 until n2 and n3 have applied the same sequence number (poll resolution about 0.25 ms). All nodes share one process and one object store."), nil
}

func replicationRep(c *runCfg, lat time.Duration, gossip bool, ae time.Duration, rounds int, src string, rep int) (map[string]float64, error) {
	root, err := os.MkdirTemp(c.workdir, "repl-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	var rules []storage.Rule
	if lat > 0 {
		rules = append(rules, storage.Rule{Op: "*", Delay: lat})
	}
	cl, err := newCluster(root, 3, rules, gossip, ae, c.s3)
	if err != nil {
		return nil, err
	}
	defer cl.close()
	repo := fmt.Sprintf("bench/lag-%d-%d", rep, time.Now().UnixNano())
	url := func(i int) string { return cl.srvs[i].URL + "/" + repo + ".git" }
	work := filepath.Join(root, "work")
	if err := copyTree(src, work); err != nil {
		return nil, err
	}
	mustGit(work, "remote", "add", "origin", url(0))
	if _, _, err := git(work, "push", "-q", "origin", "main"); err != nil {
		return nil, err
	}
	for i := 1; i < 3; i++ { // materialize the repo on the other nodes so they track it
		if _, _, err := git(root, "clone", "-q", "--bare", url(i), filepath.Join(root, fmt.Sprintf("c%d", i))); err != nil {
			return nil, err
		}
	}
	g := newGen(c.seed, fmt.Sprintf("lag/%d", rep))
	var lags []float64
	timeouts := 0
	for k := 0; k < rounds; k++ {
		if err := writeFile(work, fmt.Sprintf("lag/%04d.txt", k), g.text(1<<10)); err != nil {
			return nil, err
		}
		if err := commitAll(work, "lag", 7000+k); err != nil {
			return nil, err
		}
		if _, _, err := git(work, "push", "-q", "origin", "main"); err != nil {
			return nil, err
		}
		ack := time.Now()
		seq := cl.nodes[0].Replica.LoadState(repo).AppliedSeq
		for i := 1; i < 3; i++ {
			deadline := ack.Add(10 * time.Second)
			for cl.nodes[i].Replica.LoadState(repo).AppliedSeq < seq {
				if time.Now().After(deadline) {
					timeouts++
					break
				}
				time.Sleep(250 * time.Microsecond)
			}
			lags = append(lags, ms(time.Since(ack)))
		}
	}
	m := map[string]float64{"lag_p50_ms": pct(lags, 50), "lag_p95_ms": pct(lags, 95), "lag_p99_ms": pct(lags, 99), "lag_max_ms": pct(lags, 100), "timeouts": float64(timeouts)}
	if cnt := cl.nodes[1].Stats.LagCount.Load(); cnt > 0 {
		m["node_reported_lag_mean_ms"] = float64(cl.nodes[1].Stats.LagSumNanos.Load()) / float64(cnt) / 1e6
	}
	return m, nil
}

// ---- recovery ----

// pushHistory pushes the base repo and then entries-1 small commits, one push
// each, so a halyard repo ends with exactly `entries` WAL entries.
func pushHistory(root, src, url string, entries int, seed uint64) error {
	work := filepath.Join(root, "hist")
	if err := copyTree(src, work); err != nil {
		return err
	}
	mustGit(work, "remote", "add", "origin", url)
	if _, _, err := git(work, "push", "-q", "origin", "main"); err != nil {
		return err
	}
	g := newGen(seed, "recovery/hist")
	for i := 1; i < entries; i++ {
		if err := writeFile(work, fmt.Sprintf("h/%05d.txt", i), g.text(1<<10)); err != nil {
			return err
		}
		if err := commitAll(work, "h", 9000+i); err != nil {
			return err
		}
		if _, _, err := git(work, "push", "-q", "origin", "main"); err != nil {
			return err
		}
	}
	return nil
}

func recoveryHalyard(c *runCfg, src string, entries int, lat time.Duration) (ScenarioRun, error) {
	var reps []map[string]float64
	for r := -c.warmup; r < c.reps; r++ {
		root, err := os.MkdirTemp(c.workdir, "rec-")
		if err != nil {
			return ScenarioRun{}, err
		}
		m, err := func() (map[string]float64, error) {
			defer os.RemoveAll(root)
			h, err := newHalyard(sysOpts{Root: root, UseS3: c.s3})
			if err != nil {
				return nil, err
			}
			defer h.Close()
			repo := fmt.Sprintf("bench/rec-%d-%d", r, time.Now().UnixNano())
			if err := pushHistory(root, src, h.URL(repo), entries, c.seed); err != nil {
				return nil, err
			}
			// Latency is injected only for the recovery itself, not for setup.
			if lat > 0 {
				h.Faulty.AddRule(storage.Rule{Op: "*", Delay: lat})
			}
			ctx := context.Background()
			before := h.Store.Snapshot()
			if err := h.Node.Replica.Evict(repo); err != nil {
				return nil, err
			}
			t := time.Now()
			if _, _, err := h.Node.Replica.Rebuild(ctx, repo); err != nil {
				return nil, err
			}
			rebuild := ms(time.Since(t))
			after := h.Store.Snapshot()
			if err := h.Node.Replica.Evict(repo); err != nil {
				return nil, err
			}
			_, d, err := git(root, "clone", "-q", "--bare", h.URL(repo), filepath.Join(root, "afterloss"))
			if err != nil {
				return nil, err
			}
			return map[string]float64{"rebuild_ms": rebuild, "first_clone_after_loss_ms": ms(d),
				"rebuild_objstore_down_mb": mb(after.BytesDown - before.BytesDown)}, nil
		}()
		if err != nil {
			return ScenarioRun{}, err
		}
		if r >= 0 {
			reps = append(reps, m)
		}
	}
	label := fmt.Sprintf("recovery-halyard-%d-entries", entries)
	if lat > 0 {
		label += fmt.Sprintf("-sim%gms", float64(lat)/float64(time.Millisecond))
	}
	return mkScenario(label, "halyard", map[string]any{"wal_entries": entries, "sim_store_latency_ms": float64(lat) / float64(time.Millisecond), "compacted": false, "backend": c.backendName()},
		lat > 0, reps, c.seed,
		"Local repo deleted, then rebuilt from object storage alone by replaying every WAL entry (no snapshot: compaction is not part of this run). rebuild_ms excludes HTTP and client cost; first_clone_after_loss_ms includes them."), nil
}

func recoverySyncReplica(c *runCfg, src string, entries int) (ScenarioRun, error) {
	var reps []map[string]float64
	for r := -c.warmup; r < c.reps; r++ {
		root, err := os.MkdirTemp(c.workdir, "rec-")
		if err != nil {
			return ScenarioRun{}, err
		}
		m, err := func() (map[string]float64, error) {
			defer os.RemoveAll(root)
			s, err := newSyncReplica(sysOpts{Root: root, Replicas: 3, Quorum: "all"})
			if err != nil {
				return nil, err
			}
			defer s.Close()
			repo := fmt.Sprintf("bench/rec-%d-%d", r, time.Now().UnixNano())
			if err := s.Prepare(repo); err != nil {
				return nil, err
			}
			if err := pushHistory(root, src, s.URL(repo), entries, c.seed); err != nil {
				return nil, err
			}
			if err := os.RemoveAll(s.rdir(1, repo)); err != nil {
				return nil, err
			}
			_, d, err := git(root, "clone", "-q", "--bare", "file://"+s.rdir(2, repo), s.rdir(1, repo))
			if err != nil {
				return nil, err
			}
			return map[string]float64{"rebuild_ms": ms(d)}, nil
		}()
		if err != nil {
			return ScenarioRun{}, err
		}
		if r >= 0 {
			reps = append(reps, m)
		}
	}
	return mkScenario(fmt.Sprintf("recovery-sync-replica-%d-entries", entries), "sync-replica",
		map[string]any{"wal_entries": entries, "equivalent_pushes": entries}, false, reps, c.seed,
		"One replica directory deleted and re-cloned (git clone --bare over file://, pack transfer) from a surviving replica. No simulated network latency. The baseline single node has no recovery path and is not measured."), nil
}

// ---- compaction ----

// compactionScenario builds a repository with `entries` single-push WAL
// entries, measures restore time before compaction, runs
// compaction.Compactor.Compact, and measures restore time again.
func compactionScenario(c *runCfg, src string, entries int) (ScenarioRun, error) {
	var reps []map[string]float64
	for r := -c.warmup; r < c.reps; r++ {
		root, err := os.MkdirTemp(c.workdir, "cmp-")
		if err != nil {
			return ScenarioRun{}, err
		}
		m, err := func() (map[string]float64, error) {
			defer os.RemoveAll(root)
			h, err := newHalyard(sysOpts{Root: root, UseS3: c.s3})
			if err != nil {
				return nil, err
			}
			defer h.Close()
			repo := fmt.Sprintf("bench/cmp-%d-%d", r, time.Now().UnixNano())
			if err := pushHistory(root, src, h.URL(repo), entries, c.seed); err != nil {
				return nil, err
			}
			ctx := context.Background()
			restore := func() (float64, float64, error) {
				if err := h.Node.Replica.Evict(repo); err != nil {
					return 0, 0, err
				}
				b0 := h.Store.Snapshot()
				t := time.Now()
				if _, _, err := h.Node.Replica.Rebuild(ctx, repo); err != nil {
					return 0, 0, err
				}
				return ms(time.Since(t)), mb(h.Store.Snapshot().BytesDown - b0.BytesDown), nil
			}
			idx0, _, err := index.Load(ctx, h.Store, repo)
			if err != nil {
				return nil, err
			}
			before, beforeMB, err := restore()
			if err != nil {
				return nil, err
			}
			cp := &compaction.Compactor{Store: h.Store, Replica: h.Node.Replica, Node: "bench", Log: quietLog}
			b0 := h.Store.Snapshot()
			res, err := cp.Compact(ctx, repo)
			if err != nil {
				return nil, err
			}
			b1 := h.Store.Snapshot()
			idx1, _, err := index.Load(ctx, h.Store, repo)
			if err != nil {
				return nil, err
			}
			after, afterMB, err := restore()
			if err != nil {
				return nil, err
			}
			return map[string]float64{
				"compact_ms": ms(res.Duration), "merges": float64(res.Merges), "pointers_merged": float64(res.Merged),
				"merged_pack_mb": mb(res.PackBytes), "frontier_seq": float64(res.FrontierSeq), "compact_skipped": b2f(res.Skipped),
				"entries_before": float64(len(idx0.Entries)), "entries_after": float64(len(idx1.Entries)),
				"restore_before_ms": before, "restore_after_ms": after,
				"restore_before_down_mb": beforeMB, "restore_after_down_mb": afterMB,
				"compact_objstore_up_mb": mb(b1.BytesUp - b0.BytesUp), "compact_objstore_down_mb": mb(b1.BytesDown - b0.BytesDown),
			}, nil
		}()
		if err != nil {
			return ScenarioRun{}, err
		}
		if r >= 0 {
			reps = append(reps, m)
		}
	}
	return mkScenario(fmt.Sprintf("compaction-%d-entries", entries), "halyard",
		map[string]any{"wal_entries": entries, "min_merge": 4, "suffix_ratio": 1.0 / 3, "rule": "suffix ratio (D15), size tiers removed", "backend": c.backendName()}, false, reps, c.seed,
		"Compactor.Compact (suffix ratio merge rule recorded in the WAL, defaults MinMerge 4 and Ratio 1/3) over a repo of single-push entries. restore_* is Replica.Rebuild from object storage after deleting the local repo, before and after compaction."), nil
}

func compactionStatus(c *runCfg, src string, entries []int) CompactionRes {
	out := CompactionRes{Status: "measured"}
	for _, e := range entries {
		s, err := compactionScenario(c, src, e)
		if err != nil {
			return CompactionRes{Status: "failed", Reason: err.Error()}
		}
		out.Runs = append(out.Runs, s)
	}
	return out
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
