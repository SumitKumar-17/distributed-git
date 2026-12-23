// Package plot renders small publication style SVG line charts with direct
// labels (no legend), log axes and a parameter caption. It has no
// dependencies. Every chart title carries the word SIMULATION.
package plot

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Series is one polyline.
type Series struct {
	Name   string
	X, Y   []float64
	Dashed bool
	Color  int  // index into Palette; -1 picks automatically
	Step   bool // draw as a staircase (empirical CDF)
	NoDots bool
}

// Chart describes one figure.
type Chart struct {
	Title, XLabel, YLabel string
	LogX, LogY            bool
	YMin                  *float64 // nil: 0 for linear axes
	YMax                  *float64
	XTicks                []float64 // optional explicit x ticks
	Series                []Series
	Caption               string // parameters, wrapped automatically
	Width                 int
	Height                int // height of the plot area including axes, excluding caption
}

// Palette is the Okabe and Ito colour blind safe palette (darkened where
// needed for contrast on white).
var Palette = []string{"#0072B2", "#D55E00", "#009E73", "#CC79A7", "#B8860B", "#56B4E9", "#7A3E9D", "#444444"}

const (
	fontFam = "Helvetica, Arial, sans-serif"
	textCol = "#1b1b1b"
	grayCol = "#6b6b6b"
	gridCol = "#e4e4e4"
)

func esc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;")
	return r.Replace(s)
}

// FmtNum formats a tick value compactly.
func FmtNum(v float64) string {
	a := math.Abs(v)
	switch {
	case a == 0:
		return "0"
	case a >= 1e6:
		return trim(fmt.Sprintf("%.2f", v/1e6)) + "M"
	case a >= 1e4:
		return trim(fmt.Sprintf("%.1f", v/1e3)) + "k"
	case a >= 1000 && math.Mod(v, 100) == 0:
		return trim(fmt.Sprintf("%.1f", v/1e3)) + "k"
	case a >= 100:
		return fmt.Sprintf("%.0f", v)
	case a >= 10:
		return trim(fmt.Sprintf("%.1f", v))
	case a >= 1:
		return trim(fmt.Sprintf("%.2f", v))
	default:
		return trim(fmt.Sprintf("%.3f", v))
	}
}

func trim(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimSuffix(s, ".")
	}
	return s
}

func niceStep(span float64, n int) float64 {
	raw := span / float64(n)
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if m*mag >= raw {
			return m * mag
		}
	}
	return 10 * mag
}

func wrap(s string, n int) []string {
	var lines []string
	cur := ""
	for _, w := range strings.Fields(s) {
		if len(cur)+len(w)+1 > n && cur != "" {
			lines = append(lines, cur)
			cur = w
			continue
		}
		if cur != "" {
			cur += " "
		}
		cur += w
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

type axis struct {
	lo, hi float64
	log    bool
	ticks  []float64
}

func (a axis) pos(v float64, p0, p1 float64) float64 {
	if a.log {
		if v <= 0 {
			v = a.lo
		}
		return p0 + (math.Log10(v)-math.Log10(a.lo))/(math.Log10(a.hi)-math.Log10(a.lo))*(p1-p0)
	}
	return p0 + (v-a.lo)/(a.hi-a.lo)*(p1-p0)
}

func logTicks(lo, hi float64) []float64 {
	var t []float64
	for d := math.Floor(math.Log10(lo)); d <= math.Ceil(math.Log10(hi)); d++ {
		for _, m := range []float64{1, 2, 5} {
			v := m * math.Pow(10, d)
			if v >= lo*0.999 && v <= hi*1.001 {
				t = append(t, v)
			}
		}
	}
	return t
}

func buildAxis(vals []float64, log bool, lo, hi *float64, zero bool, explicit []float64) axis {
	mn, mx := math.Inf(1), math.Inf(-1)
	for _, v := range vals {
		if log && v <= 0 {
			continue
		}
		mn, mx = math.Min(mn, v), math.Max(mx, v)
	}
	if math.IsInf(mn, 1) {
		mn, mx = 0, 1
	}
	a := axis{log: log}
	if log {
		a.lo = math.Pow(10, math.Floor(math.Log10(mn)))
		a.hi = math.Pow(10, math.Ceil(math.Log10(mx)))
		if a.hi == a.lo {
			a.hi = a.lo * 10
		}
		if lo != nil {
			a.lo = *lo
		}
		if hi != nil {
			a.hi = *hi
		}
		a.ticks = logTicks(a.lo, a.hi)
		if len(explicit) > 0 {
			a.ticks = explicit
		}
		return a
	}
	if zero {
		mn = math.Min(mn, 0)
	}
	if mx == mn {
		mx = mn + 1
	}
	step := niceStep(mx-mn, 5)
	a.lo = math.Floor(mn/step) * step
	a.hi = math.Ceil(mx/step) * step
	if lo != nil {
		a.lo = *lo
	}
	if hi != nil {
		a.hi = *hi
	}
	for v := a.lo; v <= a.hi+step*1e-9; v += step {
		a.ticks = append(a.ticks, math.Round(v/step)*step)
	}
	if len(explicit) > 0 {
		a.ticks = explicit
	}
	return a
}

// SVG renders the chart.
func (c Chart) SVG() string {
	W, H := c.Width, c.Height
	if W == 0 {
		W = 860
	}
	if H == 0 {
		H = 440
	}
	const ml, mr, mt, mb = 74, 150, 64, 58
	capLines := wrap(c.Caption+" Simulated data: not a measurement of any real system.", 135)
	capH := 18*len(capLines) + 16
	total := H + capH
	var xs, ys []float64
	for _, s := range c.Series {
		xs = append(xs, s.X...)
		ys = append(ys, s.Y...)
	}
	ax := buildAxis(xs, c.LogX, nil, nil, false, c.XTicks)
	ay := buildAxis(ys, c.LogY, c.YMin, c.YMax, true, nil)
	px0, px1 := float64(ml), float64(W-mr)
	py0, py1 := float64(H-mb), float64(mt) // y grows upward

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" font-family="%s">`+"\n", W, total, W, total, fontFam)
	fmt.Fprintf(&b, `<title>%s</title><rect width="100%%" height="100%%" fill="#ffffff"/>`+"\n", esc(c.Title))
	fmt.Fprintf(&b, `<text x="%d" y="26" font-size="17" font-weight="700" fill="%s">%s</text>`+"\n", ml, textCol, esc(c.Title))
	fmt.Fprintf(&b, `<text x="%d" y="44" font-size="12" fill="#b00020" font-weight="700" letter-spacing="0.5">SIMULATION OUTPUT</text>`+"\n", ml)
	// grid and ticks
	for _, t := range ay.ticks {
		y := ay.pos(t, py0, py1)
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s"/>`+"\n", px0, y, px1, y, gridCol)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="12" text-anchor="end" fill="%s">%s</text>`+"\n", px0-8, y+4, grayCol, FmtNum(t))
	}
	for _, t := range ax.ticks {
		x := ax.pos(t, px0, px1)
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s"/>`+"\n", x, py0, x, py1, gridCol)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="12" text-anchor="middle" fill="%s">%s</text>`+"\n", x, py0+18, grayCol, FmtNum(t))
	}
	fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#333" stroke-width="1.2"/>`+"\n", px0, py0, px1, py0)
	fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#333" stroke-width="1.2"/>`+"\n", px0, py0, px0, py1)
	fmt.Fprintf(&b, `<text x="%.1f" y="%d" font-size="13" text-anchor="middle" fill="%s">%s</text>`+"\n", (px0+px1)/2, H-16, textCol, esc(c.XLabel))
	fmt.Fprintf(&b, `<text transform="translate(18 %.1f) rotate(-90)" font-size="13" text-anchor="middle" fill="%s">%s</text>`+"\n", (py0+py1)/2, textCol, esc(c.YLabel))

	type lab struct {
		y, x float64
		text string
		col  string
	}
	var labels []lab
	for i, s := range c.Series {
		ci := s.Color
		if ci < 0 || (ci == 0 && i > 0 && s.Color == 0 && false) {
			ci = i
		}
		col := Palette[ci%len(Palette)]
		var pts []string
		var lx, ly float64
		first := true
		var prevX, prevY float64
		for k := range s.X {
			if (c.LogX && s.X[k] <= 0) || (c.LogY && s.Y[k] <= 0) || math.IsNaN(s.Y[k]) || math.IsInf(s.Y[k], 0) {
				continue
			}
			x, y := ax.pos(s.X[k], px0, px1), ay.pos(s.Y[k], py0, py1)
			y = math.Max(math.Min(y, py0), py1-0)
			if s.Step && !first {
				pts = append(pts, fmt.Sprintf("%.1f,%.1f", x, prevY))
			}
			pts = append(pts, fmt.Sprintf("%.1f,%.1f", x, y))
			prevX, prevY, first = x, y, false
			lx, ly = x, y
		}
		_ = prevX
		if len(pts) == 0 {
			continue
		}
		dash := ""
		if s.Dashed {
			dash = ` stroke-dasharray="7 5"`
		}
		fmt.Fprintf(&b, `<polyline points="%s" fill="none" stroke="%s" stroke-width="2.2" stroke-linejoin="round"%s/>`+"\n", strings.Join(pts, " "), col, dash)
		if !s.NoDots && !s.Step {
			for _, p := range pts {
				var x, y float64
				fmt.Sscanf(p, "%f,%f", &x, &y)
				fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="3" fill="#fff" stroke="%s" stroke-width="1.6"/>`+"\n", x, y, col)
			}
		}
		labels = append(labels, lab{y: ly, x: lx, text: s.Name, col: col})
	}
	// direct labels: right of the last point, spread vertically
	sort.Slice(labels, func(i, j int) bool { return labels[i].y < labels[j].y })
	for i := 1; i < len(labels); i++ {
		if labels[i].y-labels[i-1].y < 14 {
			labels[i].y = labels[i-1].y + 14
		}
	}
	for _, l := range labels {
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="12.5" font-weight="600" fill="%s">%s</text>`+"\n", l.x+9, l.y+4, l.col, esc(l.text))
	}
	for i, ln := range capLines {
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="11.5" fill="%s">%s</text>`+"\n", ml, H+12+18*i+6, grayCol, esc(ln))
	}
	b.WriteString("</svg>\n")
	return b.String()
}
