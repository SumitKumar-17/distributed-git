// Package replication carries optimistic update notifications between nodes
// over UDP. A datagram is only a hint that a repository advanced; receivers
// always verify against the object store. Losing, duplicating or reordering
// datagrams therefore costs latency, never correctness.
package replication

import (
	"context"
	"encoding/binary"
	"errors"
	"math/rand"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	magic0, magic1 = 'D', 'G'
	protoVersion   = 1
	typeUpdate     = 1
	headerLen      = 4 + 8 + 6
)

// Hint says "repo reached seq, with index version etag, according to node".
type Hint struct {
	Repo string
	Node string
	ETag string
	Seq  uint64
}

var ErrBadDatagram = errors.New("replication: malformed datagram")

func (h Hint) Encode() []byte {
	b := make([]byte, headerLen, headerLen+len(h.Repo)+len(h.Node)+len(h.ETag))
	b[0], b[1], b[2], b[3] = magic0, magic1, protoVersion, typeUpdate
	binary.BigEndian.PutUint64(b[4:], h.Seq)
	binary.BigEndian.PutUint16(b[12:], uint16(len(h.Repo)))
	binary.BigEndian.PutUint16(b[14:], uint16(len(h.Node)))
	binary.BigEndian.PutUint16(b[16:], uint16(len(h.ETag)))
	b = append(b, h.Repo...)
	b = append(b, h.Node...)
	return append(b, h.ETag...)
}

func DecodeHint(b []byte) (Hint, error) {
	if len(b) < headerLen || b[0] != magic0 || b[1] != magic1 || b[2] != protoVersion || b[3] != typeUpdate {
		return Hint{}, ErrBadDatagram
	}
	rl, nl, el := int(binary.BigEndian.Uint16(b[12:])), int(binary.BigEndian.Uint16(b[14:])), int(binary.BigEndian.Uint16(b[16:]))
	if len(b) != headerLen+rl+nl+el {
		return Hint{}, ErrBadDatagram
	}
	p := b[headerLen:]
	return Hint{Seq: binary.BigEndian.Uint64(b[4:]), Repo: string(p[:rl]), Node: string(p[rl : rl+nl]), ETag: string(p[rl+nl:])}, nil
}

// Gossiper sends and receives hints. Drop and Delay inject network faults.
type Gossiper struct {
	Self    string
	conn    *net.UDPConn
	handler func(Hint)

	mu    sync.Mutex
	peers map[string]*net.UDPAddr
	seen  map[string]uint64 // repo -> highest seq already acted on

	dropRate atomic.Uint64 // float64 bits
	delayNs  atomic.Int64
	jitterNs atomic.Int64

	Sent, Received, Dropped, Duplicates, Stale, Malformed atomic.Int64
}

func NewGossiper(self, listen string, handler func(Hint)) (*Gossiper, error) {
	addr, err := net.ResolveUDPAddr("udp", listen)
	if err != nil {
		return nil, err
	}
	c, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, err
	}
	return &Gossiper{Self: self, conn: c, handler: handler, peers: map[string]*net.UDPAddr{}, seen: map[string]uint64{}}, nil
}

func (g *Gossiper) Addr() string { return g.conn.LocalAddr().String() }

// SetPeers replaces the peer set (name -> udp address). Unresolvable entries are skipped.
func (g *Gossiper) SetPeers(peers map[string]string) {
	m := map[string]*net.UDPAddr{}
	for n, a := range peers {
		if n == g.Self {
			continue
		}
		if ua, err := net.ResolveUDPAddr("udp", a); err == nil {
			m[n] = ua
		}
	}
	g.mu.Lock()
	g.peers = m
	g.mu.Unlock()
}

// SetFaults configures outgoing datagram loss (0..1) and delay with jitter.
// Applying faults at the receiver makes loss and reordering reproducible for
// every node, so they are applied on receive.
func (g *Gossiper) SetFaults(dropRate float64, delay, jitter time.Duration) {
	g.dropRate.Store(uint64(dropRate * 1e9))
	g.delayNs.Store(int64(delay))
	g.jitterNs.Store(int64(jitter))
}

// Broadcast sends a hint to every peer. Errors are ignored by design.
func (g *Gossiper) Broadcast(h Hint) {
	h.Node = g.Self
	b := h.Encode()
	g.mu.Lock()
	peers := make([]*net.UDPAddr, 0, len(g.peers))
	for _, a := range g.peers {
		peers = append(peers, a)
	}
	g.mu.Unlock()
	for _, a := range peers {
		if _, err := g.conn.WriteToUDP(b, a); err == nil {
			g.Sent.Add(1)
		}
	}
}

// Run receives datagrams until ctx is cancelled.
func (g *Gossiper) Run(ctx context.Context) {
	go func() { <-ctx.Done(); g.conn.Close() }()
	buf := make([]byte, 2048)
	for {
		n, _, err := g.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		g.Received.Add(1)
		pkt := append([]byte(nil), buf[:n]...)
		if rate := float64(g.dropRate.Load()) / 1e9; rate > 0 && rand.Float64() < rate {
			g.Dropped.Add(1)
			continue
		}
		d := time.Duration(g.delayNs.Load())
		if j := g.jitterNs.Load(); j > 0 {
			d += time.Duration(rand.Int63n(j))
		}
		if d > 0 {
			time.AfterFunc(d, func() { g.deliver(pkt) })
		} else {
			g.deliver(pkt)
		}
	}
}

func (g *Gossiper) deliver(pkt []byte) {
	h, err := DecodeHint(pkt)
	if err != nil {
		g.Malformed.Add(1)
		return
	}
	g.mu.Lock()
	hi := g.seen[h.Repo]
	switch {
	case h.Seq == hi && hi != 0:
		g.mu.Unlock()
		g.Duplicates.Add(1)
		return
	case h.Seq < hi:
		g.mu.Unlock()
		g.Stale.Add(1) // out of order: a newer hint was already acted on
		return
	}
	g.seen[h.Repo] = h.Seq
	g.mu.Unlock()
	g.handler(h)
}

// Forget clears dedupe memory for a repo (used after a rebuild or restart).
func (g *Gossiper) Forget(repo string) { g.mu.Lock(); delete(g.seen, repo); g.mu.Unlock() }

// Faults returns the currently configured drop rate and delay.
func (g *Gossiper) Faults() (drop float64, delay time.Duration) {
	return float64(g.dropRate.Load()) / 1e9, time.Duration(g.delayNs.Load())
}
