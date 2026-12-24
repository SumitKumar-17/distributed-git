package compaction

import (
	"math"
	"math/rand"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/index"
)

// simulate pushes len(sizes) packs through the planning rule only (merged pack
// size is the sum of its parts, which holds for disjoint object sets) and
// returns the pointer count after each push once compaction has run.
func simulate(c *Compactor, sizes []int64) (counts []int, merges int) {
	var ptrs []index.Pointer
	for i, sz := range sizes {
		ptrs = append(ptrs, index.Pointer{Seq: uint64(i + 1), Size: sz})
		for round := 0; round < 32; round++ {
			a, b, ok := c.plan(ptrs)
			if !ok {
				break
			}
			var sum int64
			for _, p := range ptrs[a:b] {
				sum += p.Size
			}
			merged := index.Pointer{Seq: ptrs[b-1].Seq, From: ptrs[a].Start(), Size: sum}
			ptrs = append(append(append([]index.Pointer(nil), ptrs[:a]...), merged), ptrs[b:]...)
			merges++
		}
		counts = append(counts, len(ptrs))
	}
	return counts, merges
}

func lognormalSizes(n int, median, sigma float64, seed int64) []int64 {
	r := rand.New(rand.NewSource(seed))
	out := make([]int64, n)
	for i := range out {
		out[i] = int64(math.Max(64, median*math.Exp(sigma*r.NormFloat64())))
	}
	return out
}

func TestPolicyBoundsPointersForAnyPackSizeDistribution(t *testing.T) {
	const n = 20000
	workloads := map[string]func(r *rand.Rand, i int) int64{
		"identical":   func(r *rand.Rand, i int) int64 { return 8192 },
		"lognormal.3": func(r *rand.Rand, i int) int64 { return int64(math.Max(64, 8192*math.Exp(0.3*r.NormFloat64()))) },
		"lognormal1":  func(r *rand.Rand, i int) int64 { return int64(math.Max(64, 8192*math.Exp(r.NormFloat64()))) },
		"lognormal2":  func(r *rand.Rand, i int) int64 { return int64(math.Max(64, 8192*math.Exp(2*r.NormFloat64()))) },
		"alternating": func(r *rand.Rand, i int) int64 { return []int64{100, 100000}[i%2] },
		"bimodal": func(r *rand.Rand, i int) int64 {
			if r.Intn(10) == 0 {
				return 1000000
			}
			return 500
		},
		"growing":   func(r *rand.Rand, i int) int64 { return int64(1000 * math.Pow(1.001, float64(i))) },
		"shrinking": func(r *rand.Rand, i int) int64 { return int64(1e9*math.Pow(0.999, float64(i))) + 64 },
	}
	for name, gen := range workloads {
		r := rand.New(rand.NewSource(1))
		sizes := make([]int64, n)
		var pushed int64
		smallest := int64(math.MaxInt64)
		for i := range sizes {
			sizes[i] = gen(r, i)
			pushed += sizes[i]
			smallest = min(smallest, sizes[i])
		}
		// Proven bound: MinMerge + log_{1+ratio}(total bytes / smallest push).
		bound := 4 + int(math.Ceil(math.Log(float64(pushed)/float64(smallest))/math.Log(4.0/3)))
		counts, merges := simulate(&Compactor{}, sizes)
		maxc := 0
		for _, k := range counts {
			maxc = max(maxc, k)
		}
		t.Logf("%-12s pushes=%d max pointers=%d (bound %d) final=%d merges=%d", name, n, maxc, bound, counts[n-1], merges)
		if maxc > bound {
			t.Errorf("%s: %d pointers exceeds the bound %d", name, maxc, bound)
		}
	}
}

// The rule must also keep merges cheap: bytes rewritten per byte pushed stays
// logarithmic, not linear.
func TestPolicyWriteAmplification(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	var ptrs []index.Pointer
	var pushed, rewritten int64
	c := &Compactor{}
	for i := 0; i < 20000; i++ {
		sz := int64(math.Max(64, 8192*math.Exp(0.6*r.NormFloat64())))
		pushed += sz
		ptrs = append(ptrs, index.Pointer{Seq: uint64(i + 1), Size: sz})
		for {
			a, b, ok := c.plan(ptrs)
			if !ok {
				break
			}
			var sum int64
			for _, p := range ptrs[a:b] {
				sum += p.Size
			}
			rewritten += sum
			ptrs = append(append([]index.Pointer(nil), ptrs[:a]...), append([]index.Pointer{{Seq: ptrs[b-1].Seq, Size: sum}}, ptrs[b:]...)...)
		}
	}
	if amp := float64(rewritten) / float64(pushed); amp > 12 {
		t.Fatalf("write amplification %.1f", amp)
	} else {
		t.Logf("write amplification %.2f", amp)
	}
}

// Pushes that add no objects have pack size 0. Before sizes were floored the
// suffix rule never fired on them (0 < ratio*0 is false) and the index grew by
// one pointer per push.
func TestPolicyMergesRunsOfZeroSizePointers(t *testing.T) {
	const n = 5000
	sizes := make([]int64, n)
	counts, merges := simulate(&Compactor{}, sizes)
	bound := 4 + int(math.Ceil(math.Log(float64(n)/float64(MinWeight))/math.Log(4.0/3)))
	maxc := 0
	for _, k := range counts {
		maxc = max(maxc, k)
	}
	t.Logf("zero-size pushes=%d max pointers=%d (bound %d) final=%d merges=%d", n, maxc, bound, counts[n-1], merges)
	if maxc > bound {
		t.Fatalf("%d pointers exceeds the bound %d", maxc, bound)
	}
}

// Ref-only pushes behind one large pack must not accumulate either.
func TestPolicyZeroSizeBehindLargePack(t *testing.T) {
	sizes := make([]int64, 4001)
	sizes[0] = 1 << 20
	counts, _ := simulate(&Compactor{}, sizes)
	if last := counts[len(counts)-1]; last > 40 {
		t.Fatalf("%d pointers after 4000 ref-only pushes", last)
	}
}
