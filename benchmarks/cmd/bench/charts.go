package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Charts are generated from the result JSON only. Nothing here knows any
// number in advance; a missing measurement is drawn as "n/a".

type bar struct {
	V, Lo, Hi float64
	OK        bool
}

type series struct {
	Name  string
	Color int
	Sim   bool
	Bars  []bar
}

type chart struct {
	File, Title, Subtitle, YLabel string
	Cats                          []string
	Series                        []series
	Log                           bool
	Extra                         []string // extra caption lines
}

type chartIndexEntry struct {
	File     string `json:"file"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
}

func renderFromFile(path, outDir string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	if r.Scaling != nil {
		if err := os.WriteFile(filepath.Join(outDir, "scaling-replicas.svg"), []byte(scalingSVG(&r, filepath.Base(path))), 0o644); err != nil {
			return err
		}
		ib, _ := json.MarshalIndent(map[string]any{"source": filepath.Base(path), "charts": []chartIndexEntry{{"scaling-replicas.svg", "Replica scaling study", "clones per minute and pushes per minute versus replica count"}}}, "", "  ")
		logf("rendered scaling chart into %s", outDir)
		return os.WriteFile(filepath.Join(outDir, "index-scaling.json"), append(ib, '\n'), 0o644)
	}
	var cs []*chart
	if r.GroupCommit != nil {
		cs = groupCommitCharts(&r)
	} else {
		cs = buildCharts(&r)
	}
	var idx []chartIndexEntry
	for _, c := range cs {
		cap := caption(&r, filepath.Base(path))
		if err := os.WriteFile(filepath.Join(outDir, c.File), []byte(c.svg(cap)), 0o644); err != nil {
			return err
		}
		idx = append(idx, chartIndexEntry{c.File, c.Title, c.Subtitle})
	}
	ib, _ := json.MarshalIndent(map[string]any{"source": filepath.Base(path), "charts": idx}, "", "  ")
	logf("rendered %d charts into %s", len(cs), outDir)
	return os.WriteFile(filepath.Join(outDir, "index.json"), append(ib, '\n'), 0o644)
}

func caption(r *Result, src string) []string {
	m, c := r.Meta, r.Config
	sha := m.GitCommit
	if len(sha) > 10 {
		sha = sha[:10]
	}
	if m.GitDirty {
		sha += "+dirty"
	}
	disk := m.DiskType
	if m.WorkdirFS != "" {
		disk = m.WorkdirFS + ", " + disk
	}
	load := fmt.Sprintf("Host load average (1 min) at start/end: %.1f / %.1f on %d cores.", m.Load1, m.Load1End, m.CPUCores)
	if m.Exploratory {
		load = "EXPLORATORY, CONTENDED RUN. " + load + " Another workload shared the CPU; do not treat as clean."
	}
	return []string{
		load,
		fmt.Sprintf("%s, %d cores, %.1f GiB RAM, Linux %s, %s", m.CPUModel, m.CPUCores, float64(m.RAMTotalMB)/1024, m.Kernel, disk),
		fmt.Sprintf("commit %s, %s, git %s, profile %s, %d reps + %d warmup, seed %d, %s cache, quorum %s",
			sha, m.GoVersion, m.GitVersion, c.Profile, c.Repetitions, c.WarmupReps, c.Seed, cacheWord(c), c.Quorum),
		fmt.Sprintf("Source: %s. Bars: median over reps; whiskers: min to max over reps. Single machine, loopback network.", src),
	}
}

func cacheWord(c Config) string {
	if strings.HasPrefix(c.CachePolicy, "cold") {
		return "cold"
	}
	return "warm"
}

// ---- data access ----

func (r *Result) stat(workload, system, key string) (Stat, bool) {
	for _, ru := range r.Runs {
		if ru.Workload == workload && ru.System == system {
			s, ok := ru.Summary[key]
			return s, ok && s.N > 0
		}
	}
	return Stat{}, false
}

func barOf(s Stat, ok bool, scale float64) bar {
	if !ok {
		return bar{}
	}
	return bar{V: s.Median * scale, Lo: s.Min * scale, Hi: s.Max * scale, OK: true}
}

func colorFor(spec SystemSpec) int {
	switch spec.Kind {
	case "baseline":
		return 0
	case "sync-replica":
		return 1
	}
	if spec.Backend == "s3" {
		return 3
	}
	return 2
}

func (r *Result) workloadsWhere(f func(Workload) bool) []Workload {
	var out []Workload
	for _, w := range r.Workloads {
		if f(w) {
			out = append(out, w)
		}
	}
	return out
}

// systemChart builds one grouped chart: categories are workloads, series are
// systems, values come from the named summary metric.
func (r *Result) systemChart(file, title, sub, ylabel, key string, scale float64, log bool, withSim bool, ws []Workload) *chart {
	c := &chart{File: file, Title: title, Subtitle: sub, YLabel: ylabel, Log: log}
	for _, w := range ws {
		c.Cats = append(c.Cats, w.Name)
	}
	for _, sp := range r.Config.Systems {
		if sp.Simulated && !withSim {
			continue
		}
		s := series{Name: sp.ID, Color: colorFor(sp), Sim: sp.Simulated}
		any := false
		for _, w := range ws {
			st, ok := r.stat(w.Name, sp.ID, key)
			any = any || ok
			s.Bars = append(s.Bars, barOf(st, ok, scale))
		}
		if any {
			c.Series = append(c.Series, s)
		}
	}
	if len(c.Series) == 0 {
		return nil
	}
	return c
}

func buildCharts(r *Result) []*chart {
	var out []*chart
	add := func(c *chart) {
		if c != nil {
			out = append(out, c)
		}
	}
	all := r.Workloads
	multi := r.workloadsWhere(func(w Workload) bool { return w.Name == "many-small-commits" || w.Name == "concurrent-branches" })
	conc := r.workloadsWhere(func(w Workload) bool { return w.Name == "concurrent-branches" })
	cclone := r.workloadsWhere(func(w Workload) bool { return w.Name == "concurrent-clone" })
	simW := r.workloadsWhere(func(w Workload) bool {
		for _, ru := range r.Runs {
			if ru.Workload == w.Name {
				for _, sp := range r.Config.Systems {
					if sp.Simulated && sp.ID == ru.System {
						return true
					}
				}
			}
		}
		return false
	})

	add(r.systemChart("push-latency-p50.svg", "Push latency, median (p50)", "Lower is better. Measured systems only. Log scale.", "milliseconds (log scale)", "push_p50_ms", 1, true, false, all))
	add(r.systemChart("push-latency-tail.svg", "Push latency tail (p99) under many pushes", "Per-push p99 within a repetition, then median across repetitions. Few samples: p99 is close to the maximum.", "milliseconds (log scale)", "push_p99_ms", 1, true, false, multi))
	add(r.systemChart("fetch-latency-p50.svg", "Incremental fetch latency, median", "One small new commit fetched into an existing bare clone. Lower is better. Log scale.", "milliseconds (log scale)", "fetch_p50_ms", 1, true, false, all))
	add(r.systemChart("clone-throughput.svg", "Single clone throughput", "Bare clone of the freshly pushed repository (bytes of the cloned repository per second). Higher is better.", "MB/s", "clone_mb_per_s", 1, false, false, all))
	add(r.systemChart("concurrent-clone-throughput.svg", "Concurrent clone throughput", "Completed clones per second with all clients started together. Higher is better.", "clones per second", "conc_clones_per_s", 1, false, false, cclone))
	add(r.systemChart("concurrent-clone-bandwidth.svg", "Concurrent clone aggregate bandwidth", "Total cloned bytes per wall second across all clients. Higher is better.", "MB/s", "conc_clone_mb_per_s", 1, false, false, cclone))
	add(r.systemChart("concurrent-push-throughput.svg", "Concurrent branch update throughput", "Pushes per second, each client updating its own branch of one repository. Higher is better.", "pushes per second", "push_throughput_per_s", 1, false, false, conc))
	add(r.systemChart("push-latency-simulated.svg", "Push latency with SIMULATED latency", "Hatched bars include simulated delay (sleep per remote replica hop, injected delay per object store call). A model, not a measurement of a network.", "milliseconds (log scale)", "push_p50_ms", 1, true, true, simW))
	add(r.systemChart("memory-peak-rss.svg", "Peak resident memory of the benchmark process", "Includes the in-process servers; git child processes are not included. Starts from the process RSS at repetition start.", "MiB", "peak_rss_mb", 1, false, false, all))
	add(r.systemChart("disk-write.svg", "Local disk write volume (estimate)", "/proc/self/io write_bytes plus children ru_oublock x 512, whole process tree including clients. Lower is better. Log scale.", "MB per repetition (log scale)", "disk_write_mb_est", 1, true, false, all))
	add(r.systemChart("stored-bytes.svg", "Bytes stored on server side disk after the workload", "Sum of file sizes under the system's data directories. Sync-replica stores three copies; halyard stores the object store plus the node's local repo.", "MB (log scale)", "stored_mb", 1, true, false, all))
	add(r.objstoreChart())
	for _, c := range r.walCharts() {
		add(c)
	}
	add(r.replicationChart())
	add(r.recoveryChart())
	for _, c := range r.compactionCharts() {
		add(c)
	}
	return out
}

func (r *Result) objstoreChart() *chart {
	c := &chart{File: "object-store-bandwidth.svg", Title: "Object storage traffic (Halyard)", Subtitle: "Bytes through the counting Store wrapper per repetition: uploads are WAL entries and packs, downloads are index reads and replay. Log scale.", YLabel: "MB per repetition (log scale)", Log: true}
	up := series{Name: "uploaded to object store", Color: 2}
	down := series{Name: "downloaded from object store", Color: 5}
	for _, w := range r.Workloads {
		c.Cats = append(c.Cats, w.Name)
		su, ok1 := r.stat(w.Name, "halyard", "objstore_up_mb")
		sd, ok2 := r.stat(w.Name, "halyard", "objstore_down_mb")
		up.Bars = append(up.Bars, barOf(su, ok1, 1))
		down.Bars = append(down.Bars, barOf(sd, ok2, 1))
	}
	c.Series = []series{up, down}
	return c
}

func statBar(m map[string]Stat, key string) bar {
	s, ok := m[key]
	return barOf(s, ok && s.N > 0, 1)
}

func (r *Result) walCharts() []*chart {
	if len(r.Scenarios.WAL) == 0 {
		return nil
	}
	var out []*chart
	for _, q := range []string{"p50", "p99"} {
		c := &chart{File: "wal-persistence-" + q + ".svg", Title: "WAL persistence latency (" + q + ")",
			Subtitle: "Stage (pack + entry upload) plus index publish (read + CAS), per acknowledged push, at the storage layer. Hatched = SIMULATED per-operation store latency. Log scale.",
			YLabel:   "milliseconds (log scale)", Log: true}
		byLabel := map[string]*series{}
		var order []string
		var cats []string
		for _, s := range r.Scenarios.WAL {
			size := int(asFloat(s.Params["payload_bytes"]))
			cat := fmt.Sprintf("%s payload", humanBytes(size))
			if !contains(cats, cat) {
				cats = append(cats, cat)
			}
		}
		c.Cats = cats
		for _, s := range r.Scenarios.WAL {
			lat := asFloat(s.Params["sim_store_latency_ms"])
			name := "no injected latency (" + fmt.Sprint(s.Params["backend"]) + ")"
			col := 2
			if lat > 0 {
				name = fmt.Sprintf("SIMULATED %gms per store op", lat)
				col = 4
			}
			se := byLabel[name]
			if se == nil {
				se = &series{Name: name, Color: col, Sim: lat > 0, Bars: make([]bar, len(cats))}
				byLabel[name] = se
				order = append(order, name)
			}
			cat := fmt.Sprintf("%s payload", humanBytes(int(asFloat(s.Params["payload_bytes"]))))
			se.Bars[indexOf(cats, cat)] = statBar(s.Summary, "total_"+q+"_ms")
		}
		for _, n := range order {
			c.Series = append(c.Series, *byLabel[n])
		}
		out = append(out, c)
	}
	return out
}

func (r *Result) replicationChart() *chart {
	if len(r.Scenarios.Replication) == 0 {
		return nil
	}
	c := &chart{File: "replication-lag.svg", Title: "Replication lag between Halyard nodes", Subtitle: "Time from push acknowledgement at n1 until n2 and n3 applied it. Gossip hint vs periodic anti-entropy only. Hatched = SIMULATED store latency. Log scale.", YLabel: "milliseconds (log scale)", Log: true}
	p50 := series{Name: "p50", Color: 2}
	p99 := series{Name: "p99", Color: 5}
	for _, s := range r.Scenarios.Replication {
		c.Cats = append(c.Cats, strings.TrimPrefix(s.Label, "lag-"))
		p50.Bars = append(p50.Bars, statBar(s.Summary, "lag_p50_ms"))
		p99.Bars = append(p99.Bars, statBar(s.Summary, "lag_p99_ms"))
	}
	c.Series = []series{p50, p99}
	return c
}

func (r *Result) recoveryChart() *chart {
	if len(r.Scenarios.Recovery) == 0 {
		return nil
	}
	c := &chart{File: "recovery-time.svg", Title: "Recovery time after losing a node's local repository", Subtitle: "Halyard: rebuild from object storage by replaying the WAL (no compaction). Sync-replica: re-clone from a surviving replica. Hatched = SIMULATED store latency. Log scale.", YLabel: "milliseconds (log scale)", Log: true}
	var cats []string
	for _, s := range r.Scenarios.Recovery {
		cat := fmt.Sprintf("%d push(es) in history", int(asFloat(s.Params["wal_entries"])))
		if !contains(cats, cat) {
			cats = append(cats, cat)
		}
	}
	c.Cats = cats
	idx := map[string]*series{}
	var order []string
	for _, s := range r.Scenarios.Recovery {
		lat := asFloat(s.Params["sim_store_latency_ms"])
		name := s.System
		col := 1
		if s.System == "halyard" {
			col = 2
		}
		if lat > 0 {
			name = fmt.Sprintf("halyard SIMULATED %gms per store op", lat)
		}
		se := idx[name]
		if se == nil {
			se = &series{Name: name, Color: col, Sim: lat > 0, Bars: make([]bar, len(cats))}
			idx[name] = se
			order = append(order, name)
		}
		cat := fmt.Sprintf("%d push(es) in history", int(asFloat(s.Params["wal_entries"])))
		se.Bars[indexOf(cats, cat)] = statBar(s.Summary, "rebuild_ms")
	}
	for _, n := range order {
		c.Series = append(c.Series, *idx[n])
	}
	return c
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	}
	return 0
}

func contains(xs []string, s string) bool { return indexOf(xs, s) >= 0 }
func indexOf(xs []string, s string) int {
	for i, x := range xs {
		if x == s {
			return i
		}
	}
	return -1
}

func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}

// ---- SVG rendering ----

func esc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

func textW(s string, size float64) float64 { return float64(len(s)) * size * 0.58 }

func fmtVal(v float64) string {
	switch {
	case v >= 1000:
		return fmt.Sprintf("%.0f", v)
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	case v >= 10:
		return fmt.Sprintf("%.1f", v)
	case v >= 1:
		return fmt.Sprintf("%.2f", v)
	case v >= 0.01:
		return fmt.Sprintf("%.3f", v)
	}
	return fmt.Sprintf("%.2g", v)
}

func niceTicks(max float64) (ticks []float64, top float64) {
	if max <= 0 {
		return []float64{0, 1}, 1
	}
	raw := max / 5
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	step := mag
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if raw <= m*mag {
			step = m * mag
			break
		}
	}
	for v := 0.0; v < max+step*0.999; v += step {
		ticks = append(ticks, v)
		top = v
	}
	return
}

func wrapLabel(s string, maxChars int) []string {
	if len(s) <= maxChars {
		return []string{s}
	}
	var lines []string
	cur := ""
	for _, part := range strings.SplitAfter(s, "-") {
		for _, p := range strings.SplitAfter(part, " ") {
			if len(cur)+len(p) > maxChars && cur != "" {
				lines = append(lines, cur)
				cur = ""
			}
			cur += p
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

const css = `
:root{--bg:#ffffff;--fg:#1f2328;--muted:#59636e;--grid:#d1d9e0;--axis:#59636e;
--c0:#0072B2;--c1:#E69F00;--c2:#009E73;--c3:#CC79A7;--c4:#56B4E9;--c5:#D55E00;--c6:#6B6B6B;--c7:#8B6FD1}
@media (prefers-color-scheme: dark){:root{--bg:#0d1117;--fg:#e6edf3;--muted:#9198a1;--grid:#30363d;--axis:#9198a1;
--c0:#4DA3E0;--c1:#F2B84B;--c2:#2EC4A0;--c3:#E39BC4;--c4:#7CC8F2;--c5:#F08A4B;--c6:#A0A0A0;--c7:#A992E8}}
text{font-family:system-ui,-apple-system,"Segoe UI",Helvetica,Arial,sans-serif;fill:var(--fg)}
.muted{fill:var(--muted)}.grid{stroke:var(--grid);stroke-width:1}.axis{stroke:var(--axis);stroke-width:1.2}
.whisker{stroke:var(--fg);stroke-width:1.3;fill:none}
`

func (c *chart) svg(caption []string) string {
	const W = 1000.0
	left, right := 84.0, 24.0
	plotW := W - left - right
	var b strings.Builder

	// legend layout
	type leg struct {
		x, y float64
		s    series
	}
	var legs []leg
	lx, ly := left, 0.0
	for _, s := range c.Series {
		w := textW(s.Name, 12) + 34
		if lx+w > W-right {
			lx, ly = left, ly+20
		}
		legs = append(legs, leg{lx, ly, s})
		lx += w
	}
	legendH := ly + 22

	// capture lines wrap
	var capLines []string
	for _, l := range caption {
		capLines = append(capLines, wrapLabel(l, 150)...)
	}
	for _, l := range c.Extra {
		capLines = append(capLines, wrapLabel(l, 150)...)
	}

	nc, ns := len(c.Cats), len(c.Series)
	groupW := plotW / float64(max(nc, 1))
	barW := math.Min(46, groupW*0.8/float64(max(ns, 1)))
	maxChars := int(groupW / 6.4)
	if maxChars < 8 {
		maxChars = 8
	}
	maxLines := 1
	for _, cat := range c.Cats {
		maxLines = max(maxLines, len(wrapLabel(cat, maxChars)))
	}

	top := 56.0 + 16*float64(len(wrapLabel(c.Subtitle, 140))) + legendH + 14
	plotH := 340.0
	xLabelH := 14.0*float64(maxLines) + 12
	capTop := top + plotH + xLabelH + 22
	H := capTop + 14*float64(len(capLines)) + 14

	// value range
	lo, hi := math.Inf(1), 0.0
	for _, s := range c.Series {
		for _, br := range s.Bars {
			if br.OK {
				hi = math.Max(hi, math.Max(br.Hi, br.V))
				if br.Lo > 0 {
					lo = math.Min(lo, br.Lo)
				}
			}
		}
	}
	if hi == 0 {
		hi = 1
	}
	var ticks []float64
	var yTop, yBot float64
	scale := func(v float64) float64 { return 0 }
	if c.Log {
		if math.IsInf(lo, 1) {
			lo = hi / 10
		}
		yBot = math.Pow(10, math.Floor(math.Log10(lo)))
		yTop = math.Pow(10, math.Ceil(math.Log10(hi*1.35)))
		for v := yBot; v <= yTop*1.0001; v *= 10 {
			ticks = append(ticks, v)
		}
		scale = func(v float64) float64 {
			v = math.Max(v, yBot)
			return top + plotH*(1-(math.Log10(v)-math.Log10(yBot))/(math.Log10(yTop)-math.Log10(yBot)))
		}
	} else {
		ticks, yTop = niceTicks(hi * 1.18)
		scale = func(v float64) float64 { return top + plotH*(1-v/yTop) }
	}
	base := scale(yBot)
	if !c.Log {
		base = top + plotH
	}

	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f" role="img" aria-label="%s">`, W, H, W, H, esc(c.Title))
	fmt.Fprintf(&b, "<title>%s</title><style>%s</style>", esc(c.Title), css)
	b.WriteString(`<defs>`)
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&b, `<pattern id="h%d" width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)"><rect width="6" height="6" fill="var(--bg)"/><rect width="3" height="6" fill="var(--c%d)"/></pattern>`, i, i)
	}
	b.WriteString(`</defs>`)
	fmt.Fprintf(&b, `<rect width="%.0f" height="%.0f" fill="var(--bg)"/>`, W, H)
	fmt.Fprintf(&b, `<text x="%.0f" y="30" font-size="19" font-weight="700">%s</text>`, left-60, esc(c.Title))
	for i, l := range wrapLabel(c.Subtitle, 140) {
		fmt.Fprintf(&b, `<text class="muted" x="%.0f" y="%.0f" font-size="12.5">%s</text>`, left-60, 50+float64(i)*16, esc(l))
	}
	legTop := 56.0 + 16*float64(len(wrapLabel(c.Subtitle, 140)))
	for _, l := range legs {
		y := legTop + l.y
		if l.s.Sim {
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="14" height="14" fill="url(#h%d)" stroke="var(--c%d)" stroke-width="1.5"/>`, l.x, y, l.s.Color, l.s.Color)
		} else {
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="14" height="14" fill="var(--c%d)"/>`, l.x, y, l.s.Color)
		}
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="12">%s</text>`, l.x+19, y+11.5, esc(l.s.Name))
	}
	// grid and y axis
	for _, t := range ticks {
		y := scale(t)
		if c.Log && t == yBot {
			y = base
		}
		fmt.Fprintf(&b, `<line class="grid" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, left, W-right, y, y)
		fmt.Fprintf(&b, `<text class="muted" x="%.1f" y="%.1f" font-size="11" text-anchor="end">%s</text>`, left-8, y+4, fmtVal(t))
	}
	fmt.Fprintf(&b, `<text class="muted" font-size="12" transform="translate(16 %.1f) rotate(-90)" text-anchor="middle">%s</text>`, top+plotH/2, esc(c.YLabel))
	fmt.Fprintf(&b, `<line class="axis" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, left, W-right, base, base)
	fmt.Fprintf(&b, `<line class="axis" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, left, left, top, base)

	// bars
	for ci, cat := range c.Cats {
		gx := left + float64(ci)*groupW
		start := gx + (groupW-barW*float64(ns))/2
		for si, s := range c.Series {
			x := start + float64(si)*barW
			br := s.Bars[ci]
			bw := barW * 0.86
			bx := x + (barW-bw)/2
			if !br.OK {
				fmt.Fprintf(&b, `<text class="muted" font-size="10" text-anchor="middle" transform="translate(%.1f %.1f) rotate(-90)">n/a</text>`, x+barW/2+3, base-6)
				continue
			}
			y := scale(br.V)
			h := math.Max(base-y, 1)
			fill := fmt.Sprintf("var(--c%d)", s.Color)
			extra := ""
			if s.Sim {
				fill = fmt.Sprintf("url(#h%d)", s.Color)
				extra = fmt.Sprintf(` stroke="var(--c%d)" stroke-width="1.5"`, s.Color)
			}
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="%s"%s><title>%s / %s: median %s (min %s, max %s)</title></rect>`,
				bx, base-h, bw, h, fill, extra, esc(cat), esc(s.Name), fmtVal(br.V), fmtVal(br.Lo), fmtVal(br.Hi))
			cx := bx + bw/2
			labY := base - h - 4
			if br.Hi > br.Lo*1.0001 || br.Hi > br.V {
				yh, yl := scale(br.Hi), scale(br.Lo)
				fmt.Fprintf(&b, `<path class="whisker" d="M%.1f %.1fV%.1fM%.1f %.1fh6M%.1f %.1fh6"/>`, cx, yh, yl, cx-3, yh, cx-3, yl)
				labY = yh - 5
			}
			if bw >= 30 {
				fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="10.5" text-anchor="middle">%s</text>`, cx, labY, fmtVal(br.V))
			} else {
				fmt.Fprintf(&b, `<text x="0" y="0" font-size="10" transform="translate(%.1f %.1f) rotate(-90)">%s</text>`, cx+3.5, labY, fmtVal(br.V))
			}
		}
		for li, l := range wrapLabel(cat, maxChars) {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="12" text-anchor="middle">%s</text>`, gx+groupW/2, base+18+float64(li)*14, esc(l))
		}
	}
	for i, l := range capLines {
		fmt.Fprintf(&b, `<text class="muted" x="%.0f" y="%.1f" font-size="10.5">%s</text>`, left-60, capTop+float64(i)*14, esc(l))
	}
	b.WriteString("</svg>\n")
	return b.String()
}

func (r *Result) compactionCharts() []*chart {
	runs := r.Scenarios.Compaction.Runs
	if len(runs) == 0 {
		return nil
	}
	var cats []string
	for _, s := range runs {
		cats = append(cats, fmt.Sprintf("%d pushes", int(asFloat(s.Params["wal_entries"]))))
	}
	restore := &chart{File: "compaction-restore.svg", Title: "Restore time before and after compaction", Subtitle: "Local repo deleted and rebuilt from object storage by replaying the index. Compaction replaces many small entries by geometrically sized merged packs. Log scale.", YLabel: "milliseconds (log scale)", Log: true, Cats: cats}
	bs, as := series{Name: "before compaction", Color: 5}, series{Name: "after compaction", Color: 2}
	dur := &chart{File: "compaction-duration.svg", Title: "Compaction duration", Subtitle: "One Compactor.Compact call (merges until the geometric invariant holds), including pack building and index CAS. Lower is better.", YLabel: "milliseconds", Cats: cats}
	ds := series{Name: "compaction duration", Color: 0}
	for _, s := range runs {
		bs.Bars = append(bs.Bars, statBar(s.Summary, "restore_before_ms"))
		as.Bars = append(as.Bars, statBar(s.Summary, "restore_after_ms"))
		ds.Bars = append(ds.Bars, statBar(s.Summary, "compact_ms"))
	}
	restore.Series = []series{bs, as}
	dur.Series = []series{ds}
	return []*chart{restore, dur}
}
