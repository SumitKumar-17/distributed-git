package sim

import (
	"math"
	"testing"
)

func TestEngineOrdering(t *testing.T) {
	e := &Engine{}
	var got []int
	e.At(5, func() { got = append(got, 3) })
	e.At(1, func() { got = append(got, 1) })
	e.At(5, func() { got = append(got, 4) }) // same time: scheduling order
	e.At(2, func() { got = append(got, 2) })
	e.Run(-1)
	for i, v := range []int{1, 2, 3, 4} {
		if got[i] != v {
			t.Fatalf("order %v", got)
		}
	}
	if e.Now() != 5 {
		t.Fatalf("now=%v", e.Now())
	}
}

// M/M/1: with arrival rate lambda and service rate mu the mean time in system
// is 1/(mu-lambda). The simulator must reproduce it within sampling error.
func TestMM1(t *testing.T) {
	lambda, mu := 0.7, 1.0 // per ms
	e := &Engine{}
	ra, rs := NewRand(11, 1), NewRand(11, 2)
	st := NewStation(e, "s", 1)
	var sum float64
	n, target := 0, 200000
	var arrive func()
	arrive = func() {
		t0 := e.Now()
		st.Submit(rs.ExpFloat64()/mu, func() {
			n++
			if n > 5000 { // drop warmup
				sum += e.Now() - t0
			}
			if n == target {
				e.Stop()
			}
		})
		e.After(ra.ExpFloat64()/lambda, arrive)
	}
	arrive()
	e.Run(-1)
	got := sum / float64(target-5000)
	want := 1 / (mu - lambda)
	if math.Abs(got-want)/want > 0.05 {
		t.Fatalf("M/M/1 mean sojourn %.3f want %.3f", got, want)
	}
	if u := st.Utilization(); math.Abs(u-lambda/mu) > 0.02 {
		t.Fatalf("utilization %.3f want %.3f", u, lambda/mu)
	}
}

func TestMutexFIFO(t *testing.T) {
	e := &Engine{}
	m := NewMutex(e)
	var order []int
	for i := 0; i < 3; i++ {
		i := i
		m.Acquire(func() {
			order = append(order, i)
			e.After(10, m.Release)
		})
	}
	e.Run(-1)
	if len(order) != 3 || order[0] != 0 || order[1] != 1 || order[2] != 2 {
		t.Fatalf("order %v", order)
	}
	if e.Now() != 30 {
		t.Fatalf("now=%v want 30", e.Now())
	}
	if u := m.Utilization(); math.Abs(u-1) > 1e-9 {
		t.Fatalf("util %v", u)
	}
}

func TestDistMeans(t *testing.T) {
	r := NewRand(3, 3)
	for _, d := range []Dist{Fixed(4), Exp(3), Lognormal(5, 0.5), Bimodal(5, 0.3, 0.05, 10)} {
		if err := d.Validate(); err != nil {
			t.Fatal(err)
		}
		s := 0.0
		const n = 400000
		for i := 0; i < n; i++ {
			s += d.Sample(r)
		}
		got, want := s/n, d.MeanValue()
		if math.Abs(got-want)/want > 0.03 {
			t.Errorf("%s mean %.3f want %.3f", d.Kind, got, want)
		}
	}
}

func TestQuantile(t *testing.T) {
	xs := []float64{4, 1, 3, 2, 5}
	if q := Quantile(xs, .5); q != 3 {
		t.Fatalf("median %v", q)
	}
	if KthSmallest([]float64{9, 1, 5}, 2) != 5 {
		t.Fatal("kth")
	}
}
