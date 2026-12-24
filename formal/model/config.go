// Package model is an explicit-state model checker for the Halyard protocol.
// It is an independent re-implementation of formal/Halyard.tla: the same
// state variables, the same transitions and the same invariants, explored by
// breadth first search over all interleavings with state hashing. See
// docs/formal-verification.md.
package model

// Hard array bounds of the compact state encoding.
const (
	MaxP    = 4 // pushes
	MaxC    = 2 // compactors
	MaxR    = 2 // replicas
	MaxRefs = 2 // refs
	MaxSeq  = 8 // sequence numbers, index entries, history length
	nKeys   = 280
)

// Config selects the bounds, the mutation switches and the assumptions.
type Config struct {
	Name string

	// Bounds.
	NRefs  int // number of refs (1..2)
	NV     int // values are 1..NV, 0 is absent
	NP     int // logical pushes
	NC     int // compactors
	NR     int // replicas
	MaxK   int // highest entry id suffix (retry with a new id)
	MaxCmp int // compaction plans started
	MaxGC  int // collector scans started
	Win    int // recent_ids window (implementation: 256)

	// Protocol switches (all true or "keep" in the faithful model).
	CasOn       bool   // false: index write ignores the version precondition
	CheckOn     bool   // false: old ref values are not validated
	AdjOn       bool   // false: compaction CAS skips the adjacency check
	CompactRefs string // "keep" | "dropIdx" | "dropEntry"
	GcUnsafe    bool   // true: collector may delete referenced objects

	// Assumptions and weak spots.
	RetSafe    bool // retention exceeds staged-to-publish time
	GcSnapshot bool // collector deletes from a stale scan, as the code does
	AckAlready bool // node.Push alreadyApplied path acks when ref == new

	// The garbage collection fix (docs/protocol.md, "Garbage collection").
	// FreshKeys: every attempt (client retry, compaction plan) writes keys no
	// other attempt writes, so no key is ever written twice. MaxA bounds the
	// attempts per push (at most 1 extra, keys are a 0/1 attempt bit), the
	// compaction plans are bounded by MaxCmp (at most 2).
	// Deadline: an attempt past its publish deadline (action aExpire) may no
	// longer publish. With RetSafe=false the collector may then treat the
	// objects of exactly those attempts, and of attempts that are not in
	// flight, as past retention. RetSafe=true is the stronger assumption that
	// no in-flight attempt is ever eligible; Deadline=true with RetSafe=false
	// is the property the code enforces (MaxStageAge, MinRetention).
	FreshKeys bool
	Deadline  bool
	MaxA      int

	// Invariants to check (names as in Halyard.tla). Empty means DefaultInvs.
	Invs []string

	// MaxStates aborts the search (reported as incomplete) when exceeded.
	MaxStates int
}

// DefaultInvs is the set checked by the faithful model.
var DefaultInvs = []string{
	"RefsEqReplay", "Tiling", "FrontierOK", "NoLostUpdate", "AckedNotLost",
	"ReplicasPrefix", "NoDangling", "IdemPerId", "GcNeverDeletesProtected",
}

// Faithful returns the intended-design configuration with the given bounds.
func Faithful(np, nc, nr int) Config {
	return Config{
		Name: "faithful", NRefs: 2, NV: 2, NP: np, NC: nc, NR: nr, MaxK: 1,
		MaxCmp: 2, MaxGC: 1, Win: np, MaxA: 1,
		CasOn: true, CheckOn: true, AdjOn: true, CompactRefs: "keep",
		RetSafe: true, AckAlready: true,
	}
}

// Fixed returns the design as implemented after the garbage collection fix:
// attempt keys, publish deadline, and a collector that deletes from a stale
// scan without revalidating (as Collect does), with no assumption that an
// in-flight attempt is safe from the collector.
func Fixed(np, nc, nr int) Config {
	c := Faithful(np, nc, nr)
	c.Name = "fixed"
	c.RetSafe, c.GcSnapshot = false, true
	c.FreshKeys, c.Deadline = true, true
	return c
}

func (c *Config) validate() {
	if c.MaxK > 1 {
		panic("model: MaxK > 1 does not fit the key encoding")
	}
	if c.FreshKeys && (c.MaxA > 1 || c.MaxCmp > 2) {
		panic("model: FreshKeys needs MaxA <= 1 and MaxCmp <= 2")
	}
}

func (c *Config) invs() []string {
	if len(c.Invs) == 0 {
		return DefaultInvs
	}
	return c.Invs
}
