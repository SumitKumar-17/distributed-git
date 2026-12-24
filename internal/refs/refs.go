// Package refs is the reference transaction manager. It turns "persist
// objects" and "publish ref state" into two explicit steps: Stage uploads
// immutable data, Publish atomically flips visibility through the index CAS.
// Concurrent publications for one repository are group committed: while one
// index CAS is in flight, new arrivals queue and share the next CAS.
package refs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

type Manager struct {
	Store storage.Store
	Node  string
	Index index.Options
	// NoVerifyStaged opts out of the pre-CAS existence check of the staged
	// entry and pack (index.Options.VerifyStaged), which is on by default. It
	// saves 2 concurrent LIST calls per push and gives up protection against a
	// publisher clock far behind a collector's, see docs/protocol.md.
	NoVerifyStaged bool
	// NoBatch disables group commit (every publication does its own CAS).
	NoBatch bool
	// MaxBatch caps entries per CAS (default 64).
	MaxBatch int
	// Window delays a batch to gather more entries (default 0: only natural
	// batching while a previous CAS is in flight).
	Window time.Duration

	// OnStage and OnPublish observe durable-upload and CAS-publication latency.
	OnStage, OnPublish func(time.Duration)

	Batches, BatchedEntries atomic.Int64

	mu       sync.Mutex
	batchers map[string]*batcher
}

type Request struct {
	Repo string
	// ID is the idempotency key. Clients (or the gateway) must reuse it when
	// retrying the same logical push.
	ID      string
	Pack    []byte
	Updates []wal.RefUpdate
}

// Commit durably stages the push and publishes it. It returns only after the
// index CAS succeeded, which is the acknowledgement point. On a stale
// expected-old value it returns *index.RefConflict and nothing is published
// (the staged objects become garbage for the sweeper).
//
// If the staged entry is past its publish deadline (index.ErrStageExpired, a
// slow batch) or its objects vanished (index.ErrStagedMissing, collected by a
// collector with a skewed clock), Commit stages the push again once under a
// fresh attempt key; the pack is still in memory. A second failure is returned.
func (m *Manager) Commit(ctx context.Context, r Request) (*index.Result, error) {
	res, err := m.commitOnce(ctx, r)
	if errors.Is(err, index.ErrStageExpired) || errors.Is(err, index.ErrStagedMissing) {
		res, err = m.commitOnce(ctx, r)
	}
	return res, err
}

// options returns the index options with the manager defaults applied.
func (m *Manager) options() index.Options {
	opt := m.Index
	opt.Node = m.Node
	opt.VerifyStaged = opt.VerifyStaged || !m.NoVerifyStaged
	return opt
}

func (m *Manager) commitOnce(ctx context.Context, r Request) (*index.Result, error) {
	t0 := time.Now()
	e, err := wal.Stage(ctx, m.Store, r.Repo, r.ID, m.Node, r.Pack, r.Updates)
	if err != nil {
		return nil, err
	}
	if m.OnStage != nil {
		m.OnStage(time.Since(t0))
	}
	if m.OnPublish != nil {
		t1 := time.Now()
		defer func() { m.OnPublish(time.Since(t1)) }()
	}
	if m.NoBatch {
		return index.Publish(ctx, m.Store, e, m.options())
	}
	return m.batcher(r.Repo).submit(ctx, e)
}

// IsConflict reports whether err is a lost reference race.
func IsConflict(err error) bool {
	var rc *index.RefConflict
	return errors.As(err, &rc)
}

type item struct {
	e    *wal.Entry
	done chan index.BatchResult
}

type batcher struct {
	m       *Manager
	repo    string
	mu      sync.Mutex
	queue   []*item
	running bool
}

func (m *Manager) batcher(repo string) *batcher {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.batchers == nil {
		m.batchers = map[string]*batcher{}
	}
	b, ok := m.batchers[repo]
	if !ok {
		b = &batcher{m: m, repo: repo}
		m.batchers[repo] = b
	}
	return b
}

func (b *batcher) submit(ctx context.Context, e *wal.Entry) (*index.Result, error) {
	it := &item{e: e, done: make(chan index.BatchResult, 1)}
	b.mu.Lock()
	b.queue = append(b.queue, it)
	if !b.running {
		b.running = true
		go b.run()
	}
	b.mu.Unlock()
	select {
	case r := <-it.done:
		return r.Result, r.Err
	case <-ctx.Done():
		// The entry may still be published; the caller treats this like a
		// lost acknowledgement and retries with the same id.
		return nil, ctx.Err()
	}
}

func (b *batcher) run() {
	max := b.m.MaxBatch
	if max <= 0 {
		max = 64
	}
	for {
		if b.m.Window > 0 {
			time.Sleep(b.m.Window)
		}
		b.mu.Lock()
		n := min(len(b.queue), max)
		if n == 0 {
			b.running = false
			b.mu.Unlock()
			return
		}
		batch := append([]*item(nil), b.queue[:n]...)
		b.queue = b.queue[n:]
		b.mu.Unlock()

		entries := make([]*wal.Entry, len(batch))
		for i, it := range batch {
			entries[i] = it.e
		}
		opt := b.m.options()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		rs, err := index.PublishBatch(ctx, b.m.Store, entries, opt)
		cancel()
		b.m.Batches.Add(1)
		b.m.BatchedEntries.Add(int64(len(batch)))
		for i, it := range batch {
			if err != nil {
				it.done <- index.BatchResult{Err: err}
			} else {
				it.done <- rs[i]
			}
		}
	}
}
