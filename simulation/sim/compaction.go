package sim

import (
	"math/bits"
)

// CompactionPolicy mirrors the merge policy of internal/compaction (size
// tiered, merge when MinMerge adjacent pointers share the tier of the last
// pointer). It is re-implemented here, not imported, because the real
// functions are unexported and operate on stored packs. The parity of the
// rules is covered by unit tests with hand computed cases.
//
//	tier(size)  = bitlen(size / BaseBytes) / TierBits
//	plan(ptrs)  = let t = tier(last); walk back while tier == t; if at least
//	              MinMerge pointers, merge that whole run into one.
//
// Kind "ratio" is the alternative written in design decision D15 (merge the
// last two pointers while size(prev) < Ratio * size(last)), kept for
// comparison: it is robust to noisy pack sizes where the tier rule is not.
type CompactionPolicy struct {
	Kind      string  `json:"kind,omitempty"` // "tier" (default) or "ratio"
	BaseBytes int64   `json:"base_bytes"`
	TierBits  int     `json:"tier_bits"`
	MinMerge  int     `json:"min_merge"`
	Ratio     float64 `json:"ratio,omitempty"`
}

// DefaultPolicy is the policy used by internal/compaction when its fields are
// left at their zero values.
func DefaultPolicy() CompactionPolicy {
	return CompactionPolicy{BaseBytes: 4096, TierBits: 2, MinMerge: 4}
}

func (c CompactionPolicy) norm() CompactionPolicy {
	d := DefaultPolicy()
	if c.BaseBytes <= 0 {
		c.BaseBytes = d.BaseBytes
	}
	if c.TierBits <= 0 {
		c.TierBits = d.TierBits
	}
	if c.MinMerge <= 0 {
		c.MinMerge = d.MinMerge
	}
	if c.Kind == "" {
		c.Kind = "tier"
	}
	if c.Ratio <= 0 {
		c.Ratio = 2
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
