package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// wdef defines one workload. Sizes come from the profile, never from the
// measurement.
type wdef struct {
	Name, Desc string
	Kind       string // standard | many | concbranch | concclone
	Files      int
	FileSize   int
	Binary     bool
	N          int // many: pushes; concbranch: pushes per client
	Conc       int
	Fetches    int
	Sim        bool // also run simulated-latency variants
}

func profileWorkloads(profile string) []*wdef {
	q := profile == "quick"
	pick := func(quick, full int) int {
		if q {
			return quick
		}
		return full
	}
	f := pick(2, 5)
	return []*wdef{
		{Name: "small-repo", Desc: "Small repository: one commit with 50 text files of 1 KiB.", Kind: "standard", Files: 50, FileSize: 1 << 10, Fetches: f, Sim: true},
		{Name: "medium-repo", Desc: "Medium repository: one commit of many 4 KiB text files.", Kind: "standard", Files: pick(200, 4000), FileSize: 4 << 10, Fetches: f},
		{Name: "large-repo", Desc: "Large repository: one commit of many 8 KiB text files.", Kind: "standard", Files: pick(600, 16000), FileSize: 8 << 10, Fetches: f},
		{Name: "large-binary", Desc: "Large binary objects: incompressible random files.", Kind: "standard", Files: pick(2, 4), FileSize: pick(4, 48) << 20, Binary: true, Fetches: f},
		{Name: "many-small-commits", Desc: "Many small commits: one commit changing one 1 KiB file, pushed individually; latency is per push.", Kind: "many", Files: 20, FileSize: 1 << 10, N: pick(10, 100), Fetches: f, Sim: true},
		{Name: "concurrent-branches", Desc: "Concurrent branch updates: each client pushes commits to its own branch of one repository at the same time.", Kind: "concbranch", Files: 20, FileSize: 1 << 10, N: pick(3, 15), Conc: pick(4, 8), Fetches: f, Sim: true},
		{Name: "concurrent-clone", Desc: "High-concurrency clone: many simultaneous bare clones of the medium repository.", Kind: "concclone", Files: pick(200, 4000), FileSize: 4 << 10, Conc: pick(6, 32), Fetches: f},
	}
}

func (w *wdef) toWorkload() Workload {
	p := map[string]any{"files": w.Files, "file_size_bytes": w.FileSize, "binary": w.Binary, "incremental_fetch_rounds": w.Fetches}
	if w.N > 0 {
		p["pushes"] = w.N
	}
	conc := 1
	if w.Conc > 0 {
		conc = w.Conc
		p["clients"] = w.Conc
	}
	p["raw_bytes"] = w.Files * w.FileSize
	return Workload{Name: w.Name, Description: w.Desc, Params: p, Concurrency: conc}
}

func mb(b int64) float64 { return float64(b) / (1 << 20) }

// runRep executes one repetition of w against a fresh instance of the system.
func runRep(o sysOpts, w *wdef, src string, seed uint64, idx int, keep string) (Rep, error) {
	rep := Rep{Index: idx, Metrics: map[string]float64{}}
	root, err := os.MkdirTemp(keep, "rep-")
	if err != nil {
		return rep, err
	}
	defer os.RemoveAll(root)
	o.Root = filepath.Join(root, "sys")
	sys, err := newSystem(o)
	if err != nil {
		return rep, err
	}
	defer sys.Close()
	repo := fmt.Sprintf("bench/%s-%d-%d", w.Name, idx, time.Now().UnixNano())
	if err := sys.Prepare(repo); err != nil {
		return rep, err
	}
	url := sys.URL(repo)
	work := filepath.Join(root, "work")
	if err := copyTree(src, work); err != nil {
		return rep, err
	}
	mustGit(work, "remote", "add", "origin", url)
	g := newGen(seed, fmt.Sprintf("%s/rep%d", w.Name, idx))

	// Per-client working copies are prepared before timing starts.
	var workers []string
	if w.Kind == "concbranch" {
		for i := 0; i < w.Conc; i++ {
			d := filepath.Join(root, fmt.Sprintf("client%d", i))
			if err := copyTree(src, d); err != nil {
				return rep, err
			}
			mustGit(d, "remote", "add", "origin", url)
			workers = append(workers, d)
		}
	}

	mon := startMonitor()
	t0 := time.Now()
	_, d, err := git(work, "push", "-q", "origin", "main")
	if err != nil {
		mon.finish()
		return rep, fmt.Errorf("initial push: %w", err)
	}
	rep.InitialPushMS = ms(d)
	rep.PushMS = []float64{ms(d)}

	commit := func(dir, tag string, n int) error {
		if err := writeFile(dir, fmt.Sprintf("inc/%s.txt", tag), g.text(1<<10)); err != nil {
			return err
		}
		return commitAll(dir, tag, n)
	}

	switch w.Kind {
	case "many":
		rep.PushMS = nil
		for i := 0; i < w.N; i++ {
			if err := commit(work, fmt.Sprintf("m%04d", i), 1000+i); err != nil {
				return rep, err
			}
			_, d, err := git(work, "push", "-q", "origin", "main")
			if err != nil {
				rep.Failures++
				continue
			}
			rep.PushMS = append(rep.PushMS, ms(d))
		}
	case "concbranch":
		rep.PushMS = nil
		var mu sync.Mutex
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, dir := range workers {
			wg.Add(1)
			go func(i int, dir string) {
				defer wg.Done()
				<-start
				for k := 0; k < w.N; k++ {
					// commit preparation is part of the client loop but is not timed
					if cerr := commit(dir, fmt.Sprintf("c%d-%04d", i, k), 2000+i*1000+k); cerr != nil {
						mu.Lock()
						rep.Failures++
						mu.Unlock()
						continue
					}
					_, d, err := git(dir, "push", "-q", "origin", fmt.Sprintf("HEAD:refs/heads/b%d", i))
					mu.Lock()
					if err != nil {
						rep.Failures++
					} else {
						rep.PushMS = append(rep.PushMS, ms(d))
					}
					mu.Unlock()
				}
			}(i, dir)
		}
		tw := time.Now()
		close(start)
		wg.Wait()
		wall := time.Since(tw)
		rep.Metrics["push_throughput_per_s"] = float64(len(rep.PushMS)) / wall.Seconds()
		rep.Metrics["concurrent_push_wall_ms"] = ms(wall)
	}

	// Single clone (bare, to measure transfer rather than checkout).
	cdir := filepath.Join(root, "clone")
	_, d, err = git(root, "clone", "-q", "--bare", url, cdir)
	if err != nil {
		rep.Failures++
	} else {
		rep.CloneMS = []float64{ms(d)}
		rep.CloneBytes = dirBytes(cdir)
		rep.Metrics["clone_ms"] = ms(d)
		rep.Metrics["clone_mb_per_s"] = mb(rep.CloneBytes) / d.Seconds()
		rep.Metrics["clone_size_mb"] = mb(rep.CloneBytes)
	}

	if w.Kind == "concclone" {
		var mu sync.Mutex
		var wg sync.WaitGroup
		var lat []float64
		var bytes int64
		start := make(chan struct{})
		for i := 0; i < w.Conc; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				dir := filepath.Join(root, fmt.Sprintf("cc%d", i))
				<-start
				_, d, err := git(root, "clone", "-q", "--bare", url, dir)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					rep.Failures++
					return
				}
				lat = append(lat, ms(d))
			}(i)
		}
		tw := time.Now()
		close(start)
		wg.Wait()
		wall := time.Since(tw)
		for i := 0; i < w.Conc; i++ {
			bytes += dirBytes(filepath.Join(root, fmt.Sprintf("cc%d", i)))
		}
		rep.ConcCloneWall = ms(wall)
		rep.Metrics["conc_clone_wall_ms"] = ms(wall)
		rep.Metrics["conc_clones_per_s"] = float64(len(lat)) / wall.Seconds()
		rep.Metrics["conc_clone_mb_per_s"] = mb(bytes) / wall.Seconds()
		if len(lat) > 0 {
			rep.Metrics["conc_clone_p50_ms"] = median(lat)
			rep.Metrics["conc_clone_p95_ms"] = pct(lat, 95)
		}
	}

	// Incremental push then fetch rounds.
	for i := 0; i < w.Fetches; i++ {
		if err := commit(work, fmt.Sprintf("f%02d", i), 5000+i); err != nil {
			return rep, err
		}
		_, d, err := git(work, "push", "-q", "origin", "main")
		if err != nil {
			rep.Failures++
			continue
		}
		rep.IncPushMS = append(rep.IncPushMS, ms(d))
		_, d, err = git(cdir, "fetch", "-q", "origin", "+refs/heads/main:refs/heads/main")
		if err != nil {
			rep.Failures++
			continue
		}
		rep.FetchMS = append(rep.FetchMS, ms(d))
	}

	rep.WallMS = ms(time.Since(t0))
	rep.Resources = mon.finish()
	rep.StoredBytes = sys.StoredBytes()
	rep.ObjStore = sys.ObjStats()

	m := rep.Metrics
	m["initial_push_ms"] = rep.InitialPushMS
	if len(rep.PushMS) > 0 {
		m["push_p50_ms"], m["push_p95_ms"], m["push_p99_ms"] = pct(rep.PushMS, 50), pct(rep.PushMS, 95), pct(rep.PushMS, 99)
	}
	if len(rep.IncPushMS) > 0 {
		m["inc_push_p50_ms"] = pct(rep.IncPushMS, 50)
	}
	if len(rep.FetchMS) > 0 {
		m["fetch_p50_ms"], m["fetch_p95_ms"] = pct(rep.FetchMS, 50), pct(rep.FetchMS, 95)
	}
	m["loadavg_1m"] = loadAvg()
	m["wall_ms"] = rep.WallMS
	m["stored_mb"] = mb(rep.StoredBytes)
	if rep.ObjStore != nil {
		m["objstore_up_mb"], m["objstore_down_mb"] = mb(rep.ObjStore.BytesUp), mb(rep.ObjStore.BytesDown)
	}
	r := rep.Resources
	m["peak_rss_mb"], m["peak_heap_mb"], m["rss_growth_mb"] = r.PeakRSSMB, r.PeakHeapMB, r.PeakRSSMB-r.StartRSSMB
	m["disk_write_mb_est"], m["disk_read_mb_est"] = r.DiskWriteMBEst, r.DiskReadMBEst
	m["children_cpu_ms"], m["self_cpu_ms"] = r.ChildCPUMS, r.SelfCPUMS
	return rep, nil
}
