package sim

import (
	"math"
	"math/rand"
	"testing"
)

// Parity with the real planner. internal/compaction.plan is unexported and
// needs stored packs, so it cannot be called from here. Instead this test
// ports the workloads of internal/compaction/growth_test.go exactly (same
// generators, math/rand seed 1, 20000 pushes, compact to a fixpoint after
// every push, merged size is the sum) and pins the real planner's logged
// results: max pointers, final pointers and merge count. Equal merge counts
// and pointer counts over 20000 pushes on 8 workloads mean the same merges
// were chosen. The pinned values were produced by
// `go test -run TestPolicyBounds -v ./internal/compaction/` at the commit that
// introduced the suffix ratio rule.
func TestSuffixRuleMatchesRealPlannerOnGrowthWorkloads(t *testing.T) {
	const n = 20000
	workloads := []struct {
		name               string
		gen                func(r *rand.Rand, i int) int64
		maxPtr, final, mrg int
	}{
		{"identical", func(r *rand.Rand, i int) int64 { return 8192 }, 21, 16, 4996},
		{"lognormal.3", func(r *rand.Rand, i int) int64 { return int64(math.Max(64, 8192*math.Exp(0.3*r.NormFloat64()))) }, 22, 8, 5835},
		{"lognormal1", func(r *rand.Rand, i int) int64 { return int64(math.Max(64, 8192*math.Exp(r.NormFloat64()))) }, 19, 13, 5991},
		{"lognormal2", func(r *rand.Rand, i int) int64 { return int64(math.Max(64, 8192*math.Exp(2*r.NormFloat64()))) }, 21, 9, 6264},
		{"alternating", func(r *rand.Rand, i int) int64 { return []int64{100, 100000}[i%2] }, 18, 14, 6167},
		{"bimodal", func(r *rand.Rand, i int) int64 {
			if r.Intn(10) == 0 {
				return 1000000
			}
			return 500
		}, 20, 17, 5453},
		{"growing", func(r *rand.Rand, i int) int64 { return int64(1000 * math.Pow(1.001, float64(i))) }, 14, 6, 6056},
		{"shrinking", func(r *rand.Rand, i int) int64 { return int64(1e9*math.Pow(0.999, float64(i))) + 64 }, 57, 45, 4849},
	}
	pol := DefaultPolicy()
	for _, w := range workloads {
		r := rand.New(rand.NewSource(1))
		var ptrs []int64
		maxPtr, merges := 0, 0
		for i := 0; i < n; i++ {
			ptrs = append(ptrs, w.gen(r, i))
			for round := 0; round < 32; round++ {
				a, b, ok := pol.Plan(ptrs)
				if !ok {
					break
				}
				var sum int64
				for _, v := range ptrs[a:b] {
					sum += v
				}
				ptrs = append(ptrs[:a:a], append([]int64{sum}, ptrs[b:]...)...)
				merges++
			}
			maxPtr = max(maxPtr, len(ptrs))
		}
		if maxPtr != w.maxPtr || len(ptrs) != w.final || merges != w.mrg {
			t.Errorf("%s: sim max=%d final=%d merges=%d, real max=%d final=%d merges=%d", w.name, maxPtr, len(ptrs), merges, w.maxPtr, w.final, w.mrg)
		}
	}
}

// Hand computed vectors from the rule text of internal/compaction.plan.
func TestSuffixPlanVectors(t *testing.T) {
	p := DefaultPolicy()
	cases := []struct {
		sizes   []int64
		i, j    int
		ok      bool
		comment string
	}{
		{[]int64{10, 10, 10}, 0, 0, false, "fewer than MinMerge pointers"},
		{[]int64{10, 10, 10, 10}, 0, 0, false, "10 is not below 1/3 of 30"},
		{[]int64{9, 10, 10, 10}, 0, 4, true, "9 < 30/3"},
		{[]int64{1, 10, 10, 10}, 0, 4, true, "1 < 10"},
		{[]int64{1000, 1, 1, 1, 1}, 0, 0, false, "big old pointer, tail 4"},
		{[]int64{400, 1000, 1, 1, 1, 1}, 0, 0, false, "400 is not below 1/3 of 1004, and 1 is not below 1/3 of 3"},
		{[]int64{1, 1000, 1, 1, 1, 1}, 0, 6, true, "1 < 1004/3 and 6 pointers"},
		{[]int64{100, 1, 1, 1, 100, 100}, 2, 6, true, "rightmost start with 4 pointers behind it"},
		{[]int64{50, 1, 1, 1, 1, 1000}, 2, 6, true, "index 2 is the rightmost start with 4 pointers"},
	}
	for _, c := range cases {
		i, j, ok := p.Plan(c.sizes)
		if ok != c.ok || (ok && (i != c.i || j != c.j)) {
			t.Errorf("%v: got %d %d %v want %d %d %v (%s)", c.sizes, i, j, ok, c.i, c.j, c.ok, c.comment)
		}
	}
}
