package chaos

import (
	"context"
	"strings"
	"sync"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// The wrappers below deliberately break the object store contract. They exist
// to mutation-test the checker: a run against any of them must be reported as
// a violation, otherwise the checker cannot be trusted to catch the same bug
// in the real system.

// DropCAS ignores the PutIf precondition for keys containing KeyContains, so
// two publishers that read the same index both succeed and the second
// silently overwrites the first (a lost update).
type DropCAS struct {
	storage.Store
	KeyContains string
}

func (d *DropCAS) PutIf(ctx context.Context, key string, data []byte, exp storage.Version) (storage.Version, error) {
	if strings.Contains(key, d.KeyContains) {
		return d.Store.Put(ctx, key, data)
	}
	return d.Store.PutIf(ctx, key, data, exp)
}

// StaleProbe makes the freshness probe (GetIfChanged) of keys containing
// KeyContains return a frozen snapshot once AfterVersions distinct versions
// have been seen. It models a replica or a cache in front of the store that
// serves stale data to readers while writers (Get, PutIf) see the truth.
type StaleProbe struct {
	storage.Store
	KeyContains   string
	AfterVersions int

	mu     sync.Mutex
	seen   map[storage.Version]bool
	frozen *struct {
		data []byte
		ver  storage.Version
	}
}

func (s *StaleProbe) GetIfChanged(ctx context.Context, key string, have storage.Version) ([]byte, storage.Version, bool, error) {
	if !strings.Contains(key, s.KeyContains) {
		return s.Store.GetIfChanged(ctx, key, have)
	}
	data, ver, err := s.Store.Get(ctx, key)
	if err != nil {
		return s.Store.GetIfChanged(ctx, key, have)
	}
	s.mu.Lock()
	if s.seen == nil {
		s.seen = map[storage.Version]bool{}
	}
	s.seen[ver] = true
	if s.frozen == nil && len(s.seen) >= s.AfterVersions {
		s.frozen = &struct {
			data []byte
			ver  storage.Version
		}{data, ver}
	}
	fz := s.frozen
	s.mu.Unlock()
	if fz != nil {
		if have == fz.ver {
			return nil, fz.ver, true, nil
		}
		return fz.data, fz.ver, false, nil
	}
	if ver == have {
		return nil, ver, true, nil
	}
	return data, ver, false, nil
}

// DropPuts acknowledges every Every-th Put of a key containing KeyContains
// without storing it: an object store that loses acknowledged writes.
type DropPuts struct {
	storage.Store
	KeyContains string
	Every       int

	mu sync.Mutex
	n  int
}

func (d *DropPuts) Put(ctx context.Context, key string, data []byte) (storage.Version, error) {
	if strings.Contains(key, d.KeyContains) {
		d.mu.Lock()
		d.n++
		drop := d.n%d.Every == 0
		d.mu.Unlock()
		if drop {
			return "dropped", nil
		}
	}
	return d.Store.Put(ctx, key, data)
}
