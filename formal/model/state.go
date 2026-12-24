package model

import "math/bits"

// Key ids. Objects are identified by a small integer so that sets of objects
// are bitsets. Every key carries an attempt number a (0 or 1) that is always 0
// unless Config.FreshKeys is set, in which case a retry writes new keys:
//
//	packs            0..7     p*2 + a
//	push entries     8..23    8 + p*4 + k*2 + a
//	compaction packs 24..151  24 + ((from-1)*8 + (to-1))*2 + n
//	compaction ents  152..279 152 + the same
//
// n is the compaction plan token (0 or 1).
type Key uint8

const (
	kindPk = iota
	kindE
	kindCPk
	kindCE
)

func pkKey(p, a int) Key     { return Key(p*2 + a) }
func entKey(p, k, a int) Key { return Key(8 + p*4 + k*2 + a) }
func cpkKey(f, t, n int) Key { return Key(24 + ((f-1)*8+(t-1))*2 + n) }
func ceKey(f, t, n int) Key  { return Key(152 + ((f-1)*8+(t-1))*2 + n) }
func (k Key) kind() int {
	switch {
	case k < 8:
		return kindPk
	case k < 24:
		return kindE
	case k < 152:
		return kindCPk
	}
	return kindCE
}

// push returns (p, k, a) of a push entry key.
func (k Key) push() (p, id, a int) {
	v := int(k) - 8
	return v / 4, v % 4 / 2, v % 2
}

// span returns (from, to, n) of a compaction key.
func (k Key) span() (f, t, n int) {
	base := 24
	if k.kind() == kindCE {
		base = 152
	}
	v := int(k) - base
	return v/16 + 1, v/2%8 + 1, v % 2
}

func (k Key) isEntry() bool { return k.kind() == kindE || k.kind() == kindCE }

// sameID reports whether two keys name the same entry id (all attempts of one
// id are one id; a compaction entry is its own id).
func sameID(a, b Key) bool {
	if a.kind() == kindE && b.kind() == kindE {
		p1, k1, _ := a.push()
		p2, k2, _ := b.push()
		return p1 == p2 && k1 == k2
	}
	return a == b
}

func packOf(k Key) Key {
	if k.kind() == kindE {
		p, _, a := k.push()
		return pkKey(p, a)
	}
	f, t, n := k.span()
	return cpkKey(f, t, n)
}

// Set is a bitset over keys.
type Set [5]uint64

func (s *Set) add(k Key)     { s[k>>6] |= 1 << (k & 63) }
func (s *Set) del(k Key)     { s[k>>6] &^= 1 << (k & 63) }
func (s Set) has(k Key) bool { return s[k>>6]>>(k&63)&1 == 1 }
func (s Set) empty() bool    { return s[0]|s[1]|s[2]|s[3]|s[4] == 0 }
func (s Set) keys() []Key {
	var out []Key
	for w := 0; w < 5; w++ {
		x := s[w]
		for x != 0 {
			b := bits.TrailingZeros64(x)
			out = append(out, Key(w*64+b))
			x &= x - 1
		}
	}
	return out
}

// Ptr is an index pointer covering [From, To].
type Ptr struct {
	From, To uint8
	Key      Key
}

// Index is the single mutable object.
type Index struct {
	Ver, Last, Front uint8
	N                uint8
	Ents             [MaxSeq]Ptr
	Refs             [MaxRefs]uint8
	NRec             uint8
	Recent           [MaxSeq]Key
}

func (ix *Index) referenced(k Key) bool {
	for i := 0; i < int(ix.N); i++ {
		if ix.Ents[i].Key == k {
			return true
		}
	}
	return false
}

func (ix *Index) protected(k Key) bool {
	for i := 0; i < int(ix.N); i++ {
		if ix.Ents[i].Key == k || packOf(ix.Ents[i].Key) == k {
			return true
		}
	}
	return false
}

func (ix *Index) hasID(k Key) bool {
	for i := 0; i < int(ix.N); i++ {
		if sameID(ix.Ents[i].Key, k) {
			return true
		}
	}
	for i := 0; i < int(ix.NRec); i++ {
		if sameID(ix.Recent[i], k) {
			return true
		}
	}
	return false
}

// Client states.
const (
	stIdle = iota
	stBegin
	stPacked
	stStaged
	stRead
	stPublished
	stAcked
	stRejected
	stUnknown
)

// Ways a client learned of success.
const (
	wayNone = iota
	wayCas
	wayDup
	wayAlready
)

// Push is one logical push with its client state.
type Push struct {
	St, Ref, Old, New, K, Way uint8
	A                         uint8 // attempt number (FreshKeys), selects the keys
	Exp                       bool  // past the publish deadline (Deadline): may only crash
	Obs                       Index // valid only in stRead
}

// Compactor states.
const (
	cIdle = iota
	cPlanned
	cPacked
	cStaged
)

// Cmp is one compactor.
type Cmp struct {
	St       uint8
	N        uint8
	Grp      [MaxSeq]Ptr
	Pi       uint8 // plan-time position, 1 based
	From, To uint8
	At       uint8 // plan token: selects the keys (FreshKeys)
	Exp      bool  // past the publish deadline (Deadline): may only crash
}

// Rep is one replica.
type Rep struct {
	Applied uint8
	Refs    [MaxRefs]uint8
	Has     bool
	N       uint8
	Snap    [MaxSeq]Ptr
}

// Hist is a published push in linearisation order (ghost).
type Hist struct {
	P, K, Ref, Old, New uint8
}

// GC states.
const (
	gIdle = iota
	gScanned
)

// GC is the collector.
type GC struct {
	St     uint8
	DE, DP Set
}

// State is a global state of the system. All fields beyond the configured
// bounds stay zero so that equal states have equal encodings.
type State struct {
	Idx     Index
	Objs    Set
	NHist   uint8
	Hist    [MaxSeq]Hist
	Ps      [MaxP]Push
	Started uint8
	Cps     [MaxC]Cmp
	NCmp    uint8
	Gc      GC
	NGC     uint8
	Reps    [MaxR]Rep
}

// hash returns a 128 bit fingerprint of the canonical encoding.
func (s *State) hash() [2]uint64 {
	var h1, h2 uint64 = 14695981039346656037, 0x9e3779b97f4a7c15
	w := func(b uint8) {
		h1 = (h1 ^ uint64(b)) * 1099511628211
		h2 = (h2 + uint64(b) + 1) * 0xff51afd7ed558ccd
		h2 ^= h2 >> 29
	}
	w64 := func(x uint64) {
		for i := 0; i < 8; i++ {
			w(uint8(x >> (8 * i)))
		}
	}
	wb := func(b bool) {
		if b {
			w(1)
		} else {
			w(0)
		}
	}
	setw := func(x Set) { w64(x[0]); w64(x[1]); w64(x[2]); w64(x[3]); w64(x[4]) }
	ptrs := func(n uint8, a *[MaxSeq]Ptr) {
		w(n)
		for i := 0; i < int(n); i++ {
			w(a[i].From)
			w(a[i].To)
			w(uint8(a[i].Key))
		}
	}
	idx := func(ix *Index) {
		w(ix.Ver)
		w(ix.Last)
		w(ix.Front)
		ptrs(ix.N, &ix.Ents)
		for _, r := range ix.Refs {
			w(r)
		}
		w(ix.NRec)
		for i := 0; i < int(ix.NRec); i++ {
			w(uint8(ix.Recent[i]))
		}
	}
	idx(&s.Idx)
	setw(s.Objs)
	w(s.NHist)
	for i := 0; i < int(s.NHist); i++ {
		hh := s.Hist[i]
		w(hh.P)
		w(hh.K)
		w(hh.Ref)
		w(hh.Old)
		w(hh.New)
	}
	for i := range s.Ps {
		p := &s.Ps[i]
		w(p.St)
		w(p.Ref)
		w(p.Old)
		w(p.New)
		w(p.K)
		w(p.Way)
		w(p.A)
		wb(p.Exp)
		if p.St == stRead {
			idx(&p.Obs)
		}
	}
	w(s.Started)
	for i := range s.Cps {
		c := &s.Cps[i]
		w(c.St)
		ptrs(c.N, &c.Grp)
		w(c.Pi)
		w(c.From)
		w(c.To)
		w(c.At)
		wb(c.Exp)
	}
	w(s.NCmp)
	w(s.Gc.St)
	setw(s.Gc.DE)
	setw(s.Gc.DP)
	w(s.NGC)
	for i := range s.Reps {
		r := &s.Reps[i]
		w(r.Applied)
		for _, v := range r.Refs {
			w(v)
		}
		if r.Has {
			w(1)
		} else {
			w(0)
		}
		ptrs(r.N, &r.Snap)
	}
	return [2]uint64{h1, h2}
}

// replayTo returns the ref state after the first n history entries.
func (s *State) replayTo(n int) [MaxRefs]uint8 {
	var r [MaxRefs]uint8
	if n > int(s.NHist) {
		n = int(s.NHist)
	}
	for i := 0; i < n; i++ {
		r[s.Hist[i].Ref] = s.Hist[i].New
	}
	return r
}
