package main

import (
	"math"
	"math/rand/v2"
	"sort"
)

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	// linear interpolation between closest ranks
	r := p / 100 * float64(len(sorted)-1)
	lo := int(math.Floor(r))
	hi := int(math.Ceil(r))
	return sorted[lo] + (sorted[hi]-sorted[lo])*(r-float64(lo))
}

func sortedCopy(x []float64) []float64 {
	c := append([]float64(nil), x...)
	sort.Float64s(c)
	return c
}

func pct(x []float64, p float64) float64 { return percentile(sortedCopy(x), p) }
func median(x []float64) float64         { return pct(x, 50) }

// summarize builds a Stat. The bootstrap CI uses a fixed seed so that the
// same samples always give the same interval.
func summarize(x []float64, seed uint64) Stat {
	s := Stat{N: len(x)}
	if len(x) == 0 {
		return s
	}
	c := sortedCopy(x)
	s.Min, s.Max, s.Median = c[0], c[len(c)-1], percentile(c, 50)
	var sum float64
	for _, v := range c {
		sum += v
	}
	s.Mean = sum / float64(len(c))
	if len(c) > 1 {
		var ss float64
		for _, v := range c {
			ss += (v - s.Mean) * (v - s.Mean)
		}
		s.Stddev = math.Sqrt(ss / float64(len(c)-1))
	}
	if len(c) >= 5 {
		rng := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
		meds := make([]float64, 1000)
		buf := make([]float64, len(c))
		for i := range meds {
			for j := range buf {
				buf[j] = c[rng.IntN(len(c))]
			}
			sort.Float64s(buf)
			meds[i] = percentile(buf, 50)
		}
		sort.Float64s(meds)
		lo, hi := percentile(meds, 2.5), percentile(meds, 97.5)
		s.CILo, s.CIHi = &lo, &hi
	}
	return s
}

// summarizeMetrics aggregates a per-repetition metric map into Stats.
func summarizeMetrics(reps []map[string]float64, seed uint64) map[string]Stat {
	keys := map[string]bool{}
	for _, r := range reps {
		for k := range r {
			keys[k] = true
		}
	}
	out := map[string]Stat{}
	for k := range keys {
		var xs []float64
		for _, r := range reps {
			if v, ok := r[k]; ok && !math.IsNaN(v) {
				xs = append(xs, v)
			}
		}
		out[k] = summarize(xs, seed)
	}
	return out
}
