// Package faultinjection holds the automated failure scenarios. Each scenario
// states the expected behaviour, injects a real fault, verifies repository
// consistency and acknowledged-commit durability against a freshly
// materialized node, and records recovery time plus lost and duplicated
// operations into results/latest.json (when DGIT_FAULT_REPORT=1).
package faultinjection

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

// Record is one scenario's machine-readable outcome.
type Record struct {
	ID           int     `json:"id"`
	Name         string  `json:"name"`
	Expected     string  `json:"expected"`
	Observed     string  `json:"observed"`
	Passed       bool    `json:"passed"`
	AckedCommits int     `json:"acked_commits"`
	Lost         int     `json:"lost_acked_commits"`
	Duplicated   int     `json:"duplicated_operations"`
	RecoveryMS   float64 `json:"recovery_ms"`
	IndexSeq     uint64  `json:"final_index_seq"`
}

var (
	recMu   sync.Mutex
	records []Record
)

func TestMain(m *testing.M) {
	code := m.Run()
	if os.Getenv("DGIT_FAULT_REPORT") != "" {
		recMu.Lock()
		out := map[string]any{"generated_at": time.Now().UTC(), "scenarios": records}
		b, _ := json.MarshalIndent(out, "", "  ")
		os.WriteFile("results/latest.json", b, 0o644)
		recMu.Unlock()
	}
	os.Exit(code)
}

// H is a scenario harness: a cluster, a git client and bookkeeping.
type H struct {
	t     *testing.T
	rec   Record
	C     *testkit.Cluster
	Mem   *storage.Memory
	F     *storage.Faulty
	Repo  string
	acked []string
	files int
}

func newH(t *testing.T, id int, name, expected string, nodes ...string) *H {
	return newHTuned(t, id, name, expected, nil, nodes...)
}

func newHTuned(t *testing.T, id int, name, expected string, tune func(cfg *node.Config), nodes ...string) *H {
	mem := storage.NewMemory()
	f := storage.NewFaulty(mem)
	h := &H{t: t, Mem: mem, F: f, Repo: "org/repo"}
	h.rec = Record{ID: id, Name: name, Expected: expected}
	h.C = testkit.NewClusterTuned(t, f, tune, nodes...)
	return h
}

// Client is a working copy bound to a remote URL.
type Client struct {
	h   *H
	Dir string
}

func (h *H) NewClient(url string) *Client {
	dir := h.t.TempDir()
	testkit.MustGit(h.t, dir, "init", "-q", "-b", "main")
	testkit.MustGit(h.t, dir, "remote", "add", "origin", url)
	return &Client{h: h, Dir: dir}
}

func (c *Client) SetURL(url string) {
	testkit.MustGit(c.h.t, c.Dir, "remote", "set-url", "origin", url)
}

// Commit makes a local commit and returns its sha.
func (c *Client) Commit() string {
	c.h.files++
	return testkit.Commit(c.h.t, c.Dir, fmt.Sprintf("f%03d", c.h.files), fmt.Sprint(c.h.files))
}

// Push pushes main; on success the commit counts as acknowledged.
func (c *Client) Push() (sha, out string, err error) {
	sha = testkit.MustGit(c.h.t, c.Dir, "rev-parse", "HEAD")
	out, err = testkit.Git(c.h.t, c.Dir, "push", "origin", "main")
	if err == nil {
		c.h.Ack(sha)
	}
	return
}

// CommitPush commits and pushes.
func (c *Client) CommitPush() (string, string, error) { c.Commit(); return c.Push() }

func (h *H) Ack(sha string) { h.acked = append(h.acked, sha) }

// Verify materializes the repository on a brand new node from object storage
// only and checks invariants. wantSeq < 0 skips the sequence check.
func (h *H) Verify(wantSeq int) *index.Index {
	h.t.Helper()
	// Heal the object store view for the verifier: faults are a property of the
	// scenario's nodes, the verifier reads the truth.
	v := testkit.NewCluster(h.t, h.Mem, "verifier")
	lr, err := v.Nodes["verifier"].Fresh(context.Background(), h.Repo)
	if err != nil {
		h.t.Fatalf("verifier could not materialize the repository: %v", err)
	}
	if err := lr.Fsck(context.Background()); err != nil {
		h.t.Fatalf("fsck: %v", err)
	}
	ctx := context.Background()
	refs, _ := lr.Refs(ctx)
	head := refs["refs/heads/main"]
	lost := 0
	for _, sha := range h.acked {
		if !lr.HasObject(ctx, sha) {
			lost++
			continue
		}
		if err := mergeBase(lr.Dir, sha, head); err != nil {
			lost++
		}
	}
	idx, _, err := index.Load(ctx, h.Mem, h.Repo)
	if err != nil {
		h.t.Fatal(err)
	}
	dups := 0
	seenID := map[string]bool{}
	seenTrans := map[string]bool{}
	next := uint64(1)
	for _, p := range idx.Entries {
		if seenID[p.ID] {
			dups++
		}
		seenID[p.ID] = true
		if p.Start() != next {
			h.t.Errorf("index pointers do not tile the sequence at %d", next)
		}
		next = p.Seq + 1
		e, err := wal.Load(ctx, h.Mem, p.Key)
		if err != nil {
			h.t.Errorf("published entry %s unreadable: %v", p.Key, err)
			continue
		}
		for _, u := range e.RefUpdates {
			k := u.Ref + u.Old + u.New
			if seenTrans[k] && !wal.IsZero(u.Old) {
				dups++
			}
			seenTrans[k] = true
		}
	}
	h.rec.AckedCommits, h.rec.Lost, h.rec.Duplicated, h.rec.IndexSeq = len(h.acked), lost, dups, idx.LastSeq
	if lost > 0 {
		h.t.Errorf("%d acknowledged commits were lost", lost)
	}
	if dups > 0 {
		h.t.Errorf("%d duplicated operations", dups)
	}
	if wantSeq >= 0 && int(idx.LastSeq) != wantSeq {
		h.t.Errorf("index last_seq=%d, want %d", idx.LastSeq, wantSeq)
	}
	return idx
}

func mergeBase(dir, anc, head string) error {
	_, err := gitIn(dir, "merge-base", "--is-ancestor", anc, head)
	return err
}

func gitIn(dir string, args ...string) (string, error) {
	return runGit(dir, args...)
}

// Recover polls fn until it succeeds and records the elapsed time.
func (h *H) Recover(fn func() error) {
	h.t.Helper()
	start := time.Now()
	deadline := start.Add(30 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		if err = fn(); err == nil {
			h.rec.RecoveryMS = float64(time.Since(start).Microseconds()) / 1000
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("did not recover: %v", err)
}

// Done stores the record. Call via defer after setting Observed.
func (h *H) Done(observed string) {
	h.rec.Observed = observed
	h.rec.Passed = !h.t.Failed()
	recMu.Lock()
	records = append(records, h.rec)
	recMu.Unlock()
	h.t.Logf("scenario %d %q: %s (acked=%d lost=%d dup=%d recovery=%.1fms)", h.rec.ID, h.rec.Name, observed,
		h.rec.AckedCommits, h.rec.Lost, h.rec.Duplicated, h.rec.RecoveryMS)
}

func seedRepo(h *H, node string) *Client {
	c := h.NewClient(h.C.URL(node, h.Repo))
	c.Commit()
	if _, out, err := c.Push(); err != nil {
		h.t.Fatalf("seed push: %v\n%s", err, out)
	}
	return c
}

var _ = filepath.Join
var _ = strings.TrimSpace
