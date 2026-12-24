// Command bench is the reproducible benchmark suite for Halyard. It runs real
// git clients against three systems (a single-node baseline, a synchronous
// 3-replica design and the WAL-on-object-storage node), writes machine
// readable JSON, and renders SVG charts from that JSON only.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type runCfg struct {
	profile    string
	workdir    string
	seed       uint64
	reps       int
	warmup     int
	quorum     string
	replicas   int
	dropCaches bool
	s3         bool // scenarios on the S3 backend
	repoRoot   string
}

func (c *runCfg) backendName() string {
	if c.s3 {
		return "s3"
	}
	return "fs"
}

func logf(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }

func parseDurations(s string) ([]time.Duration, error) {
	var out []time.Duration
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" || p == "none" {
			continue
		}
		d, err := time.ParseDuration(p)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func main() {
	var (
		profile    = flag.String("profile", "quick", "workload sizes: quick or full")
		name       = flag.String("name", "", "result name (default: the profile)")
		out        = flag.String("out", "benchmarks/results", "results directory")
		workdir    = flag.String("workdir", "", "scratch directory (default: benchmarks/.work; use a real disk, not tmpfs)")
		seed       = flag.Uint64("seed", 1, "seed for all generated content and the bootstrap")
		reps       = flag.Int("reps", 0, "measured repetitions (default 3 for quick, 7 for full)")
		warmup     = flag.Int("warmup", 1, "discarded warmup repetitions per benchmark")
		quorum     = flag.String("quorum", "all", "sync-replica acknowledgement quorum: all or majority")
		replicas   = flag.Int("replicas", 3, "sync-replica replica count")
		simRep     = flag.String("sim-replica-latency", "", "comma list of SIMULATED one-way replica latencies for extra sync-replica variants (e.g. 5ms,20ms)")
		simS3      = flag.String("sim-s3-latency", "", "comma list of SIMULATED per-operation object store latencies for extra halyard variants (e.g. 10ms,30ms)")
		drop       = flag.Bool("drop-caches", false, "drop the OS page cache before every repetition (needs root); default is a warm cache")
		s3Scen     = flag.Bool("scenarios-s3", false, "run the halyard scenarios on the S3 backend (needs DGIT_S3_ENDPOINT)")
		only       = flag.String("only", "", "comma list of workload names to run (default all)")
		skipScen   = flag.Bool("skip-scenarios", false, "run only the workload matrix")
		chartsOf   = flag.String("charts-from", "", "do not benchmark; render charts from this result JSON")
		chartsOut  = flag.String("charts-out", "", "chart directory (default <out>/charts)")
		experiment = flag.String("experiment", "workloads", "workloads (the matrix and scenarios) or scaling (replica scaling study)")
		scaleReps  = flag.String("scale-replicas", "", "scaling: replica counts (default quick 1,2,4; full 1,2,3,4,6,8)")
		gcWriters  = flag.String("gc-writers", "", "groupcommit: concurrent writer counts (default quick 1,4,16; full 1,4,16,64)")
		gcBudget   = flag.Duration("gc-budget", 0, "groupcommit: total time budget; remaining points are skipped and the file is marked partial (default quick 20m, full 90m)")
		gcGrace    = flag.Duration("gc-grace", 20*time.Second, "groupcommit: after the window ends, git pushes still running are killed after this long")
		validate   = flag.String("validate", "", "do not benchmark; validate this result JSON (schema, environment fields, load policy) and exit non-zero on problems")
		allowPart  = flag.Bool("allow-partial", false, "with -validate: accept a partial result or skipped points")
		scaleLow   = flag.Duration("scale-put-low", 5*time.Millisecond, "scaling: SIMULATED low PUT latency model")
		scaleHigh  = flag.Duration("scale-put-high", 40*time.Millisecond, "scaling: SIMULATED high PUT latency model")
		scaleSync  = flag.Duration("scale-sync-latency", 0, "scaling: optional SIMULATED one-way replica latency for an extra sync-replica series")
		scaleWin   = flag.Duration("scale-window", 0, "scaling: measured window (default quick 3s, full 10s)")
		scaleWarm  = flag.Duration("scale-warm", time.Second, "scaling: discarded warmup before the window")
		aeEvery    = flag.Duration("anti-entropy", 100*time.Millisecond, "anti-entropy interval for the no-gossip replication lag variant")
	)
	flag.Parse()
	if *chartsOut == "" {
		*chartsOut = filepath.Join(*out, "charts")
	}
	if *validate != "" {
		os.Exit(validateMain(*validate, *allowPart))
	}
	if *chartsOf != "" {
		if err := renderFromFile(*chartsOf, *chartsOut); err != nil {
			fmt.Fprintln(os.Stderr, "charts:", err)
			os.Exit(1)
		}
		return
	}
	if *profile != "quick" && *profile != "full" {
		fmt.Fprintln(os.Stderr, "profile must be quick or full")
		os.Exit(2)
	}
	if *reps == 0 {
		*reps = map[string]int{"quick": 3, "full": 7}[*profile]
	}
	if *name == "" {
		*name = *profile
		if *experiment == "scaling" || *experiment == "groupcommit" {
			*name = *experiment + "-" + *profile
		}
	}
	root, _ := os.Getwd()
	for !fileExists(filepath.Join(root, "go.mod")) && filepath.Dir(root) != root {
		root = filepath.Dir(root)
	}
	if *workdir == "" {
		*workdir = filepath.Join(root, "benchmarks", ".work")
	}
	if err := os.MkdirAll(*workdir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	c := &runCfg{profile: *profile, workdir: *workdir, seed: *seed, reps: *reps, warmup: *warmup, quorum: *quorum, replicas: *replicas,
		dropCaches: *drop, s3: *s3Scen, repoRoot: root}
	repLats, err := parseDurations(*simRep)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sim-replica-latency:", err)
		os.Exit(2)
	}
	s3Lats, err := parseDurations(*simS3)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sim-s3-latency:", err)
		os.Exit(2)
	}
	if *experiment == "groupcommit" {
		runGroupCommitMain(c, *name, *out, *chartsOut, *scaleLow, *scaleHigh, *scaleWin, *scaleWarm, *gcWriters, *gcBudget, *gcGrace)
		return
	}
	if *experiment == "scaling" {
		runScalingMain(c, *name, *out, *chartsOut, *scaleReps, *scaleLow, *scaleHigh, *scaleSync, *scaleWin, *scaleWarm)
		return
	}
	res, err := execute(c, *name, repLats, s3Lats, *only, *skipScen, *aeEvery)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
	res.Config.Flags = map[string]string{}
	flag.VisitAll(func(f *flag.Flag) { res.Config.Flags[f.Name] = f.Value.String() })
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	path := filepath.Join(*out, fmt.Sprintf("%s-%s.json", *name, time.Now().UTC().Format("20060102T150405Z")))
	b, _ := json.MarshalIndent(res, "", "  ")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logf("wrote %s", path)
	if err := renderFromFile(path, *chartsOut); err != nil {
		fmt.Fprintln(os.Stderr, "charts:", err)
		os.Exit(1)
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func runScalingMain(c *runCfg, name, out, chartsOut, reps string, low, high, syncLat, win, warm time.Duration) {
	q := c.profile == "quick"
	if reps == "" {
		reps = map[bool]string{true: "1,2,4", false: "1,2,3,4,6,8"}[q]
	}
	rc, err := parseInts(reps)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if win == 0 {
		win = map[bool]time.Duration{true: 3 * time.Second, false: 10 * time.Second}[q]
	}
	sc := scaleCfg{replicas: rc, putLow: low, putHigh: high, syncLatency: syncLat, warm: warm, window: win, pushClients: map[bool]int{true: 6, false: 8}[q],
		clonePerRep: map[bool]int{true: 2, false: 3}[q], chain: 400}
	res, err := runScaling(c, sc, name)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
	res.Config.Flags = map[string]string{}
	flag.VisitAll(func(f *flag.Flag) { res.Config.Flags[f.Name] = f.Value.String() })
	os.MkdirAll(out, 0o755)
	path := filepath.Join(out, fmt.Sprintf("%s-%s.json", name, time.Now().UTC().Format("20060102T150405Z")))
	b, _ := json.MarshalIndent(res, "", "  ")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logf("wrote %s", path)
	if err := renderFromFile(path, chartsOut); err != nil {
		fmt.Fprintln(os.Stderr, "charts:", err)
		os.Exit(1)
	}
}

func runGroupCommitMain(c *runCfg, name, out, chartsOut string, low, high, win, warm time.Duration, writers string, budget, grace time.Duration) {
	q := c.profile == "quick"
	if writers == "" {
		writers = map[bool]string{true: "1,4,16", false: "1,4,16,64"}[q]
	}
	ws, err := parseInts(writers)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if win == 0 {
		win = map[bool]time.Duration{true: 4 * time.Second, false: 10 * time.Second}[q]
	}
	if budget == 0 {
		budget = map[bool]time.Duration{true: 20 * time.Minute, false: 90 * time.Minute}[q]
	}
	// A client never needs more commits than it can push in warm+window.
	chain := min(200, int((warm+win).Seconds()*12)+20)
	sc := scaleCfg{putLow: low, putHigh: high, warm: warm, window: win, chain: chain}
	path := filepath.Join(out, fmt.Sprintf("%s-%s.json", name, time.Now().UTC().Format("20060102T150405Z")))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	save := func(res *Result) error {
		res.Config.Flags = map[string]string{}
		flag.VisitAll(func(f *flag.Flag) { res.Config.Flags[f.Name] = f.Value.String() })
		return writeResultAtomic(path, res)
	}
	res, err := runGroupCommit(ctx, c, sc, ws, name, budget, grace, save)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
	if err := save(res); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logf("wrote %s", path)
	if err := renderFromFile(path, chartsOut); err != nil {
		fmt.Fprintln(os.Stderr, "charts:", err)
		os.Exit(1)
	}
	if res.Partial {
		logf("run is PARTIAL: %s", res.PartialReason)
		os.Exit(3)
	}
}

// writeResultAtomic writes the result as indented JSON through a temporary
// file and a rename, so a reader (or an interrupted run) never sees a torn file.
func writeResultAtomic(path string, res *Result) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
