package node

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// refLocks serializes pushes to one ref of one repository inside this
// process. A push holds its refs from before the local preparation until its
// local commit, so a second push to the same ref never meets git's own ref
// lock (which would look like a transient local failure) but waits and then
// either conflicts cleanly or proceeds.
type refLocks struct {
	mu sync.Mutex
	m  map[string]*refLock
}

type refLock struct {
	ch    chan struct{}
	users int
}

func (l *refLocks) get(key string) *refLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]*refLock{}
	}
	e, ok := l.m[key]
	if !ok {
		e = &refLock{ch: make(chan struct{}, 1)}
		l.m[key] = e
	}
	e.users++
	return e
}

func (l *refLocks) put(key string, e *refLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.users--; e.users == 0 {
		delete(l.m, key)
	}
}

func (n *Node) pushLockWait() time.Duration {
	if n.Cfg.PushLockWait > 0 {
		return n.Cfg.PushLockWait
	}
	return 30 * time.Second
}

// lockRefs acquires the per-(repo, ref) locks in sorted order (so concurrent
// multi-ref pushes cannot deadlock). The wait is bounded and honours ctx.
func (n *Node) lockRefs(ctx context.Context, repo string, refs []string) (func(), error) {
	keys := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, r := range refs {
		k := repo + "\x00" + r
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	timer := time.NewTimer(n.pushLockWait())
	defer timer.Stop()
	type held struct {
		key string
		e   *refLock
	}
	var got []held
	release := func() {
		for i := len(got) - 1; i >= 0; i-- {
			<-got[i].e.ch
			n.refLocks.put(got[i].key, got[i].e)
		}
	}
	for _, k := range keys {
		e := n.refLocks.get(k)
		select {
		case e.ch <- struct{}{}:
			got = append(got, held{k, e})
		case <-ctx.Done():
			n.refLocks.put(k, e)
			release()
			return nil, ctx.Err()
		case <-timer.C:
			n.refLocks.put(k, e)
			release()
			return nil, fmt.Errorf("%w: another push to the same ref is taking too long", ErrRetryable)
		}
	}
	return release, nil
}

// pushGate counts the pushes in flight per repository and lets one of them
// run exclusively (stale lock cleanup).
type pushGate struct {
	mu   sync.Mutex
	cond *sync.Cond
	m    map[string]*gateState
}

type gateState struct {
	active   int
	clearing bool
}

func (g *pushGate) init() {
	if g.cond == nil {
		g.cond = sync.NewCond(&g.mu)
		g.m = map[string]*gateState{}
	}
}

// beginPush registers a push of repo and returns its end function. It waits
// while an exclusive section for the repository is running.
func (n *Node) beginPush(repo string) func() {
	g := &n.gate
	g.mu.Lock()
	g.init()
	var st *gateState
	for {
		if st = g.m[repo]; st == nil {
			st = &gateState{}
			g.m[repo] = st
		}
		if !st.clearing {
			break
		}
		g.cond.Wait() // the state may be replaced meanwhile: look it up again
	}
	st.active++
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		if st.active--; st.active == 0 && !st.clearing {
			delete(g.m, repo)
		}
		g.mu.Unlock()
	}
}

// pushesActive is the number of pushes of repo between their start and end.
func (n *Node) pushesActive(repo string) int {
	g := &n.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	if st := g.m[repo]; st != nil {
		return st.active
	}
	return 0
}

// exclusivePush runs fn if the calling push is the only one in flight on
// repo, keeping new pushes of that repository waiting meanwhile. It reports
// whether fn ran. The caller must be a push (it counts itself).
func (n *Node) exclusivePush(repo string, fn func()) bool {
	g := &n.gate
	g.mu.Lock()
	g.init()
	st := g.m[repo]
	if st == nil || st.active != 1 || st.clearing {
		g.mu.Unlock()
		return false
	}
	st.clearing = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		st.clearing = false
		g.cond.Broadcast()
		g.mu.Unlock()
	}()
	fn()
	return true
}
