package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// GroupCommit is the D6 ablation: concurrent pushes to different branches of
// one repository, group commit on versus off, under simulated put latency.
type GroupCommit struct {
	Writers       []int           `json:"writer_counts"`
	WarmupSeconds float64         `json:"window_warmup_seconds"`
	WindowSeconds float64         `json:"window_seconds"`
	Description   string          `json:"description"`
	Caveat        string          `json:"caveat"`
	Series        []GroupCommitSr `json:"series"`
}

type GroupCommitSr struct {
	Label        string    `json:"label"`
	Batching     bool      `json:"group_commit"`
	SimLatencyMS float64   `json:"sim_put_latency_ms"`
	Points       []GCPoint `json:"points"`
}

type GCPoint struct {
	Writers int                  `json:"writers"`
	Summary map[string]Stat      `json:"summary"`
	Reps    []map[string]float64 `json:"reps"`
	Skipped string               `json:"skipped,omitempty"`
}

func gcPoint(ctx context.Context, c *runCfg, sc scaleCfg, grace time.Duration, writers int, lat time.Duration, batch bool, src string, rep int) (map[string]float64, error) {
	root, err := os.MkdirTemp(c.workdir, "gc-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	h, err := newHalyard(sysOpts{Root: root})
	if err != nil {
		return nil, err
	}
	defer h.Close()
	h.Node.Refs.NoBatch = !batch
	repo := fmt.Sprintf("bench/gc-%d-%d", rep, time.Now().UnixNano())
	url := h.URL(repo)
	seed := filepath.Join(root, "seed")
	if err := copyTree(src, seed); err != nil {
		return nil, err
	}
	mustGit(seed, "remote", "add", "origin", url)
	if _, _, err := git(seed, "push", "-q", "origin", "main"); err != nil {
		return nil, fmt.Errorf("seed push: %w", err)
	}
	g := newGen(c.seed, fmt.Sprintf("gc/%d/%d/%v", writers, rep, batch))
	dirs := make([]string, writers)
	shas := make([][]string, writers)
	for i := range dirs {
		dirs[i] = filepath.Join(root, fmt.Sprintf("w%d", i))
		if err := copyTree(src, dirs[i]); err != nil {
			return nil, err
		}
		mustGit(dirs[i], "remote", "add", "origin", url)
		if shas[i], err = buildChain(dirs[i], sc.chain, g); err != nil {
			return nil, err
		}
	}
	// Latency applies only to the measured phase, not to seeding.
	if lat > 0 {
		h.Faulty.AddRule(storage.Rule{Op: "put", Delay: lat})
		h.Faulty.AddRule(storage.Rule{Op: "putif", Delay: lat})
	}
	before := h.Store.Snapshot()
	b0, e0 := h.Node.Refs.Batches.Load(), h.Node.Refs.BatchedEntries.Load()
	var done, fail, all, exhausted atomic.Int64
	var mu sync.Mutex
	var lats []float64
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	idle0, tot0 := cpuTimes()
	// Hard bound for the measured phase: pushes still running grace after the
	// window ended (heavy CAS contention without group commit) are killed and
	// counted as failures, so a point cannot run unbounded.
	pctx, cancel := context.WithTimeout(ctx, sc.warm+sc.window+grace)
	defer cancel()
	var killed atomic.Int64
	runClients(writers, sc, func(i int, counting func() bool, stop func() bool) {
		for k := 0; !stop(); k++ {
			if k >= len(shas[i]) {
				exhausted.Add(1)
				return
			}
			_, d, err := gitCtx(pctx, dirs[i], "push", "-q", "origin", fmt.Sprintf("%s:refs/heads/b%d", shas[i][k], i))
			all.Add(1)
			if err != nil {
				fail.Add(1)
				if pctx.Err() != nil {
					killed.Add(1)
				}
			} else if counting() {
				done.Add(1)
				mu.Lock()
				lats = append(lats, ms(d))
				mu.Unlock()
			}
		}
	})
	idle1, tot1 := cpuTimes()
	if err := ctx.Err(); err != nil {
		return nil, err // interrupted mid point: discard it, do not report half a window
	}
	after := h.Store.Snapshot()
	m := map[string]float64{
		"pushes_per_s":  float64(done.Load()) / sc.window.Seconds(),
		"push_failures": float64(fail.Load()), "pushes_killed_at_deadline": float64(killed.Load()), "chain_exhausted": float64(exhausted.Load()),
		"cpu_util_pct":    100 * (1 - float64(idle1-idle0)/float64(tot1-tot0)),
		"putif_calls":     float64(after.Ops["put_if"] - before.Ops["put_if"]),
		"cas_conflicts":   float64(after.CASConflicts - before.CASConflicts),
		"index_batches":   float64(h.Node.Refs.Batches.Load() - b0),
		"batched_entries": float64(h.Node.Refs.BatchedEntries.Load() - e0),
		"loadavg_1m":      loadAvg(),
	}
	if len(lats) > 0 {
		m["push_p50_ms"], m["push_p95_ms"], m["push_p99_ms"] = pct(lats, 50), pct(lats, 95), pct(lats, 99)
	}
	if n := float64(all.Load()); n > 0 {
		m["putif_per_push"] = m["putif_calls"] / n
		m["cas_conflicts_per_push"] = m["cas_conflicts"] / n
	}
	if m["index_batches"] > 0 {
		m["avg_batch_size"] = m["batched_entries"] / m["index_batches"]
	}
	return m, nil
}

// runGroupCommit runs every (latency, batching, writers) point. The full
// result structure is created up front with every point marked skipped; each
// finished point is filled in and save is called, so an interrupted or
// timed out run always leaves a valid, partial file. The run stops starting
// new repetitions once ctx ends or budget is used up.
func runGroupCommit(ctx context.Context, c *runCfg, sc scaleCfg, writers []int, name string, budget, grace time.Duration, save func(*Result) error) (*Result, error) {
	t0 := time.Now()
	res := &Result{SchemaVersion: schemaVersion, Name: name, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	res.Meta = collectMeta(c.repoRoot, c.workdir)
	res.Config = Config{Profile: c.profile, Seed: c.seed, Repetitions: c.reps, WarmupReps: c.warmup, ClientProtocol: "git protocol v0 over HTTP",
		CachePolicy: "warm: page cache not dropped; every point builds a fresh node. One discarded warmup repetition per point."}
	scratch, err := os.MkdirTemp(c.workdir, "gcsrc-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	src := filepath.Join(scratch, "src")
	if err := buildSource(src, &wdef{Name: "gc-repo", Files: 50, FileSize: 1 << 10}, c.seed); err != nil {
		return nil, err
	}
	gc := &GroupCommit{Writers: writers, WarmupSeconds: sc.warm.Seconds(), WindowSeconds: sc.window.Seconds(),
		Description: "N real git clients push pre-built commits to N different branches of one repository through one halyard node, group commit (refs.Manager batching) on versus off, with SIMULATED latency on put and putif of the object store.",
		Caveat:      "Single host, shared CPU: with many concurrent git clients the host CPU saturates, which caps pushes per second independently of the index CAS. Latency is simulated with injected sleeps."}
	res.GroupCommit = gc
	res.Notes = append(notes(c), fmt.Sprintf("group commit run bounds: total budget %s, pushes killed %s after the window, %d commits pre-built per client", budget, grace, sc.chain))
	for _, lat := range []time.Duration{sc.putLow, sc.putHigh} {
		for _, batch := range []bool{true, false} {
			ls := float64(lat) / float64(time.Millisecond)
			word := "batching-off"
			if batch {
				word = "batching-on"
			}
			ser := GroupCommitSr{Label: fmt.Sprintf("%s, SIMULATED put %gms", word, ls), Batching: batch, SimLatencyMS: ls}
			res.Config.Systems = append(res.Config.Systems, SystemSpec{ID: fmt.Sprintf("halyard-%s-sim%gms", word, ls), Kind: "halyard", Simulated: true, SimLatencyMS: ls, Backend: "fs", Description: ser.Label})
			for _, w := range writers {
				ser.Points = append(ser.Points, GCPoint{Writers: w, Skipped: "not reached"})
			}
			gc.Series = append(gc.Series, ser)
		}
	}
	snapshot := func(partial bool, reason string) error {
		res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		markContention(&res.Meta)
		res.Partial, res.PartialReason = partial, reason
		return save(res)
	}
	stopReason := ""
	for si := range gc.Series {
		ser := &gc.Series[si]
		lat := time.Duration(ser.SimLatencyMS * float64(time.Millisecond))
		for pi := range ser.Points {
			pt := &ser.Points[pi]
			var reps []map[string]float64
			var perr string
			for k := -c.warmup; k < c.reps && stopReason == ""; k++ {
				switch {
				case ctx.Err() != nil:
					stopReason = "interrupted"
				case time.Since(t0) > budget:
					stopReason = fmt.Sprintf("time budget %s exhausted", budget)
				}
				if stopReason != "" {
					break
				}
				m, err := gcPoint(ctx, c, sc, grace, pt.Writers, lat, ser.Batching, src, k)
				if err != nil {
					logf("[groupcommit] %s W=%d rep %d FAILED: %v", ser.Label, pt.Writers, k, err)
					perr = err.Error()
					continue
				}
				logf("[groupcommit] %-40s W=%-2d rep %d push/s=%.1f p50=%.0fms putif/push=%.2f batch=%.1f cpu=%.0f%%", ser.Label, pt.Writers, k, m["pushes_per_s"], m["push_p50_ms"], m["putif_per_push"], m["avg_batch_size"], m["cpu_util_pct"])
				if k >= 0 {
					reps = append(reps, m)
					pt.Reps = reps
					pt.Summary = summarizeMetrics(reps, c.seed)
					pt.Skipped = "incomplete repetitions"
					if len(reps) == c.reps {
						pt.Skipped = ""
					}
					if err := snapshot(true, "in progress"); err != nil {
						return nil, err
					}
				}
			}
			switch {
			case len(reps) == 0 && perr != "":
				pt.Skipped = perr
			case len(reps) == 0 && stopReason != "":
				pt.Skipped = "not run: " + stopReason
			case len(reps) < c.reps && stopReason != "":
				pt.Skipped = fmt.Sprintf("only %d of %d repetitions: %s", len(reps), c.reps, stopReason)
			}
			if err := snapshot(true, "in progress"); err != nil {
				return nil, err
			}
		}
	}
	if stopReason != "" {
		return res, snapshot(true, stopReason)
	}
	if err := snapshot(false, ""); err != nil {
		return nil, err
	}
	return res, nil
}

// groupCommitCharts renders three bar charts from the result only.
func groupCommitCharts(r *Result) []*chart {
	gc := r.GroupCommit
	mk := func(file, title, sub, ylabel, key string, log bool) *chart {
		c := &chart{File: file, Title: title, Subtitle: sub, YLabel: ylabel, Log: log}
		for _, w := range gc.Writers {
			c.Cats = append(c.Cats, fmt.Sprintf("%d writers", w))
		}
		for _, s := range gc.Series {
			col := 2
			if s.SimLatencyMS >= 20 {
				col = 5
			}
			if !s.Batching {
				col = map[int]int{2: 4, 5: 1}[col]
			}
			se := series{Name: s.Label, Color: col, Sim: !s.Batching}
			for _, p := range s.Points {
				st, ok := p.Summary[key]
				se.Bars = append(se.Bars, barOf(st, ok && st.N > 0, 1))
			}
			c.Series = append(c.Series, se)
		}
		c.Extra = []string{"Hatched bars: group commit OFF. Latency is SIMULATED on put and putif of the object store."}
		return c
	}
	return []*chart{
		mk("groupcommit-throughput.svg", "Group commit ablation: push throughput", "Concurrent pushes to different branches of one repository. Higher is better.", "pushes per second", "pushes_per_s", false),
		mk("groupcommit-latency-p50.svg", "Group commit ablation: push latency, median", "Per push latency seen by the git client. Lower is better. Log scale.", "milliseconds (log scale)", "push_p50_ms", true),
		mk("groupcommit-latency-p99.svg", "Group commit ablation: push latency, p99", "Within each repetition, then median across repetitions. Log scale.", "milliseconds (log scale)", "push_p99_ms", true),
		mk("groupcommit-cas-calls.svg", "Group commit ablation: conditional PUT (CAS) calls per push", "Counted at the Store wrapper; each rejected CAS is a conflict retry. Lower is better.", "putif calls per push", "putif_per_push", false),
		mk("groupcommit-conflicts.svg", "Group commit ablation: CAS conflict retries per push", "Rejected conditional PUTs per push, counted at the Store wrapper.", "rejected CAS per push", "cas_conflicts_per_push", false),
	}
}
