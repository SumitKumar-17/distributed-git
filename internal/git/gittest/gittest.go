// Package gittest builds real git commits and packs for tests, playing the
// role of an ordinary git client.
package gittest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type Client struct {
	t    testing.TB
	Dir  string
	n    int
	Seed string
}

func NewClient(t testing.TB) *Client {
	c := &Client{t: t, Dir: t.TempDir()}
	c.Git("init", "-q", "-b", "main")
	return c
}

func (c *Client) Git(args ...string) string {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Commit writes a unique file and commits it on the current branch.
func (c *Client) Commit(content string) string {
	c.t.Helper()
	c.n++
	name := fmt.Sprintf("f%03d.txt", c.n)
	if err := os.WriteFile(filepath.Join(c.Dir, name), []byte(content+"\n"), 0o644); err != nil {
		c.t.Fatal(err)
	}
	c.Git("add", ".")
	c.Git("commit", "-qm", "commit "+name)
	return c.Git("rev-parse", "HEAD")
}

// Pack returns a pack with everything reachable from tip and not from base
// (self-contained: objects in base are omitted but never used as delta bases).
func (c *Client) Pack(tip string, base ...string) []byte {
	c.t.Helper()
	in := tip + "\n"
	args := []string{"pack-objects", "--revs", "--stdout"}
	if len(base) > 0 {
		in += "^" + base[0] + "\n"
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = c.Dir
	cmd.Stdin = strings.NewReader(in)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		c.t.Fatal(err)
	}
	return out.Bytes()
}
