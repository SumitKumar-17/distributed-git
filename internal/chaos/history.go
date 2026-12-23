// Package chaos is a Jepsen-style randomized test harness for the distributed
// Git engine. It drives a multi-node in-process cluster with a seeded
// workload and a seeded nemesis (kills, disk wipes, gossip loss, object store
// faults, compaction, eviction, scrub), records every operation with its
// invoke and complete time, and validates the recorded history against the
// specification (see docs/chaos-testing.md).
package chaos

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Kind names an operation type.
type Kind string

const (
	KindPush    Kind = "push"
	KindRead    Kind = "read"
	KindKill    Kind = "kill"
	KindRestart Kind = "restart"
	KindWipe    Kind = "wipe"
	KindGossip  Kind = "gossip"
	KindFault   Kind = "fault"
	KindHeal    Kind = "heal"
	KindCompact Kind = "compact"
	KindCollect Kind = "collect"
	KindEvict   Kind = "evict"
	KindScrub   Kind = "scrub"
)

// Result is the client visible outcome of an operation.
type Result string

const (
	// ResOK: a push was acknowledged, a read returned, a nemesis step ran.
	ResOK Result = "ok"
	// ResRejected: the push was refused (stale old value). Definitely no effect.
	ResRejected Result = "rejected"
	// ResUnpack: the pack was refused (unpack or connectivity error). Definitely no effect.
	ResUnpack Result = "unpack_error"
	// ResError: the call failed and the outcome is unknown. A push in this
	// state may or may not have taken effect.
	ResError Result = "error"
)

// Op is one recorded operation. Invoke and Complete are logical ticks taken
// from one global counter immediately before the call starts and after it
// returns, so Complete(a) < Invoke(b) proves a finished before b began.
type Op struct {
	ID       int    `json:"id"`
	Worker   int    `json:"worker"`
	Kind     Kind   `json:"kind"`
	Node     string `json:"node,omitempty"`
	Invoke   int64  `json:"invoke"`
	Complete int64  `json:"complete"`
	WallNS   int64  `json:"wall_ns"` // invoke time since run start, informational

	// Push arguments. Old and New use "" for "absent".
	Ref string `json:"ref,omitempty"`
	Old string `json:"old,omitempty"`
	New string `json:"new,omitempty"`
	// RetryOf is the id of the earlier attempt this push re-sends (same old,
	// new and pack): a client retry after a lost acknowledgement.
	RetryOf int `json:"retry_of,omitempty"`
	// Stale marks pushes deliberately built on an outdated old value.
	Stale bool `json:"stale,omitempty"`

	// Read result: every branch ref and its value ("" is absent).
	Refs map[string]string `json:"refs,omitempty"`
	// Final marks the post-quiescence reads.
	Final bool `json:"final,omitempty"`

	Result Result `json:"result"`
	Err    string `json:"err,omitempty"`
	Info   string `json:"info,omitempty"`
}

// Recorder collects the history. It is safe for concurrent use.
type Recorder struct {
	clock atomic.Int64
	mu    sync.Mutex
	next  int
	ops   []*Op
}

// Tick returns the next logical timestamp.
func (r *Recorder) Tick() int64 { return r.clock.Add(1) }

// Begin allocates an operation and stamps its invoke time.
func (r *Recorder) Begin(kind Kind, worker int, node string) *Op {
	r.mu.Lock()
	r.next++
	op := &Op{ID: r.next, Worker: worker, Kind: kind, Node: node}
	r.ops = append(r.ops, op)
	r.mu.Unlock()
	op.Invoke = r.Tick()
	return op
}

// End stamps the completion time and the result.
func (r *Recorder) End(op *Op, res Result, err error) {
	op.Complete = r.Tick()
	op.Result = res
	if err != nil {
		op.Err = err.Error()
	}
}

// History returns a snapshot of all operations ordered by invoke time.
func (r *Recorder) History() []*Op {
	r.mu.Lock()
	out := append([]*Op(nil), r.ops...)
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Invoke < out[j].Invoke })
	return out
}

// JSON renders the history for offline inspection.
func JSON(h []*Op) []byte {
	b, _ := json.MarshalIndent(h, "", " ")
	return b
}

func short(s string) string {
	if s == "" {
		return "-"
	}
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// String is a one line rendering used in traces.
func (o *Op) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%-4d [%5d..%5d] w%-2d %-7s %-3s", o.ID, o.Invoke, o.Complete, o.Worker, o.Kind, o.Node)
	switch o.Kind {
	case KindPush:
		fmt.Fprintf(&b, " %s %s -> %s", strings.TrimPrefix(o.Ref, "refs/heads/"), short(o.Old), short(o.New))
		if o.RetryOf != 0 {
			fmt.Fprintf(&b, " (retry of #%d)", o.RetryOf)
		}
		if o.Stale {
			b.WriteString(" (stale)")
		}
	case KindRead:
		keys := make([]string, 0, len(o.Refs))
		for k := range o.Refs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, " %s=%s", strings.TrimPrefix(k, "refs/heads/"), short(o.Refs[k]))
		}
		if o.Final {
			b.WriteString(" (final)")
		}
	default:
		if o.Info != "" {
			b.WriteString(" " + o.Info)
		}
	}
	fmt.Fprintf(&b, " => %s", o.Result)
	if o.Err != "" {
		e := o.Err
		if len(e) > 90 {
			e = e[:90] + "..."
		}
		fmt.Fprintf(&b, " (%s)", e)
	}
	return b.String()
}

// Trace renders ops one per line, ordered by invoke time.
func Trace(ops []*Op) string {
	c := append([]*Op(nil), ops...)
	sort.Slice(c, func(i, j int) bool { return c[i].Invoke < c[j].Invoke })
	var b strings.Builder
	for _, o := range c {
		b.WriteString(o.String())
		b.WriteByte('\n')
	}
	return b.String()
}
