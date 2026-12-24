package coordinator

import (
	"context"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

const (
	// statsTTL is how long a computed store size is reused.
	statsTTL = 30 * time.Second
	// statsWait bounds how long an overview request waits for a fresh size.
	statsWait = 1500 * time.Millisecond
	// statsRunBudget bounds one background size computation.
	statsRunBudget = 30 * time.Second
	// statsMaxObjects caps the objects sized in one computation.
	statsMaxObjects = 5000
)

// storeStats caches the total byte size of the objects under repos/. The
// computation runs in the background (one at a time) so a slow object store
// never holds up the overview response.
type storeStats struct {
	mu        sync.Mutex
	at        time.Time
	bytes     int64
	truncated bool
	valid     bool
	running   chan struct{} // non-nil while a computation is in flight
}

type sizeResult struct {
	Bytes     int64
	Truncated bool
	Valid     bool
}

// get returns the cached size, starting a refresh when stale and waiting up
// to wait for it. A stale value is returned rather than blocking longer.
func (s *storeStats) get(st storage.Store, keys []string, wait time.Duration) sizeResult {
	s.mu.Lock()
	if s.valid && time.Since(s.at) < statsTTL {
		r := sizeResult{s.bytes, s.truncated, true}
		s.mu.Unlock()
		return r
	}
	done := s.running
	if done == nil {
		done = make(chan struct{})
		s.running = done
		go s.compute(st, keys, done)
	}
	s.mu.Unlock()

	select {
	case <-done:
	case <-time.After(wait):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return sizeResult{s.bytes, s.truncated, s.valid}
}

func (s *storeStats) compute(st storage.Store, keys []string, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), statsRunBudget)
	defer cancel()
	var total int64
	truncated := false
	failed := false
	for i, k := range keys {
		if i >= statsMaxObjects {
			truncated = true
			break
		}
		n, err := storage.SizeOf(ctx, st, k)
		if err != nil {
			if ctx.Err() != nil {
				truncated = true
				failed = true
				break
			}
			continue // object removed since the listing
		}
		total += n
	}
	s.mu.Lock()
	if !failed || !s.valid {
		s.bytes, s.truncated, s.valid, s.at = total, truncated, true, time.Now()
	}
	s.running = nil
	s.mu.Unlock()
	close(done)
}
