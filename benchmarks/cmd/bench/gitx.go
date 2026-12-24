package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Every client uses the same configuration for every system: protocol v0
// (the Halyard node serves v0/v1 only), no auto gc or maintenance, and no
// user or system git config so the host setup cannot leak into results.
var clientCfg = []string{"-c", "protocol.version=0", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "http.postBuffer=1073741824"}

func gitEnv() []string {
	return append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=bench", "GIT_AUTHOR_EMAIL=bench@example.invalid",
		"GIT_COMMITTER_NAME=bench", "GIT_COMMITTER_EMAIL=bench@example.invalid", "LC_ALL=C")
}

// git runs a real git client and returns its output and wall time.
func git(dir string, args ...string) (string, time.Duration, error) {
	return gitEnvRun(dir, nil, args...)
}

func gitEnvRun(dir string, extra []string, args ...string) (string, time.Duration, error) {
	return gitEnvRunCtx(context.Background(), dir, extra, args...)
}

// gitCtx is git with a context: the process is killed when ctx ends.
func gitCtx(ctx context.Context, dir string, args ...string) (string, time.Duration, error) {
	return gitEnvRunCtx(ctx, dir, nil, args...)
}

func gitEnvRunCtx(ctx context.Context, dir string, extra []string, args ...string) (string, time.Duration, error) {
	c := exec.CommandContext(ctx, "git", append(append([]string{}, clientCfg...), args...)...)
	c.Dir = dir
	c.Env = append(gitEnv(), extra...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	t := time.Now()
	err := c.Run()
	d := time.Since(t)
	if err != nil {
		err = fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return strings.TrimSpace(out.String()), d, err
}

func mustGit(dir string, args ...string) string {
	o, _, err := git(dir, args...)
	if err != nil {
		panic(err)
	}
	return o
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// ---- deterministic content generation ----

type gen struct {
	mu    sync.Mutex
	rng   *rand.Rand
	words []string
}

// newGen derives a generator from the run seed and a per-purpose label so that
// changing one workload never perturbs another.
func newGen(seed uint64, label string) *gen {
	var h uint64 = 1469598103934665603
	for _, c := range []byte(label) {
		h = (h ^ uint64(c)) * 1099511628211
	}
	g := &gen{rng: rand.New(rand.NewPCG(seed, h))}
	const letters = "abcdefghijklmnopqrstuvwxyz"
	for i := 0; i < 512; i++ {
		n := 2 + g.rng.IntN(9)
		b := make([]byte, n)
		for j := range b {
			b[j] = letters[g.rng.IntN(len(letters))]
		}
		g.words = append(g.words, string(b))
	}
	return g
}

// text produces source-like, moderately compressible content.
func (g *gen) text(size int) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	var b bytes.Buffer
	b.Grow(size + 64)
	for b.Len() < size {
		for i := 0; i < 8 && b.Len() < size; i++ {
			b.WriteString(g.words[g.rng.IntN(len(g.words))])
			b.WriteByte(' ')
		}
		b.WriteByte('\n')
	}
	return b.Bytes()[:size]
}

// random produces incompressible content.
func (g *gen) random(size int) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := make([]byte, size)
	for i := 0; i+8 <= size; i += 8 {
		v := g.rng.Uint64()
		for j := 0; j < 8; j++ {
			b[i+j] = byte(v >> (8 * j))
		}
	}
	return b
}

const baseDate = 1700000000 // fixed commit timestamps make commit ids reproducible

func commitAll(dir, msg string, n int) error {
	date := fmt.Sprintf("%d +0000", baseDate+n*60)
	env := []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}
	if _, _, err := gitEnvRun(dir, nil, "add", "-A"); err != nil {
		return err
	}
	_, _, err := gitEnvRun(dir, env, "commit", "-q", "-m", msg)
	return err
}

func writeFile(dir, rel string, data []byte) error {
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

// buildSource creates the deterministic source repository for a workload.
func buildSource(dir string, w *wdef, seed uint64) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, _, err := git(dir, "init", "-q", "-b", "main"); err != nil {
		return err
	}
	g := newGen(seed, w.Name)
	for i := 0; i < w.Files; i++ {
		var data []byte
		if w.Binary {
			data = g.random(w.FileSize)
		} else {
			data = g.text(w.FileSize)
		}
		ext := "txt"
		if w.Binary {
			ext = "bin"
		}
		if err := writeFile(dir, fmt.Sprintf("d%03d/f%06d.%s", i%100, i, ext), data); err != nil {
			return err
		}
	}
	return commitAll(dir, "initial", 0)
}

// copyTree copies a directory (including .git) so that each repetition starts
// from byte-identical client state.
func copyTree(src, dst string) error {
	out, err := exec.Command("cp", "-a", src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("cp: %v: %s", err, out)
	}
	return nil
}

func dirBytes(paths ...string) int64 {
	var n int64
	for _, p := range paths {
		filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if fi, e := d.Info(); e == nil {
					n += fi.Size()
				}
			}
			return nil
		})
	}
	return n
}

// ---- resource monitor ----

type monitor struct {
	io0       procIO
	ru0, ruc0 syscall.Rusage
	mem0      runtime.MemStats
	startRSS  float64
	peakRSS   float64
	peakHeap  float64
	stop      chan struct{}
	wg        sync.WaitGroup
}

func startMonitor() *monitor {
	runtime.GC()
	m := &monitor{stop: make(chan struct{})}
	m.io0 = readProcIO()
	syscall.Getrusage(syscall.RUSAGE_SELF, &m.ru0)
	syscall.Getrusage(syscall.RUSAGE_CHILDREN, &m.ruc0)
	runtime.ReadMemStats(&m.mem0)
	m.startRSS = rssMB()
	m.peakRSS, m.peakHeap = m.startRSS, float64(m.mem0.HeapAlloc)/(1<<20)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(20 * time.Millisecond)
		defer t.Stop()
		var ms runtime.MemStats
		for {
			select {
			case <-m.stop:
				return
			case <-t.C:
				if r := rssMB(); r > m.peakRSS {
					m.peakRSS = r
				}
				runtime.ReadMemStats(&ms)
				if h := float64(ms.HeapAlloc) / (1 << 20); h > m.peakHeap {
					m.peakHeap = h
				}
			}
		}
	}()
	return m
}

func (m *monitor) finish() Resources {
	close(m.stop)
	m.wg.Wait()
	io1 := readProcIO()
	var ru1, ruc1 syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru1)
	syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ruc1)
	var ms1 runtime.MemStats
	runtime.ReadMemStats(&ms1)
	r := Resources{
		SelfReadBytes: io1.readBytes - m.io0.readBytes, SelfWriteBytes: io1.writeBytes - m.io0.writeBytes,
		SelfRChar: io1.rchar - m.io0.rchar, SelfWChar: io1.wchar - m.io0.wchar,
		ChildBlocksIn: ruc1.Inblock - m.ruc0.Inblock, ChildBlocksOut: ruc1.Oublock - m.ruc0.Oublock,
		ChildCPUMS: tvMS(ruc1.Utime) + tvMS(ruc1.Stime) - tvMS(m.ruc0.Utime) - tvMS(m.ruc0.Stime),
		SelfCPUMS:  tvMS(ru1.Utime) + tvMS(ru1.Stime) - tvMS(m.ru0.Utime) - tvMS(m.ru0.Stime),
		PeakRSSMB:  m.peakRSS, PeakHeapMB: m.peakHeap, StartRSSMB: m.startRSS,
		TotalAllocMB: float64(ms1.TotalAlloc-m.mem0.TotalAlloc) / (1 << 20),
	}
	r.DiskWriteMBEst = float64(r.SelfWriteBytes+r.ChildBlocksOut*512) / (1 << 20)
	r.DiskReadMBEst = float64(r.SelfReadBytes+r.ChildBlocksIn*512) / (1 << 20)
	return r
}

// dropCaches tries to drop the page cache (needs root). It reports success.
func dropCaches() bool {
	syscall.Sync()
	return os.WriteFile("/proc/sys/vm/drop_caches", []byte("3"), 0o200) == nil
}

func cmdWithStdin(dir, in, name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.Dir = dir
	c.Env = gitEnv()
	c.Stdin = strings.NewReader(in)
	return c
}
