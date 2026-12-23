package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

type scaleCfg struct {
	replicas     []int
	putLow       time.Duration
	putHigh      time.Duration
	syncLatency  time.Duration
	warm, window time.Duration
	pushClients  int
	clonePerRep  int
	chain        int
}

func parseInts(s string) ([]int, error) {
	var out []int
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("bad replica count %q", p)
		}
		out = append(out, n)
	}
	return out, nil
}

// scalingTarget abstracts "R replicas serving one repository".
type scalingTarget struct {
	urlFor      func(i int) string // endpoint used by client i for both clones and pushes
	cas         func() int64       // cumulative CAS conflicts (halyard only)
	putifs      func() int64
	prepareRepo func() error
	warmNode    func(i int) error // make node i hold the repo
	close       func()
}

func cpuTimes() (idle, total uint64) {
	f := strings.Fields(strings.SplitN(readFile("/proc/stat"), "\n", 2)[0])
	for i, v := range f[1:] {
		n, _ := strconv.ParseUint(v, 10, 64)
		total += n
		if i == 3 || i == 4 { // idle, iowait
			idle += n
		}
	}
	return
}

func putRules(d time.Duration) []storage.Rule {
	return []storage.Rule{{Op: "put", Delay: d}, {Op: "putif", Delay: d}}
}

type scaleSystem struct {
	spec  SystemSpec
	build func(root string, replicas int, repo string) (*scalingTarget, error)
}

func scaleSystems(sc scaleCfg, replicasFlag int) []scaleSystem {
	var out []scaleSystem
	mkHalyard := func(spec SystemSpec, rules []storage.Rule, s3 bool) scaleSystem {
		return scaleSystem{spec: spec, build: func(root string, n int, repo string) (*scalingTarget, error) {
			cl, err := newCluster(root, n, rules, true, 0, s3)
			if err != nil {
				return nil, err
			}
			url := func(i int) string { return cl.srvs[i%n].URL + "/" + repo + ".git" }
			return &scalingTarget{urlFor: url,
				cas:         func() int64 { return cl.store.casFail.Load() },
				putifs:      func() int64 { cl.store.mu.Lock(); defer cl.store.mu.Unlock(); return cl.store.ops["put_if"] },
				prepareRepo: func() error { return nil },
				warmNode: func(i int) error {
					_, _, err := git(root, "clone", "-q", "--bare", url(i), filepath.Join(root, fmt.Sprintf("warm%d", i)))
					return err
				},
				close: cl.close}, nil
		}}
	}
	d := func(x time.Duration) float64 { return float64(x) / float64(time.Millisecond) }
	out = append(out, mkHalyard(SystemSpec{ID: fmt.Sprintf("halyard-sim-put%gms", d(sc.putLow)), Kind: "halyard", Simulated: true, SimLatencyMS: d(sc.putLow), Backend: "fs",
		Description: fmt.Sprintf("Halyard nodes sharing a filesystem object store. SIMULATED low latency PUTs: %gms injected on put and putif (a model parameter, not a claim about any S3 tier).", d(sc.putLow))}, putRules(sc.putLow), false))
	out = append(out, mkHalyard(SystemSpec{ID: fmt.Sprintf("halyard-sim-put%gms", d(sc.putHigh)), Kind: "halyard", Simulated: true, SimLatencyMS: d(sc.putHigh), Backend: "fs",
		Description: fmt.Sprintf("Halyard nodes sharing a filesystem object store. SIMULATED high latency PUTs: %gms injected on put and putif (a model parameter, not a claim about any S3 tier).", d(sc.putHigh))}, putRules(sc.putHigh), false))
	if os.Getenv("DGIT_S3_ENDPOINT") != "" {
		if _, err := storage.FromEnv("s3"); err == nil {
			out = append(out, mkHalyard(SystemSpec{ID: "halyard-minio", Kind: "halyard", Backend: "s3",
				Description: "Halyard nodes against the real S3 compatible endpoint in DGIT_S3_ENDPOINT (local MinIO, no injected latency)."}, nil, true))
		}
	}
	mkSync := func(spec SystemSpec, lat time.Duration) scaleSystem {
		return scaleSystem{spec: spec, build: func(root string, n int, repo string) (*scalingTarget, error) {
			s, err := newSyncReplica(sysOpts{Root: root, Replicas: n, Quorum: "all", SimLatency: lat})
			if err != nil {
				return nil, err
			}
			if err := s.Prepare(repo); err != nil {
				return nil, err
			}
			// Pushes always go through the coordinator; reads use /r<i>/.
			return &scalingTarget{urlFor: func(i int) string { return fmt.Sprintf("%s/r%d/%s.git", s.srv.URL, i%n, repo) },
				cas: func() int64 { return 0 }, putifs: func() int64 { return 0 },
				prepareRepo: func() error { return nil }, warmNode: func(int) error { return nil }, close: s.Close}, nil
		}}
	}
	out = append(out, mkSync(SystemSpec{ID: "sync-replica", Kind: "sync-replica",
		Description: "Synchronous all-replica design, no simulated latency, reads spread over replicas."}, 0))
	if sc.syncLatency > 0 {
		out = append(out, mkSync(SystemSpec{ID: fmt.Sprintf("sync-replica-sim%gms", d(sc.syncLatency)), Kind: "sync-replica", Simulated: true, SimLatencyMS: d(sc.syncLatency),
			Description: fmt.Sprintf("Synchronous all-replica design with SIMULATED %gms one-way delay to each remote replica.", d(sc.syncLatency))}, sc.syncLatency))
	}
	return out
}

// buildChain creates n sequential one-file commits with a single fast-import
// so the timed window contains only pushes, not client side commit work.
func buildChain(dir string, n int, g *gen) ([]string, error) {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		data := g.text(1 << 10)
		fmt.Fprintf(&sb, "commit refs/heads/chain\ncommitter bench <bench@example.invalid> %d +0000\ndata 5\nc%04d\n", baseDate+100000+i*60, i%10000)
		if i == 0 {
			sb.WriteString("from refs/heads/main\n")
		}
		fmt.Fprintf(&sb, "M 100644 inline chain/%05d.txt\ndata %d\n%s\n", i, len(data), data)
	}
	c := cmdWithStdin(dir, sb.String(), "git", "fast-import", "--quiet")
	if out, err := c.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("fast-import: %v: %s", err, out)
	}
	out, _, err := git(dir, "rev-list", "--reverse", "refs/heads/chain")
	if err != nil {
		return nil, err
	}
	all := strings.Fields(out)
	if len(all) < n {
		return nil, fmt.Errorf("chain too short")
	}
	return all[len(all)-n:], nil
}

func scalePoint(c *runCfg, sc scaleCfg, ss scaleSystem, replicas int, src string, rep int) (map[string]float64, error) {
	root, err := os.MkdirTemp(c.workdir, "scale-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	repo := fmt.Sprintf("bench/scale-%d-%d", rep, time.Now().UnixNano())
	tg, err := ss.build(root, replicas, repo)
	if err != nil {
		return nil, err
	}
	defer tg.close()

	// Seed through endpoint 0, then make every node hold the repository.
	seed := filepath.Join(root, "seed")
	if err := copyTree(src, seed); err != nil {
		return nil, err
	}
	mustGit(seed, "remote", "add", "origin", tg.urlFor(0))
	if _, _, err := git(seed, "push", "-q", "origin", "main"); err != nil {
		return nil, fmt.Errorf("seed push: %w", err)
	}
	for i := 0; i < replicas; i++ {
		if err := tg.warmNode(i); err != nil {
			return nil, err
		}
	}
	m := map[string]float64{}

	// ---- clone phase ----
	nClone := sc.clonePerRep * replicas
	var cloneDone, cloneFail atomic.Int64
	idle0, tot0 := cpuTimes()
	runClients(nClone, sc, func(i int, counting func() bool, stop func() bool) {
		for k := 0; !stop(); k++ {
			dir := filepath.Join(root, fmt.Sprintf("cl-%d-%d", i, k))
			_, _, err := git(root, "clone", "-q", "--bare", tg.urlFor(i), dir)
			os.RemoveAll(dir)
			if err != nil {
				cloneFail.Add(1)
			} else if counting() {
				cloneDone.Add(1)
			}
		}
	})
	idle1, tot1 := cpuTimes()
	m["clones_per_min"] = float64(cloneDone.Load()) / sc.window.Minutes()
	m["clone_failures"] = float64(cloneFail.Load())
	m["clone_clients"] = float64(nClone)
	m["cpu_util_clone_pct"] = 100 * (1 - float64(idle1-idle0)/float64(tot1-tot0))

	// ---- push phase ----
	g := newGen(c.seed, fmt.Sprintf("scale/%d/%d/%s", replicas, rep, ss.spec.ID))
	dirs := make([]string, sc.pushClients)
	shas := make([][]string, sc.pushClients)
	for i := range dirs {
		dirs[i] = filepath.Join(root, fmt.Sprintf("pc%d", i))
		if err := copyTree(src, dirs[i]); err != nil {
			return nil, err
		}
		mustGit(dirs[i], "remote", "add", "origin", tg.urlFor(i))
		if shas[i], err = buildChain(dirs[i], sc.chain, g); err != nil {
			return nil, err
		}
	}
	cas0, put0 := tg.cas(), tg.putifs()
	var pushDone, pushFail, exhausted, pushAll atomic.Int64
	var mu sync.Mutex
	var lat []float64
	idle0, tot0 = cpuTimes()
	runClients(sc.pushClients, sc, func(i int, counting func() bool, stop func() bool) {
		for k := 0; !stop(); k++ {
			if k >= len(shas[i]) {
				exhausted.Add(1)
				return
			}
			_, d, err := git(dirs[i], "push", "-q", "origin", fmt.Sprintf("%s:refs/heads/b%d", shas[i][k], i))
			pushAll.Add(1)
			if err != nil {
				pushFail.Add(1)
			} else if counting() {
				pushDone.Add(1)
				mu.Lock()
				lat = append(lat, ms(d))
				mu.Unlock()
			}
		}
	})
	idle1, tot1 = cpuTimes()
	m["pushes_per_min"] = float64(pushDone.Load()) / sc.window.Minutes()
	m["push_failures"] = float64(pushFail.Load())
	m["push_clients_exhausted_chain"] = float64(exhausted.Load())
	m["cpu_util_push_pct"] = 100 * (1 - float64(idle1-idle0)/float64(tot1-tot0))
	if len(lat) > 0 {
		m["push_p50_ms"], m["push_p95_ms"] = pct(lat, 50), pct(lat, 95)
	}
	// CAS conflicts and putifs are cumulative over the whole push phase
	// including the warmup period, so normalise by every attempted push.
	total := float64(pushAll.Load())
	m["cas_conflicts"] = float64(tg.cas() - cas0)
	m["putif_calls"] = float64(tg.putifs() - put0)
	if total > 0 && tg.putifs() > 0 {
		m["cas_conflicts_per_push"] = m["cas_conflicts"] / total
		m["putif_attempts_per_push"] = m["putif_calls"] / total
	}
	m["loadavg_1m"] = loadAvg()
	return m, nil
}

// runClients starts n goroutines that loop until the deadline. counting()
// is true only inside the measured window (after the warmup period).
func runClients(n int, sc scaleCfg, body func(i int, counting func() bool, stop func() bool)) {
	start := time.Now()
	warmEnd := start.Add(sc.warm)
	end := warmEnd.Add(sc.window)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body(i, func() bool { return time.Now().After(warmEnd) && !time.Now().After(end) }, func() bool { return time.Now().After(end) })
		}(i)
	}
	wg.Wait()
}

func runScaling(c *runCfg, sc scaleCfg, name string) (*Result, error) {
	res := &Result{SchemaVersion: schemaVersion, Name: name, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	res.Meta = collectMeta(c.repoRoot, c.workdir)
	res.Config = Config{Profile: c.profile, Seed: c.seed, Repetitions: c.reps, WarmupReps: c.warmup, Quorum: "all", Replicas: 0,
		CachePolicy: "warm: page cache not dropped; every point builds a fresh cluster. One discarded warmup repetition per point.", ClientProtocol: "git protocol v0 over HTTP, all systems"}
	scratch, err := os.MkdirTemp(c.workdir, "scalesrc-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	w := &wdef{Name: "scaling-repo", Files: 50, FileSize: 1 << 10}
	src := filepath.Join(scratch, "src")
	if err := buildSource(src, w, c.seed); err != nil {
		return nil, err
	}
	sc2 := &Scaling{Replicas: sc.replicas, WarmupSeconds: sc.warm.Seconds(), WindowSeconds: sc.window.Seconds(), PushClients: sc.pushClients, ClonePerReplica: sc.clonePerRep,
		RepoDescription: "small repository (50 files of 1 KiB); pushes are one-file commits to per-client branches, clones are bare clones of main",
		Caveat:          "All replicas, the object store, the HTTP servers and every git client run on ONE host with a handful of cores. Throughput saturates on host CPU (see cpu_util_*_pct), so curves do not show how an architecture scales across machines. Replica counts are scaled down from large fleets. Simulated series model PUT latency with injected sleeps; they are not measurements of any S3 tier."}
	res.Scaling = sc2
	res.Notes = notes(c)
	for _, ss := range scaleSystems(sc, 0) {
		res.Config.Systems = append(res.Config.Systems, ss.spec)
		series := ScalingSeries{System: ss.spec}
		for _, r := range sc.replicas {
			var reps []map[string]float64
			var perr string
			for k := -c.warmup; k < c.reps; k++ {
				m, err := scalePoint(c, sc, ss, r, src, k)
				if err != nil {
					logf("[scaling] %s R=%d rep %d FAILED: %v", ss.spec.ID, r, k, err)
					perr = err.Error()
					continue
				}
				logf("[scaling] %-24s R=%-2d rep %d clones/min=%.0f pushes/min=%.0f cpu(clone/push)=%.0f%%/%.0f%% cas/push=%.2f", ss.spec.ID, r, k, m["clones_per_min"], m["pushes_per_min"], m["cpu_util_clone_pct"], m["cpu_util_push_pct"], m["cas_conflicts_per_push"])
				if k >= 0 {
					reps = append(reps, m)
				}
			}
			pt := ScalingPoint{Replicas: r, Reps: reps, Summary: summarizeMetrics(reps, c.seed)}
			if len(reps) == 0 {
				pt.Skipped = perr
			}
			series.Points = append(series.Points, pt)
		}
		sc2.Series = append(sc2.Series, series)
	}
	res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	markContention(&res.Meta)
	return res, nil
}
