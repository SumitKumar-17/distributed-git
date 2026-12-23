package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// scalingSVG draws the two parallel panels (clones per minute, pushes per
// minute, both against replica count) from Result.Scaling only.
func scalingSVG(r *Result, src string) string {
	sc := r.Scaling
	const W, panelW, panelH = 1230.0, 380.0, 330.0
	left1, left2 := 70.0, 70.0+panelW+190
	type line struct {
		name string
		col  int
		sim  bool
	}
	colOf := func(sp SystemSpec) int {
		switch {
		case sp.Backend == "s3":
			return 3
		case sp.Kind == "sync-replica" && sp.Simulated:
			return 7
		case sp.Kind == "sync-replica":
			return 1
		}
		if sp.SimLatencyMS > 0 && sp.SimLatencyMS >= 20 {
			return 5
		}
		return 2
	}
	// Order halyard by latency so the low/high colours stay stable.
	var capLines []string
	capLines = append(capLines, caption(r, "")...)
	capLines[len(capLines)-1] = "Points: median over reps; whiskers: min to max over reps. Dashed lines and hollow markers are SIMULATED latency models, not measurements of any S3 tier."
	// CPU saturation range from the data.
	lo, hi := math.Inf(1), 0.0
	for _, s := range sc.Series {
		for _, p := range s.Points {
			for _, k := range []string{"cpu_util_clone_pct", "cpu_util_push_pct"} {
				if st, ok := p.Summary[k]; ok && st.N > 0 {
					lo, hi = math.Min(lo, st.Median), math.Max(hi, st.Median)
				}
			}
		}
	}
	if !math.IsInf(lo, 1) {
		capLines = append(capLines, fmt.Sprintf("Host CPU utilisation during the windows ranged from %.0f%% to %.0f%% (median per point): servers, object store emulation and all git clients share one machine. %d push clients, %d clone clients per replica, %.0fs window after %.0fs warmup.", lo, hi, sc.PushClients, sc.ClonePerReplica, sc.WindowSeconds, sc.WarmupSeconds))
	}
	capLines = append(capLines, "Replica counts are scaled down to one host. These curves do not reproduce, and must not be compared numerically with, any published multi-machine result.")
	var wrapped []string
	for _, l := range capLines {
		wrapped = append(wrapped, wrapLabel(l, 165)...)
	}
	top := 108.0
	H := top + panelH + 70 + 14*float64(len(wrapped)) + 10

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f" role="img" aria-label="Replica scaling study"><title>Replica scaling study</title><style>%s</style>`, W, H, W, H, css)
	fmt.Fprintf(&b, `<rect width="%.0f" height="%.0f" fill="var(--bg)"/>`, W, H)
	fmt.Fprintf(&b, `<text x="24" y="30" font-size="19" font-weight="700">Replica scaling study: clones and pushes per minute</text>`)
	for i, l := range wrapLabel("Single host, replicas scaled down, all pushes durable and linearizable before acknowledgement, clones verified fresh. Compare shapes within this chart only.", 150) {
		fmt.Fprintf(&b, `<text class="muted" x="24" y="%.0f" font-size="12.5">%s</text>`, 50+float64(i)*16, esc(l))
	}
	panels := []struct {
		title, key, unit string
		left             float64
	}{{"Clones per minute", "clones_per_min", "clones / minute", left1}, {"Pushes per minute", "pushes_per_min", "pushes / minute", left2}}
	maxR := 1
	for _, n := range sc.Replicas {
		maxR = max(maxR, n)
	}
	for _, p := range panels {
		hiV := 0.0
		for _, s := range sc.Series {
			for _, pt := range s.Points {
				if st, ok := pt.Summary[p.key]; ok && st.N > 0 {
					hiV = math.Max(hiV, st.Max)
				}
			}
		}
		ticks, yTop := niceTicks(hiV * 1.1)
		y := func(v float64) float64 { return top + panelH*(1-v/yTop) }
		x := func(n int) float64 {
			if maxR == 1 {
				return p.left + panelW/2
			}
			return p.left + 14 + (panelW-28)*float64(n-1)/float64(maxR-1)
		}
		fmt.Fprintf(&b, `<text x="%.0f" y="%.0f" font-size="14" font-weight="600">%s</text>`, p.left, top-14, p.title)
		for _, t := range ticks {
			fmt.Fprintf(&b, `<line class="grid" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/><text class="muted" x="%.1f" y="%.1f" font-size="11" text-anchor="end">%s</text>`, p.left, p.left+panelW, y(t), y(t), p.left-8, y(t)+4, fmtVal(t))
		}
		fmt.Fprintf(&b, `<line class="axis" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/><line class="axis" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, p.left, p.left+panelW, top+panelH, top+panelH, p.left, p.left, top, top+panelH)
		for _, n := range sc.Replicas {
			fmt.Fprintf(&b, `<line class="axis" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/><text x="%.1f" y="%.1f" font-size="11.5" text-anchor="middle">%d</text>`, x(n), x(n), top+panelH, top+panelH+4, x(n), top+panelH+18, n)
		}
		fmt.Fprintf(&b, `<text class="muted" x="%.1f" y="%.1f" font-size="12" text-anchor="middle">replicas (nodes serving the repository)</text>`, p.left+panelW/2, top+panelH+38)
		fmt.Fprintf(&b, `<text class="muted" font-size="12" transform="translate(%.0f %.1f) rotate(-90)" text-anchor="middle">%s</text>`, p.left-48, top+panelH/2, p.unit)
		// lines
		type endLabel struct {
			y    float64
			name string
			col  int
		}
		var ends []endLabel
		for _, s := range sc.Series {
			col := colOf(s.System)
			dash := ""
			if s.System.Simulated {
				dash = ` stroke-dasharray="6 4"`
			}
			var path strings.Builder
			var lastX, lastY float64
			have := false
			for _, pt := range s.Points {
				st, ok := pt.Summary[p.key]
				if !ok || st.N == 0 {
					continue
				}
				px, py := x(pt.Replicas), y(st.Median)
				cmd := "L"
				if !have {
					cmd = "M"
				}
				fmt.Fprintf(&path, "%s%.1f %.1f", cmd, px, py)
				have, lastX, lastY = true, px, py
			}
			if !have {
				continue
			}
			fmt.Fprintf(&b, `<path d="%s" fill="none" stroke="var(--c%d)" stroke-width="2"%s/>`, path.String(), col, dash)
			for _, pt := range s.Points {
				st, ok := pt.Summary[p.key]
				if !ok || st.N == 0 {
					continue
				}
				px := x(pt.Replicas)
				fmt.Fprintf(&b, `<path d="M%.1f %.1fV%.1fM%.1f %.1fh6M%.1f %.1fh6" stroke="var(--c%d)" stroke-width="1.3" fill="none"/>`, px, y(st.Max), y(st.Min), px-3, y(st.Max), px-3, y(st.Min), col)
				fill := fmt.Sprintf("var(--c%d)", col)
				if s.System.Simulated {
					fill = "var(--bg)"
				}
				fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="4" fill="%s" stroke="var(--c%d)" stroke-width="2"><title>%s, %d replicas: median %s (min %s, max %s)</title></circle>`, px, y(st.Median), fill, col, esc(s.System.ID), pt.Replicas, fmtVal(st.Median), fmtVal(st.Min), fmtVal(st.Max))
			}
			ends = append(ends, endLabel{lastY, s.System.ID, col})
			_ = lastX
		}
		sort.Slice(ends, func(i, j int) bool { return ends[i].y < ends[j].y })
		for i := 1; i < len(ends); i++ {
			if ends[i].y-ends[i-1].y < 13 {
				ends[i].y = ends[i-1].y + 13
			}
		}
		for _, e := range ends {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="11.5" font-weight="600" style="fill:var(--c%d)">%s</text>`, x(maxR)+12, e.y+4, e.col, esc(e.name))
		}
	}
	for i, l := range wrapped {
		fmt.Fprintf(&b, `<text class="muted" x="24" y="%.1f" font-size="10.5">%s</text>`, top+panelH+64+float64(i)*14, esc(l))
	}
	b.WriteString("</svg>\n")
	return b.String()
}
