package storage

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// ErrInjected is the default error returned by an injected fault.
var ErrInjected = errors.New("storage: injected fault")

// Rule describes one injected fault. Ops: get, getifchanged, put, putif,
// delete, list, or "*" for any.
type Rule struct {
	Op          string
	KeyContains string
	// After makes the operation take effect and then report failure, which
	// models "write succeeded but the acknowledgement was lost".
	After bool
	Err   error
	Delay time.Duration
	// Times limits how often the rule fires; 0 means unlimited.
	Times int
	fired int
}

// Faulty wraps a Store and injects failures, delays and outages. It is the
// backbone of the fault-injection test suite.
type Faulty struct {
	Inner Store
	mu    sync.Mutex
	rules []*Rule
	down  bool
	calls map[string]int
}

func NewFaulty(inner Store) *Faulty { return &Faulty{Inner: inner, calls: map[string]int{}} }

func (f *Faulty) AddRule(r Rule) *Rule {
	f.mu.Lock()
	defer f.mu.Unlock()
	rr := r
	f.rules = append(f.rules, &rr)
	return &rr
}

func (f *Faulty) ClearRules() { f.mu.Lock(); f.rules = nil; f.mu.Unlock() }

// SetDown simulates a full object store outage.
func (f *Faulty) SetDown(down bool) { f.mu.Lock(); f.down = down; f.mu.Unlock() }

// Calls returns how many times op was invoked.
func (f *Faulty) Calls(op string) int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls[op] }

func (f *Faulty) match(op, key string) (before, after *Rule, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[op]++
	down = f.down
	for _, r := range f.rules {
		if (r.Op != "*" && r.Op != op) || !contains(key, r.KeyContains) {
			continue
		}
		if r.Times > 0 && r.fired >= r.Times {
			continue
		}
		r.fired++
		if r.After {
			after = r
		} else {
			before = r
		}
		break
	}
	return
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func (r *Rule) err() error {
	if r.Err != nil {
		return r.Err
	}
	return ErrInjected
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run executes fn with fault handling around it.
func (f *Faulty) run(ctx context.Context, op, key string, fn func() error) error {
	before, after, down := f.match(op, key)
	if down {
		return ErrUnavailable
	}
	for _, r := range []*Rule{before, after} {
		if r != nil {
			if err := sleep(ctx, r.Delay); err != nil {
				return err
			}
		}
	}
	if before != nil && (before.Err != nil || before.Delay == 0) {
		return before.err()
	}
	err := fn()
	if after != nil && err == nil {
		return after.err()
	}
	return err
}

func (f *Faulty) Get(ctx context.Context, key string) (d []byte, v Version, err error) {
	err = f.run(ctx, "get", key, func() (e error) { d, v, e = f.Inner.Get(ctx, key); return })
	return
}

func (f *Faulty) GetIfChanged(ctx context.Context, key string, have Version) (d []byte, v Version, nm bool, err error) {
	err = f.run(ctx, "getifchanged", key, func() (e error) { d, v, nm, e = f.Inner.GetIfChanged(ctx, key, have); return })
	return
}

func (f *Faulty) Put(ctx context.Context, key string, data []byte) (v Version, err error) {
	err = f.run(ctx, "put", key, func() (e error) { v, e = f.Inner.Put(ctx, key, data); return })
	return
}

func (f *Faulty) PutIf(ctx context.Context, key string, data []byte, exp Version) (v Version, err error) {
	err = f.run(ctx, "putif", key, func() (e error) { v, e = f.Inner.PutIf(ctx, key, data, exp); return })
	return
}

func (f *Faulty) Delete(ctx context.Context, key string) error {
	return f.run(ctx, "delete", key, func() error { return f.Inner.Delete(ctx, key) })
}

func (f *Faulty) List(ctx context.Context, prefix string) (out []string, err error) {
	err = f.run(ctx, "list", prefix, func() (e error) { out, e = f.Inner.List(ctx, prefix); return })
	return
}
