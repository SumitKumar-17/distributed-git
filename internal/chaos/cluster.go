package chaos

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/replication"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
)

// ClusterConfig describes the in-process cluster under test.
type ClusterConfig struct {
	Nodes int
	// AntiEntropy is the background verification period of every node.
	AntiEntropy time.Duration
	// ScrubEveryTicks runs a scrub every N anti-entropy ticks.
	ScrubEveryTicks int
	Index           index.Options
	// NoVerifyStaged turns off the nodes' pre-CAS check that staged objects
	// exist. Mutation tests need it: with the check on, a store that loses
	// acknowledged WAL writes is detected and defended against, so it is no
	// longer a bug the checker must find.
	NoVerifyStaged bool
	// StoreWrap, if set, wraps the shared memory store below the fault
	// injector (used to plant bugs for mutation tests).
	StoreWrap func(storage.Store) storage.Store
	// NodeWrap, if set, wraps the store as seen by one node (outermost layer).
	NodeWrap func(name string, s storage.Store) storage.Store
}

// Slot is one node position: it survives restarts (same name, same data dir).
type Slot struct {
	Name string
	Dir  string

	mu     sync.Mutex
	n      *node.Node
	g      *replication.Gossiper
	ctx    context.Context
	cancel context.CancelFunc
}

// Cluster is a set of nodes sharing one object store. Mem is the truth;
// Faulty injects faults in front of it for the nodes only.
type Cluster struct {
	tb     TB
	cfg    ClusterConfig
	Mem    *storage.Memory
	Faulty *storage.Faulty
	Slots  []*Slot

	root   context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
	shared storage.Store
}

// NewCluster starts cfg.Nodes nodes named n1..nK.
func NewCluster(tb TB, cfg ClusterConfig) *Cluster {
	tb.Helper()
	if cfg.AntiEntropy == 0 {
		cfg.AntiEntropy = 30 * time.Millisecond
	}
	if cfg.ScrubEveryTicks == 0 {
		cfg.ScrubEveryTicks = 5
	}
	c := &Cluster{tb: tb, cfg: cfg, Mem: storage.NewMemory()}
	var inner storage.Store = c.Mem
	if cfg.StoreWrap != nil {
		inner = cfg.StoreWrap(inner)
	}
	c.Faulty = storage.NewFaulty(inner)
	c.shared = c.Faulty
	c.root, c.stop = context.WithCancel(context.Background())
	for i := 1; i <= cfg.Nodes; i++ {
		s := &Slot{Name: fmt.Sprintf("n%d", i), Dir: filepath.Join(tb.TempDir(), "data")}
		c.Slots = append(c.Slots, s)
		c.start(s)
	}
	c.syncPeers()
	tb.Cleanup(c.Close)
	return c
}

func (c *Cluster) store(name string) storage.Store {
	if c.cfg.NodeWrap != nil {
		return c.cfg.NodeWrap(name, c.shared)
	}
	return c.shared
}

func (c *Cluster) start(s *Slot) {
	n, err := node.New(node.Config{Name: s.Name, Store: c.store(s.Name), DataDir: s.Dir, Log: testkit.Quiet,
		ScrubEveryTicks: c.cfg.ScrubEveryTicks, Index: c.cfg.Index, NoVerifyStaged: c.cfg.NoVerifyStaged})
	if err != nil {
		c.tb.Fatal(err)
	}
	g, err := replication.NewGossiper(s.Name, "127.0.0.1:0", n.HandleHint)
	if err != nil {
		c.tb.Fatal(err)
	}
	ctx, cancel := context.WithCancel(c.root)
	n.AttachGossip(ctx, g)
	c.wg.Add(2)
	go func() { defer c.wg.Done(); g.Run(ctx) }()
	go func() { defer c.wg.Done(); n.RunAntiEntropy(ctx, c.cfg.AntiEntropy) }()
	s.mu.Lock()
	s.n, s.g, s.ctx, s.cancel = n, g, ctx, cancel
	s.mu.Unlock()
}

// syncPeers points every live gossiper at every other live gossiper.
func (c *Cluster) syncPeers() {
	peers := map[string]string{}
	for _, s := range c.Slots {
		s.mu.Lock()
		if s.g != nil && s.ctx.Err() == nil {
			peers[s.Name] = s.g.Addr()
		}
		s.mu.Unlock()
	}
	for _, s := range c.Slots {
		s.mu.Lock()
		if s.g != nil && s.ctx.Err() == nil {
			s.g.SetPeers(peers)
		}
		s.mu.Unlock()
	}
}

// Acquire returns the slot's running node and a context that is cancelled
// when the node is killed, so that in-flight calls die with the process.
func (s *Slot) Acquire() (*node.Node, context.Context, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == nil || s.ctx.Err() != nil {
		return nil, nil, false
	}
	return s.n, s.ctx, true
}

// Up reports whether the node is running.
func (s *Slot) Up() bool { _, _, ok := s.Acquire(); return ok }

// Up lists running slots.
func (c *Cluster) Up() []*Slot {
	var out []*Slot
	for _, s := range c.Slots {
		if s.Up() {
			out = append(out, s)
		}
	}
	return out
}

// Down lists stopped slots.
func (c *Cluster) Down() []*Slot {
	var out []*Slot
	for _, s := range c.Slots {
		if !s.Up() {
			out = append(out, s)
		}
	}
	return out
}

// Kill stops the node: its context is cancelled (in-flight calls abort, its
// gossiper and anti-entropy loop exit) and its disk is left as is.
func (c *Cluster) Kill(s *Slot) {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	c.syncPeers()
}

// Restart starts a fresh process over the same data directory, optionally
// after losing the disk.
func (c *Cluster) Restart(s *Slot, wipe bool) {
	if s.Up() {
		return
	}
	if wipe {
		_ = os.RemoveAll(s.Dir)
	}
	c.start(s)
	c.syncPeers()
}

// WipeDisk replaces the node's disk by an empty one while the node keeps
// running and without taking any lock: total local disk loss under load. The
// old directory is renamed away first, so the loss is atomic as seen by the
// node. (A non-atomic rm -rf racing a read can make git list a half deleted
// repository as having no refs; that is a property of the fault, see
// docs/chaos-testing.md.)
func (c *Cluster) WipeDisk(s *Slot) error {
	trash := fmt.Sprintf("%s.trash-%d", s.Dir, time.Now().UnixNano())
	if err := os.Rename(s.Dir, trash); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	return os.RemoveAll(trash)
}

// SetGossipFaults configures datagram loss and delay on one node's receiver.
func (c *Cluster) SetGossipFaults(s *Slot, drop float64, delay, jitter time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g != nil {
		s.g.SetFaults(drop, delay, jitter)
	}
}

// Heal removes every injected fault and restarts dead nodes (disks intact).
func (c *Cluster) Heal() {
	c.Faulty.ClearRules()
	c.Faulty.SetDown(false)
	for _, s := range c.Slots {
		c.SetGossipFaults(s, 0, 0, 0)
	}
	for _, s := range c.Down() {
		c.Restart(s, false)
	}
}

// Close stops every node and waits for the background loops to exit.
func (c *Cluster) Close() {
	c.stop()
	c.wg.Wait()
}
