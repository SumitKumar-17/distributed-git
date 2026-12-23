package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// makeCommit builds a working tree commit and returns its sha and a pack
// containing it, using plain git as the "client".
func makeCommit(t *testing.T) (work, sha string, pack []byte) {
	work = t.TempDir()
	sh(t, work, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(work, "f.txt"), []byte("hello\n"), 0o644)
	sh(t, work, "add", ".")
	sh(t, work, "commit", "-qm", "c1")
	sha = sh(t, work, "rev-parse", "HEAD")
	c := exec.Command("git", "pack-objects", "--revs", "--stdout")
	c.Dir = work
	c.Stdin = strings.NewReader(sha + "\n")
	var out bytes.Buffer
	c.Stdout = &out
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return work, sha, out.Bytes()
}

func TestIngestPackAndCASRef(t *testing.T) {
	ctx := context.Background()
	_, sha, pack := makeCommit(t)
	r, err := Init(ctx, filepath.Join(t.TempDir(), "r.git"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.IndexPack(ctx, bytes.NewReader(pack))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckConnected(ctx, []string{sha}); err != nil {
		t.Fatal(err)
	}
	zero := strings.Repeat("0", 40)
	if err := r.UpdateRef(ctx, "refs/heads/main", sha, zero); err != nil {
		t.Fatal(err)
	}
	// Wrong expected old value must be rejected by git's own CAS.
	if err := r.UpdateRef(ctx, "refs/heads/main", sha, "1111111111111111111111111111111111111111"); err == nil {
		t.Fatal("stale old value accepted")
	}
	refs, _ := r.Refs(ctx)
	if refs["refs/heads/main"] != sha {
		t.Fatal(refs)
	}
	if err := r.Fsck(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.UpdateRef(ctx, "refs/heads/main", zero, sha); err != nil {
		t.Fatal(err)
	}
}

func TestCheckConnectedDetectsMissing(t *testing.T) {
	ctx := context.Background()
	_, sha, _ := makeCommit(t)
	r, _ := Init(ctx, filepath.Join(t.TempDir(), "r.git"))
	if err := r.CheckConnected(ctx, []string{sha}); err == nil {
		t.Fatal("expected missing object error")
	}
}

func TestRefTxnPrepareCommitAbort(t *testing.T) {
	ctx := context.Background()
	_, sha, pack := makeCommit(t)
	r, _ := Init(ctx, filepath.Join(t.TempDir(), "r.git"))
	if _, err := r.IndexPack(ctx, bytes.NewReader(pack)); err != nil {
		t.Fatal(err)
	}
	zero := strings.Repeat("0", 40)
	// Abort leaves nothing behind and releases the lock.
	tx, err := r.BeginRefTxn(ctx, []RefChange{{"refs/heads/main", zero, sha}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.BeginRefTxn(ctx, []RefChange{{"refs/heads/main", zero, sha}}); err == nil {
		t.Fatal("second transaction on a locked ref must fail")
	}
	if err := tx.Abort(); err != nil {
		t.Fatal(err)
	}
	if refs, _ := r.Refs(ctx); len(refs) != 0 {
		t.Fatalf("abort changed refs: %v", refs)
	}
	// Commit publishes.
	tx, err = r.BeginRefTxn(ctx, []RefChange{{"refs/heads/main", zero, sha}})
	if err != nil {
		t.Fatal(err)
	}
	if refs, _ := r.Refs(ctx); len(refs) != 0 {
		t.Fatal("prepared updates must not be visible")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if refs, _ := r.Refs(ctx); refs["refs/heads/main"] != sha {
		t.Fatal("commit did not publish")
	}
	// Wrong old value fails at prepare.
	if _, err := r.BeginRefTxn(ctx, []RefChange{{"refs/heads/main", zero, sha}}); err == nil {
		t.Fatal("stale old value must fail prepare")
	}
}
