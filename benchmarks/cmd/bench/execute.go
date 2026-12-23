package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func execute(c *runCfg, name string, repLats, s3Lats []time.Duration, only string, skipScen bool, ae time.Duration) (*Result, error) {
	res := &Result{SchemaVersion: schemaVersion, Name: name, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	res.Meta = collectMeta(c.repoRoot, c.workdir)
	cachePolicy := "warm: the OS page cache is not dropped between repetitions. Each repetition builds a fresh server instance with empty server-side directories (application-level cold start), but the client source repository and git binaries stay in the page cache. One discarded warmup repetition runs first."
	if c.dropCaches {
		ok := dropCaches()
		cachePolicy = "cold requested: page cache dropped before each repetition"
		if !ok {
			cachePolicy += " (drop FAILED: not root, so the cache stayed warm)"
		}
	}

	var specs []sysOpts
	specs = append(specs, sysOpts{Kind: "baseline"}, sysOpts{Kind: "sync-replica", Replicas: c.replicas, Quorum: c.quorum}, sysOpts{Kind: "halyard"})
	minio := "not requested (DGIT_S3_ENDPOINT unset)"
	if os.Getenv("DGIT_S3_ENDPOINT") != "" {
		if _, err := storage.FromEnv("s3"); err != nil {
			minio = "DGIT_S3_ENDPOINT set but the store could not be opened: " + err.Error()
		} else {
			minio = "enabled: halyard-minio runs against the endpoint in DGIT_S3_ENDPOINT (real network stack to a local MinIO, no injected latency)"
			specs = append(specs, sysOpts{Kind: "halyard", UseS3: true})
		}
	} else if c.s3 {
		return nil, fmt.Errorf("-scenarios-s3 needs DGIT_S3_ENDPOINT")
	}
	var simSpecs []sysOpts
	for _, l := range repLats {
		simSpecs = append(simSpecs, sysOpts{Kind: "sync-replica", Replicas: c.replicas, Quorum: c.quorum, SimLatency: l})
	}
	for _, l := range s3Lats {
		simSpecs = append(simSpecs, sysOpts{Kind: "halyard", SimLatency: l})
	}
	res.Config = Config{Profile: c.profile, Seed: c.seed, Repetitions: c.reps, WarmupReps: c.warmup, CachePolicy: cachePolicy, Quorum: c.quorum,
		Replicas: c.replicas, ClientProtocol: "git protocol v0 over HTTP, all systems", MinIO: minio}
	for _, s := range append(append([]sysOpts{}, specs...), simSpecs...) {
		res.Config.Systems = append(res.Config.Systems, s.spec())
	}

	scratch, err := os.MkdirTemp(c.workdir, "run-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)

	want := map[string]bool{}
	for _, w := range strings.Split(only, ",") {
		if w != "" {
			want[w] = true
		}
	}
	var srcByName = map[string]string{}
	for _, w := range profileWorkloads(c.profile) {
		if len(want) > 0 && !want[w.Name] {
			continue
		}
		res.Workloads = append(res.Workloads, w.toWorkload())
		src := filepath.Join(scratch, "src-"+w.Name)
		logf("[%s] generating deterministic source repo", w.Name)
		if err := buildSource(src, w, c.seed); err != nil {
			return nil, err
		}
		srcByName[w.Name] = src
		all := append([]sysOpts{}, specs...)
		if w.Sim {
			all = append(all, simSpecs...)
		}
		runs := make([]*Run, len(all))
		perRep := make([][]map[string]float64, len(all))
		for i, s := range all {
			runs[i] = &Run{Workload: w.Name, System: s.spec().ID}
		}
		// Repetitions are interleaved across systems (rep-major) and the
		// system order rotates each repetition, so slow drift of the shared
		// machine does not systematically favour one system.
		for r := -c.warmup; r < c.reps; r++ {
			if c.dropCaches {
				dropCaches()
			}
			for k := range all {
				i := (k + r + c.warmup) % len(all)
				rep, err := runRep(all[i], w, src, c.seed, r, scratch)
				tag := fmt.Sprintf("rep %d/%d", r+1, c.reps)
				if r < 0 {
					tag = "warmup"
				}
				if err != nil {
					logf("[%s] %-28s %s FAILED: %v", w.Name, runs[i].System, tag, err)
					if r >= 0 {
						runs[i].Failures++
					}
					continue
				}
				logf("[%s] %-28s %s push_p50=%.0fms clone=%.0fms wall=%.1fs", w.Name, runs[i].System, tag, rep.Metrics["push_p50_ms"], rep.Metrics["clone_ms"], rep.WallMS/1000)
				if r >= 0 {
					runs[i].Reps = append(runs[i].Reps, rep)
					runs[i].Failures += rep.Failures
					perRep[i] = append(perRep[i], rep.Metrics)
				}
			}
		}
		for i, ru := range runs {
			ru.Repetitions = len(ru.Reps)
			if ru.Repetitions == 0 {
				ru.Skipped = "all repetitions failed"
			}
			ru.Summary = summarizeMetrics(perRep[i], c.seed)
			res.Runs = append(res.Runs, *ru)
		}
	}
	if skipScen {
		res.Scenarios.Compaction = CompactionRes{Status: "skipped", Reason: "scenarios skipped by flag"}
		res.Notes = notes(c)
		res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		markContention(&res.Meta)
		return res, nil
	}
	if err := runScenarios(c, res, srcByName, scratch, s3Lats, ae); err != nil {
		return nil, err
	}
	res.Notes = notes(c)
	res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	markContention(&res.Meta)
	return res, nil
}

func runScenarios(c *runCfg, res *Result, srcs map[string]string, scratch string, s3Lats []time.Duration, ae time.Duration) error {
	q := c.profile == "quick"
	pick := func(a, b int) int {
		if q {
			return a
		}
		return b
	}
	// WAL persistence
	logf("[scenario] wal persistence")
	lats := append([]time.Duration{0}, s3Lats...)
	for _, lat := range lats {
		for _, sz := range []int{4 << 10, 256 << 10, pick(1<<20, 4<<20)} {
			s, err := walScenario(c, lat, sz, pick(20, 100))
			if err != nil {
				return err
			}
			res.Scenarios.WAL = append(res.Scenarios.WAL, s)
		}
	}
	// Replication lag
	small := srcs["small-repo"]
	if small == "" {
		w := &wdef{Name: "scenario-base", Files: 50, FileSize: 1 << 10}
		small = filepath.Join(scratch, "src-scenario-base")
		if err := buildSource(small, w, c.seed); err != nil {
			return err
		}
	}
	logf("[scenario] replication lag")
	rounds := pick(6, 30)
	type rv struct {
		label  string
		lat    time.Duration
		gossip bool
		ae     time.Duration
	}
	variants := []rv{{"lag-gossip", 0, true, 0}, {"lag-anti-entropy-only", 0, false, ae}}
	for _, l := range s3Lats[:min(len(s3Lats), pick(0, 9))] {
		variants = append(variants, rv{fmt.Sprintf("lag-gossip-sim%gms", float64(l)/float64(time.Millisecond)), l, true, 0})
	}
	for _, v := range variants {
		s, err := replicationScenario(c, v.label, v.lat, v.gossip, v.ae, rounds, small)
		if err != nil {
			return err
		}
		res.Scenarios.Replication = append(res.Scenarios.Replication, s)
	}
	// Recovery
	logf("[scenario] recovery")
	base := srcs["medium-repo"]
	if base == "" {
		base = small
	}
	for _, e := range []int{1, pick(6, 25), pick(16, 100)} {
		s, err := recoveryHalyard(c, base, e, 0)
		if err != nil {
			return err
		}
		res.Scenarios.Recovery = append(res.Scenarios.Recovery, s)
		s, err = recoverySyncReplica(c, base, e)
		if err != nil {
			return err
		}
		res.Scenarios.Recovery = append(res.Scenarios.Recovery, s)
	}
	for _, l := range s3Lats[:min(len(s3Lats), pick(0, 9))] {
		s, err := recoveryHalyard(c, base, pick(6, 25), l)
		if err != nil {
			return err
		}
		res.Scenarios.Recovery = append(res.Scenarios.Recovery, s)
	}
	logf("[scenario] compaction")
	res.Scenarios.Compaction = compactionStatus(c, base, []int{pick(16, 100), pick(32, 400)})
	return nil
}

func notes(c *runCfg) []string {
	return []string{
		"Single machine: the servers, git subprocesses and all git clients share the same CPU cores, memory and disk.",
		"All systems run in one process tree; no real network is crossed except loopback HTTP and loopback UDP gossip.",
		"Systems with 'sim' in their id include SIMULATED latency (sleep or injected delay). Those numbers model a network or object store, they do not measure one.",
		"Percentile metrics are computed within each repetition and then summarised (median, min, max) across repetitions. With few samples per repetition p95 and p99 are close to the maximum.",
		"Resource numbers cover the whole process tree of a repetition (server and clients). Server only attribution is not possible with an in-process server and shared git children.",
		"sync-replica is our own minimal implementation of a synchronous replicated design, not GitHub's Spokes.",
	}
}
