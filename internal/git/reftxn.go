package git

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// RefTxn is a prepared git reference transaction: the refs are locked and
// their old values verified, and nothing is visible until Commit. It wraps
// `git update-ref --stdin` with start/prepare/commit/abort, which is git's own
// two-phase interface for reference updates.
type RefTxn struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	errb *bytes.Buffer
	done bool
}

// RefChange is one update in a transaction.
type RefChange struct{ Ref, Old, New string }

// BeginRefTxn locks refs and verifies old values. It returns an error (and
// holds no locks) if any old value does not match.
func (r *Repo) BeginRefTxn(ctx context.Context, changes []RefChange) (*RefTxn, error) {
	c := r.cmd(ctx, "update-ref", "--stdin")
	in, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	t := &RefTxn{cmd: c, in: in, out: bufio.NewReader(out), errb: &bytes.Buffer{}}
	c.Stderr = t.errb
	if err := c.Start(); err != nil {
		return nil, err
	}
	zero := strings.Repeat("0", 40)
	var b strings.Builder
	b.WriteString("start\n")
	for _, ch := range changes {
		old := ch.Old
		if old == "" {
			old = zero
		}
		if strings.Trim(ch.New, "0") == "" {
			fmt.Fprintf(&b, "delete %s %s\n", ch.Ref, old)
		} else {
			fmt.Fprintf(&b, "update %s %s %s\n", ch.Ref, ch.New, old)
		}
	}
	b.WriteString("prepare\n")
	if _, err := io.WriteString(in, b.String()); err != nil {
		t.kill()
		return nil, err
	}
	for _, want := range []string{"start: ok", "prepare: ok"} {
		line, err := t.out.ReadString('\n')
		if err != nil || strings.TrimSpace(line) != want {
			t.kill()
			return nil, &Error{Args: []string{"update-ref", "--stdin", "prepare"}, Stderr: t.errb.String() + line, Err: fmt.Errorf("transaction not prepared: %v", err)}
		}
	}
	return t, nil
}

func (t *RefTxn) kill() {
	t.in.Close()
	t.cmd.Process.Kill()
	t.cmd.Wait()
	t.done = true
}

func (t *RefTxn) finish(verb string) error {
	if t.done {
		return fmt.Errorf("git: reference transaction already finished")
	}
	t.done = true
	if _, err := io.WriteString(t.in, verb+"\n"); err != nil {
		t.cmd.Process.Kill()
		t.cmd.Wait()
		return err
	}
	line, rerr := t.out.ReadString('\n')
	t.in.Close()
	werr := t.cmd.Wait()
	if rerr != nil || strings.TrimSpace(line) != verb+": ok" || werr != nil {
		return &Error{Args: []string{"update-ref", "--stdin", verb}, Stderr: t.errb.String() + line, Err: fmt.Errorf("%v %v", rerr, werr)}
	}
	return nil
}

// Commit makes the prepared updates visible and releases the locks.
func (t *RefTxn) Commit() error { return t.finish("commit") }

// Abort releases the locks without changing any ref. Safe after a failed Commit.
func (t *RefTxn) Abort() error {
	if t.done {
		return nil
	}
	return t.finish("abort")
}

// RemoveStaleRefLocks deletes leftover *.lock files under refs/. Only call it
// when no transaction can be in flight on this repository.
func (r *Repo) RemoveStaleRefLocks() int {
	n := 0
	filepath.WalkDir(filepath.Join(r.Dir, "refs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".lock") {
			if os.Remove(p) == nil {
				n++
			}
		}
		return nil
	})
	return n
}
