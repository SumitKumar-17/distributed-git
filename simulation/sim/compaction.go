package sim

import (
	"math/bits"
)

// CompactionPolicy models the merge policy of internal/compaction. The
// default Kind "suffix" is the rule the real compactor uses (design decisions
// D15 and D16). The real planner is unexported and works on stored packs, so
// the rule is re-implemented here on plain sizes; compaction_parity_test.go
// pins it to the real planner's published outputs.
//
//	suffix: scan from the newest pointer; find the rightmost i such that at
//	        least MinMerge pointers start at i and size(i) < SuffixRatio * (sum
//	        of the sizes after i); merge [i, n) into one pointer.
//
// Two superseded rules are kept only for comparison charts:
//
//	tier:  tier(size) = bitlen(size / BaseBytes) / TierBits; merge the trailing
//	       run of same-tier pointers when it has at least MinMerge. This was the
//	       first shipped rule and left the index growing linearly on noisy
//	       pack sizes (confirmed by the real compactor).
//	ratio: the first D15 draft: merge the last two pointers while
//	       size(prev) < Ratio * size(last).
type CompactionPolicy struct {
	Kind        string  `json:"kind,omitempty"` // "suffix" (default), "tier" or "ratio"
	BaseBytes   int64   `json:"base_bytes,omitempty"`
	TierBits    int     `json:"tier_bits,omitempty"`
	MinMerge    int     `json:"min_merge"`
	Ratio       float64 `json:"ratio,omitempty"`
	SuffixRatio float64 `json:"suffix_ratio"`
}

// DefaultPolicy is the policy used by internal/compaction when its fields are
// left at their zero values: suffix ratio 1/3, at least 4 pointers per merge.
func DefaultPolicy() CompactionPolicy {
	return CompactionPolicy{Kind: "suffix", MinMerge: 4, SuffixRatio: 1.0 / 3}
}

// TierPolicy is the superseded size tier rule (comparison only).
func TierPolicy() CompactionPolicy {
	return CompactionPolicy{Kind: "tier", BaseBytes: 4096, TierBits: 2, MinMerge: 4}
}

func (c CompactionPolicy) norm() CompactionPolicy {
	if c.BaseBytes <= 0 {
		c.BaseBytes = 4096
	}
	if c.TierBits <= 0 {
		c.TierBits = 2
	}
	if c.MinMerge <= 0 {
		c.MinMerge = 4
	}
	if c.Kind == "" {
		c.Kind = "suffix"
	}
	if c.Ratio <= 0 {
		c.Ratio = 2
	}
	if c.SuffixRatio <= 0 {
		c.SuffixRatio = 1.0 / 3
	}
	return c
}

// Tier returns the size tier of a pack of the given size in bytes.
func (c CompactionPolicy) Tier(size int64) int {
	c = c.norm()
	if size < 0 {
		size = 0
	}
	return bits.Len64(uint64(size/c.BaseBytes)) / c.TierBits
}

// Plan returns the half open range [i, j) of pointers to merge.
func (c CompactionPolicy) Plan(sizes []int64) (i, j int, ok bool) {
	c = c.norm()
	n := len(sizes)
	if c.Kind == "suffix" {
		var tail int64
		for k := n - 1; k >= 0; k-- {
			if n-k >= c.MinMerge && float64(sizes[k]) < c.SuffixRatio*float64(tail) {
				return k, n, true
			}
			tail += sizes[k]
		}
		return 0, 0, false
	}
	if c.Kind == "ratio" {
		if n >= 2 && float64(sizes[n-2]) < c.Ratio*float64(sizes[n-1]) {
			return n - 2, n, true
		}
		return 0, 0, false
	}
	if n < c.MinMerge {
		return 0, 0, false
	}
	t := c.Tier(sizes[n-1])
	i = n - 1
	for i > 0 && c.Tier(sizes[i-1]) == t {
		i--
	}
	if n-i < c.MinMerge {
		return 0, 0, false
	}
	return i, n, true
}

// CompactionStats summarises a standalone geometric merge run.
type CompactionStats struct {
	Pushes        int     `json:"pushes"`
	Pointers      int     `json:"final_pointers"`
	MaxPointers   int     `json:"max_pointers"`
	Merges        int     `json:"merges"`
	BytesPushed   float64 `json:"bytes_pushed"`
	BytesMerged   float64 `json:"bytes_merged"`
	WriteAmp      float64 `json:"write_amplification"`
	FinalBytes    float64 `json:"final_bytes"`
	MergeTierHist []int   `json:"merges_by_result_tier"`
}

// SimulateCompaction appends n packs drawn from sizeBytes and compacts to a
// fixpoint after each append (the policy is applied with no time dimension).
// Write amplification is merged bytes divided by pushed bytes.
func SimulateCompaction(n int, sizeBytes Dist, pol CompactionPolicy, shrink float64, seed uint64) CompactionStats {
	pol = pol.norm()
	if shrink <= 0 {
		shrink = 1
	}
	r := NewRand(seed, 7)
	var ptrs []int64
	st := CompactionStats{Pushes: n, MergeTierHist: make([]int, 40)}
	for k := 0; k < n; k++ {
		s := int64(sizeBytes.Sample(r))
		if s < 1 {
			s = 1
		}
		ptrs = append(ptrs, s)
		st.BytesPushed += float64(s)
		for {
			i, j, ok := pol.Plan(ptrs)
			if !ok {
				break
			}
			var sum int64
			for _, v := range ptrs[i:j] {
				sum += v
			}
			m := int64(float64(sum) * shrink)
			st.BytesMerged += float64(sum)
			st.Merges++
			t := pol.Tier(m)
			if t < len(st.MergeTierHist) {
				st.MergeTierHist[t]++
			}
			ptrs = append(ptrs[:i], m)
		}
		if len(ptrs) > st.MaxPointers {
			st.MaxPointers = len(ptrs)
		}
	}
	st.Pointers = len(ptrs)
	for _, v := range ptrs {
		st.FinalBytes += float64(v)
	}
	if st.BytesPushed > 0 {
		st.WriteAmp = st.BytesMerged / st.BytesPushed
	}
	return st
}
