package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
)

// CoordinatorSource polls the coordinator's node list. If the coordinator is
// unreachable it keeps serving the last known set, since routing is advisory.
type CoordinatorSource struct {
	URL string
	mu  sync.Mutex
	cur []scheduler.NodeInfo
}

func (s *CoordinatorSource) Healthy() []scheduler.NodeInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []scheduler.NodeInfo
	for _, n := range s.cur {
		if n.Healthy {
			out = append(out, n)
		}
	}
	return out
}

func (s *CoordinatorSource) Run(ctx context.Context, every time.Duration) {
	cl := &http.Client{Timeout: 2 * time.Second}
	poll := func() {
		req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(s.URL, "/")+"/api/nodes", nil)
		auth.SetService(req)
		resp, err := cl.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		var ns []scheduler.NodeInfo
		if json.NewDecoder(resp.Body).Decode(&ns) == nil {
			s.mu.Lock()
			s.cur = ns
			s.mu.Unlock()
		}
	}
	poll()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			poll()
		}
	}
}
