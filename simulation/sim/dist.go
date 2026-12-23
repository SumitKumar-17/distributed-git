package sim

import (
	"fmt"
	"math"
	"math/rand/v2"
)

// Dist describes a non-negative latency or service time distribution in
// milliseconds. Kinds:
//
//	fixed     Value
//	exp       Mean
//	lognormal Median, Sigma (sigma of the underlying normal)
//	bimodal   lognormal(Median, Sigma) body, and with probability TailProb a
//	          lognormal(Median*TailMult, Sigma) slow mode (a heavy tail)
//
// An optional Floor is added to every sample (a minimum propagation delay).
type Dist struct {
	Kind     string  `json:"kind"`
	Value    float64 `json:"value,omitempty"`
	Mean     float64 `json:"mean,omitempty"`
	Median   float64 `json:"median,omitempty"`
	Sigma    float64 `json:"sigma,omitempty"`
	TailProb float64 `json:"tail_prob,omitempty"`
	TailMult float64 `json:"tail_mult,omitempty"`
	Floor    float64 `json:"floor,omitempty"`
}

func Fixed(v float64) Dist              { return Dist{Kind: "fixed", Value: v} }
func Exp(mean float64) Dist             { return Dist{Kind: "exp", Mean: mean} }
func Lognormal(med, sigma float64) Dist { return Dist{Kind: "lognormal", Median: med, Sigma: sigma} }

// Bimodal returns a lognormal body with a slow mode of probability p.
func Bimodal(med, sigma, p, mult float64) Dist {
	return Dist{Kind: "bimodal", Median: med, Sigma: sigma, TailProb: p, TailMult: mult}
}

// Validate reports a malformed distribution.
func (d Dist) Validate() error {
	switch d.Kind {
	case "fixed":
		if d.Value < 0 {
			return fmt.Errorf("fixed value %v < 0", d.Value)
		}
	case "exp":
		if d.Mean <= 0 {
			return fmt.Errorf("exp mean must be > 0")
		}
	case "lognormal":
		if d.Median <= 0 || d.Sigma < 0 {
			return fmt.Errorf("lognormal needs median > 0 and sigma >= 0")
		}
	case "bimodal":
		if d.Median <= 0 || d.Sigma < 0 || d.TailProb < 0 || d.TailProb > 1 || d.TailMult < 1 {
			return fmt.Errorf("bimodal needs median > 0, sigma >= 0, tail_prob in [0,1], tail_mult >= 1")
		}
	default:
		return fmt.Errorf("unknown distribution kind %q", d.Kind)
	}
	return nil
}

// Sample draws one value.
func (d Dist) Sample(r *rand.Rand) float64 {
	var v float64
	switch d.Kind {
	case "fixed":
		v = d.Value
	case "exp":
		v = r.ExpFloat64() * d.Mean
	case "lognormal":
		v = d.Median * math.Exp(d.Sigma*r.NormFloat64())
	case "bimodal":
		m := d.Median
		if r.Float64() < d.TailProb {
			m *= d.TailMult
		}
		v = m * math.Exp(d.Sigma*r.NormFloat64())
	default:
		panic("sim: unvalidated Dist kind " + d.Kind)
	}
	return v + d.Floor
}

// Mean returns the analytic mean.
func (d Dist) MeanValue() float64 {
	switch d.Kind {
	case "fixed":
		return d.Value + d.Floor
	case "exp":
		return d.Mean + d.Floor
	case "lognormal":
		return d.Median*math.Exp(d.Sigma*d.Sigma/2) + d.Floor
	case "bimodal":
		f := math.Exp(d.Sigma * d.Sigma / 2)
		return d.Median*f*((1-d.TailProb)+d.TailProb*d.TailMult) + d.Floor
	}
	return 0
}

// Scaled returns a copy whose samples are multiplied by k (Floor included).
func (d Dist) Scaled(k float64) Dist {
	d.Value *= k
	d.Mean *= k
	d.Median *= k
	d.Floor *= k
	return d
}

// WithMedian returns a copy of d re-centred so its body median (or value, or
// mean for exp) is m, keeping shape parameters.
func (d Dist) WithMedian(m float64) Dist {
	switch d.Kind {
	case "fixed":
		d.Value = m
	case "exp":
		d.Mean = m
	default:
		d.Median = m
	}
	return d
}

// KthOfN returns the k-th smallest (1 based) of n i.i.d. samples without
// allocating the whole slice twice; used by tests as a reference.
func KthSmallest(xs []float64, k int) float64 {
	cp := append([]float64(nil), xs...)
	// simple selection by partial sort: n is small in tests.
	for i := 0; i < k; i++ {
		m := i
		for j := i + 1; j < len(cp); j++ {
			if cp[j] < cp[m] {
				m = j
			}
		}
		cp[i], cp[m] = cp[m], cp[i]
	}
	return cp[k-1]
}
