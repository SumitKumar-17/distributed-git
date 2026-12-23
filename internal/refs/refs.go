// Package refs is the reference transaction manager. It turns "persist
// objects" and "publish ref state" into two explicit steps: Stage uploads
// immutable data, Publish atomically flips visibility through the index CAS.
package refs

import (
	"context"
	"errors"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

type Manager struct {
	Store storage.Store
	Node  string
	Index index.Options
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
func (m *Manager) Commit(ctx context.Context, r Request) (*index.Result, error) {
	e, err := wal.Stage(ctx, m.Store, r.Repo, r.ID, m.Node, r.Pack, r.Updates)
	if err != nil {
		return nil, err
	}
	opt := m.Index
	opt.Node = m.Node
	return index.Publish(ctx, m.Store, e, opt)
}

// IsConflict reports whether err is a lost reference race.
func IsConflict(err error) bool {
	var rc *index.RefConflict
	return errors.As(err, &rc)
}
