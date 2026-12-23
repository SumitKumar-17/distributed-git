package sim

import (
	"container/heap"
	"math/rand/v2"
)

type event struct {
	at  float64
	seq uint64
	fn  func()
}

type eventHeap []event

func (h eventHeap) Len() int { return len(h) }
func (h eventHeap) Less(i, j int) bool {
	if h[i].at != h[j].at {
		return h[i].at < h[j].at
	}
	return h[i].seq < h[j].seq
}
func (h eventHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *eventHeap) Push(x any)   { *h = append(*h, x.(event)) }
func (h *eventHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = event{}
	*h = old[:n-1]
	return e
}

// Engine is a single threaded event loop. Events with equal timestamps run in
// scheduling order, which makes runs deterministic.
type Engine struct {
	now     float64
	seq     uint64
	q       eventHeap
	stopped bool
	Events  uint64 // number of events executed
}

// Now returns the current simulated time in milliseconds.
func (e *Engine) Now() float64 { return e.now }

// At schedules fn at absolute time t (clamped to now).
func (e *Engine) At(t float64, fn func()) {
	if t < e.now {
		t = e.now
	}
	e.seq++
	heap.Push(&e.q, event{at: t, seq: e.seq, fn: fn})
}

// After schedules fn d milliseconds from now.
func (e *Engine) After(d float64, fn func()) { e.At(e.now+d, fn) }

// Stop makes Run return after the current event.
func (e *Engine) Stop() { e.stopped = true }

// Run executes events until the queue is empty, Stop is called or the next
// event is later than until (use a negative until for no horizon).
func (e *Engine) Run(until float64) {
	for len(e.q) > 0 && !e.stopped {
		if until >= 0 && e.q[0].at > until {
			e.now = until
			return
		}
		ev := heap.Pop(&e.q).(event)
		e.now = ev.at
		e.Events++
		ev.fn()
	}
}

// Station is a FIFO queue in front of Servers identical servers. It is the
// building block for CPU cores, locks (Servers=1) and rate limited endpoints.
type Station struct {
	eng     *Engine
	Servers int
	busy    int
	queue   []job
	// accounting
	BusyTime  float64 // sum of service time started (server-ms)
	Completed uint64
	lastQ     float64
	QArea     float64 // integral of queue length over time
	Name      string
}

type job struct {
	svc  float64
	done func()
	enq  float64
}

// NewStation creates a station with n servers.
func NewStation(e *Engine, name string, n int) *Station {
	if n < 1 {
		n = 1
	}
	return &Station{eng: e, Servers: n, Name: name}
}

func (s *Station) account() {
	s.QArea += float64(len(s.queue)) * (s.eng.now - s.lastQ)
	s.lastQ = s.eng.now
}

// Submit enqueues a job needing svc ms of service. done runs on completion.
func (s *Station) Submit(svc float64, done func()) {
	s.account()
	if s.busy < s.Servers {
		s.start(job{svc: svc, done: done, enq: s.eng.now})
		return
	}
	s.queue = append(s.queue, job{svc: svc, done: done, enq: s.eng.now})
}

func (s *Station) start(j job) {
	s.busy++
	s.BusyTime += j.svc
	s.eng.After(j.svc, func() {
		s.busy--
		s.Completed++
		s.account()
		if len(s.queue) > 0 && s.busy < s.Servers {
			nj := s.queue[0]
			s.queue[0] = job{}
			s.queue = s.queue[1:]
			s.start(nj)
		}
		if j.done != nil {
			j.done()
		}
	})
}

// QueueLen is the number of waiting (not in service) jobs.
func (s *Station) QueueLen() int { return len(s.queue) }

// Utilization is the mean fraction of servers busy over [0, now].
func (s *Station) Utilization() float64 {
	if s.eng.now <= 0 {
		return 0
	}
	return s.BusyTime / (s.eng.now * float64(s.Servers))
}

// RNG helpers. Each model derives independent streams from one seed so adding
// a draw in one component does not perturb another.
func NewRand(seed, stream uint64) *rand.Rand {
	// SplitMix-style scrambling so adjacent seeds give unrelated streams.
	return rand.New(rand.NewPCG(splitmix(seed), splitmix(stream^0x9e3779b97f4a7c15)))
}

func splitmix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// Mutex is a FIFO lock whose holder releases it explicitly (a lock held across
// several asynchronous steps, unlike a Station whose service time is known up
// front).
type Mutex struct {
	held     bool
	waiters  []func()
	eng      *Engine
	HeldTime float64
	since    float64
}

func NewMutex(e *Engine) *Mutex { return &Mutex{eng: e} }

// Acquire runs fn once the lock is held by the caller.
func (m *Mutex) Acquire(fn func()) {
	if !m.held {
		m.held = true
		m.since = m.eng.now
		fn()
		return
	}
	m.waiters = append(m.waiters, fn)
}

// Release hands the lock to the next waiter (via the event queue, at the same
// timestamp, to keep stacks shallow and ordering deterministic).
func (m *Mutex) Release() {
	m.HeldTime += m.eng.now - m.since
	if len(m.waiters) == 0 {
		m.held = false
		return
	}
	fn := m.waiters[0]
	m.waiters[0] = nil
	m.waiters = m.waiters[1:]
	m.since = m.eng.now
	m.eng.After(0, fn)
}

// Utilization is the fraction of [0, now] the lock was held.
func (m *Mutex) Utilization() float64 {
	h := m.HeldTime
	if m.held {
		h += m.eng.now - m.since
	}
	if m.eng.now <= 0 {
		return 0
	}
	return h / m.eng.now
}
