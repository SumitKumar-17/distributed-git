package sim

import "testing"

func TestTierRuleArithmetic(t *testing.T) {
	p := TierPolicy()
	// bitlen(size/4096)/2: sizes below 4096 -> bitlen(0)=0 -> tier 0.
	cases := []struct {
		size int64
		tier int
	}{
		{0, 0}, {4095, 0}, {4096, 0}, // bitlen(1)=1 -> 0
		{8192, 1},  // bitlen(2)=2 -> 1
		{16384, 1}, // bitlen(4)=3 -> 1
		{32768, 2}, // bitlen(8)=4 -> 2
		{65536, 2}, // bitlen(16)=5 -> 2
		{131072, 3},
		{4096 * 64, 3},
		{4096 * 128, 4}, // bitlen(128)=8
	}
	for _, c := range cases {
		if got := p.Tier(c.size); got != c.tier {
			t.Errorf("tier(%d)=%d want %d", c.size, got, c.tier)
		}
	}
}

func TestTierPlan(t *testing.T) {
	p := TierPolicy()
	k := int64(65536) // tier 2
	if _, _, ok := p.Plan([]int64{k, k, k}); ok {
		t.Fatal("3 pointers must not merge")
	}
	i, j, ok := p.Plan([]int64{k, k, k, k})
	if !ok || i != 0 || j != 4 {
		t.Fatalf("got %d %d %v", i, j, ok)
	}
	// a large pointer before the run is left alone
	i, j, ok = p.Plan([]int64{1 << 24, k, k, k, k, k})
	if !ok || i != 1 || j != 6 {
		t.Fatalf("got %d %d %v", i, j, ok)
	}
	// last pointer is a different tier: no merge even with 4 earlier equal
	if _, _, ok := p.Plan([]int64{k, k, k, k, 1 << 20}); ok {
		t.Fatal("last tier differs")
	}
}

// Conservation and geometric growth: pointer count stays logarithmic, the
// final bytes equal pushed bytes (shrink 1), and write amplification grows
// like log of the number of pushes.
func TestSimulateCompaction(t *testing.T) {
	pol := DefaultPolicy()
	var prevWA float64
	for _, n := range []int{100, 10000, 100000} {
		st := SimulateCompaction(n, Fixed(65536), pol, 1, 1)
		if d := st.FinalBytes - st.BytesPushed; d > 1 || d < -1 {
			t.Fatalf("n=%d bytes not conserved: %v vs %v", n, st.FinalBytes, st.BytesPushed)
		}
		if st.Pointers > 60 || st.MaxPointers > 60 {
			t.Fatalf("n=%d pointers %d (max %d) not logarithmic", n, st.Pointers, st.MaxPointers)
		}
		if st.WriteAmp < prevWA {
			t.Fatalf("write amplification fell with n")
		}
		prevWA = st.WriteAmp
	}
	if a, b := SimulateCompaction(2000, Lognormal(40000, .8), pol, 1, 5), SimulateCompaction(2000, Lognormal(40000, .8), pol, 1, 5); a.Merges != b.Merges || a.BytesMerged != b.BytesMerged {
		t.Fatal("not deterministic")
	}
}

// The superseded tier rule only inspects the trailing run, so noisy pack sizes
// keep the index long (the real compactor confirmed this); the suffix ratio
// rule in use keeps it logarithmic. See docs/simulation.md.
func TestTierRuleStallsOnNoisySizesSuffixDoesNot(t *testing.T) {
	noisy := Lognormal(49152, 0.8)
	tier := SimulateCompaction(20000, noisy, TierPolicy(), 1, 3)
	suffix := SimulateCompaction(20000, noisy, DefaultPolicy(), 1, 3)
	if tier.Pointers < 5000 {
		t.Fatalf("expected the tier rule to leave a long index, got %d pointers", tier.Pointers)
	}
	if suffix.Pointers > 40 || suffix.MaxPointers > 60 {
		t.Fatalf("suffix rule left %d pointers (max %d)", suffix.Pointers, suffix.MaxPointers)
	}
	if d := suffix.FinalBytes - suffix.BytesPushed; d > 1 || d < -1 {
		t.Fatalf("suffix rule lost bytes")
	}
}

func TestSuffixRatioInvariantHolds(t *testing.T) {
	pol := DefaultPolicy()
	r := NewRand(9, 1)
	var ptrs []int64
	for k := 0; k < 5000; k++ {
		ptrs = append(ptrs, int64(Lognormal(8192, 1.5).Sample(r))+1)
		for {
			i, j, ok := pol.Plan(ptrs)
			if !ok {
				break
			}
			var s int64
			for _, v := range ptrs[i:j] {
				s += v
			}
			ptrs = append(ptrs[:i], s)
		}
		var tail int64
		for q := len(ptrs) - 1; q >= 0; q-- {
			if len(ptrs)-q >= 4 && float64(ptrs[q]) < float64(tail)/3 {
				t.Fatalf("invariant broken at push %d", k)
			}
			tail += ptrs[q]
		}
	}
}
