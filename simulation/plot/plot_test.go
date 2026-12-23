package plot

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestSVGWellFormedAndLabelled(t *testing.T) {
	c := Chart{
		Title: "Throughput vs R", XLabel: "replicas", YLabel: "pushes/s", LogX: true,
		Series: []Series{
			{Name: "alpha", X: []float64{1, 10, 100}, Y: []float64{100, 80, 40}, Color: 0},
			{Name: "beta & <b>", X: []float64{1, 10, 100}, Y: []float64{100, 81, 41}, Color: 1, Dashed: true},
			{Name: "cdf", X: []float64{1, 10, 100}, Y: []float64{0.1, 0.5, 1}, Color: 2, Step: true},
		},
		Caption: "R from 1 to 100, seed 1.",
	}
	s := c.SVG()
	if err := xml.Unmarshal([]byte(s), new(struct{ XMLName xml.Name })); err != nil {
		t.Fatalf("not well formed: %v", err)
	}
	for _, want := range []string{"SIMULATION OUTPUT", "alpha", "beta &amp; &lt;b&gt;", "not a measurement"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.ContainsAny(s, "\u2013\u2014") {
		t.Fatal("dash characters present")
	}
}

func TestFmtNum(t *testing.T) {
	for in, want := range map[float64]string{0: "0", 1500: "1.5k", 20000: "20k", 1e6: "1M", 0.25: "0.25", 12.5: "12.5", 250: "250"} {
		if got := FmtNum(in); got != want {
			t.Errorf("FmtNum(%v)=%q want %q", in, got, want)
		}
	}
}
