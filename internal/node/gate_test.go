package node

import (
	"sync/atomic"
	"testing"
	"time"
)

// Item 10: stale lock removal only runs when the caller is the only push of
// the repository, and no push can start while it runs.
func TestExclusivePush(t *testing.T) {
	n := &Node{}
	end1 := n.beginPush("r")
	end2 := n.beginPush("r")
	if n.exclusivePush("r", func() { t.Error("ran with two pushes in flight") }) {
		t.Fatal("exclusive with two pushes")
	}
	end2()
	var inside, started atomic.Bool
	ran := n.exclusivePush("r", func() {
		inside.Store(true)
		go func() { end := n.beginPush("r"); started.Store(true); end() }()
		time.Sleep(100 * time.Millisecond)
		if started.Load() {
			t.Error("a push started during the exclusive section")
		}
	})
	if !ran || !inside.Load() {
		t.Fatal("exclusive section did not run")
	}
	end1()
	deadline := time.Now().Add(2 * time.Second)
	for !started.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !started.Load() {
		t.Fatal("waiting push never resumed")
	}
	if n.pushesActive("r") != 0 {
		t.Fatal("leaked push count")
	}
}
