package metrics

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestHistogramBucketsAndQuantile(t *testing.T) {
	h := NewHistogram(nil)
	for i := 0; i < 90; i++ {
		h.Observe(3 * time.Millisecond)
	}
	for i := 0; i < 10; i++ {
		h.Observe(400 * time.Millisecond)
	}
	if h.Count() != 100 {
		t.Fatal(h.Count())
	}
	if q := h.Quantile(0.5); q != 0.005 {
		t.Fatalf("p50 bucket bound %v", q)
	}
	if q := h.Quantile(0.99); q != 0.5 {
		t.Fatalf("p99 bucket bound %v", q)
	}
	var b bytes.Buffer
	h.Write(&b, "x_seconds", "help", `node="n1"`)
	out := b.String()
	for _, want := range []string{`x_seconds_bucket{node="n1",le="0.005"} 90`, `le="+Inf"} 100`, `x_seconds_count{node="n1"} 100`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
}
