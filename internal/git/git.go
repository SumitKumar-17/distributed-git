// Package git wraps the upstream git binary. We never parse packfiles or
// implement the wire protocol ourselves; we only orchestrate git plumbing.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Repo is a local bare repository. It is disposable: it can be deleted and
// rebuilt from object storage at any time.
type Repo struct{ Dir string }

type Error struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	return fmt.Sprintf("git %s: %v: %s", strings.Join(e.Args, " "), e.Err, strings.TrimSpace(e.Stderr))
}
func (e *Error) Unwrap() error { return e.Err }

// Init creates a bare repository with automatic maintenance disabled, since
// compaction is driven by the system, not by git.
func Init(ctx context.Context, dir string) (*Repo, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	r := &Repo{Dir: dir}
	if _, err := r.run(ctx, nil, "init", "--bare", "-q", "--initial-branch=main", "."); err != nil {
		return nil, err
	}
	for _, kv := range [][2]string{{"gc.auto", "0"}, {"receive.autogc", "false"}, {"uploadpack.allowAnySHA1InWant", "false"}, {"core.logAllRefUpdates", "false"}} {
		if _, err := r.run(ctx, nil, "config", kv[0], kv[1]); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func Open(dir string) (*Repo, error) {
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return nil, err
	}
	return &Repo{Dir: dir}, nil
}

func (r *Repo) cmd(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "git", append([]string{"-C", r.Dir}, args...)...)
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return c
}

func (r *Repo) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	c := r.cmd(ctx, args...)
	c.Stdin = stdin
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return out.Bytes(), &Error{Args: args, Stderr: errb.String(), Err: err}
	}
	return out.Bytes(), nil
}

// IndexPack ingests a pack from stdin, completing thin packs against local
// objects, and returns the path of the resulting complete pack file.
func (r *Repo) IndexPack(ctx context.Context, pack io.Reader) (string, error) {
	return r.indexPack(ctx, pack, false)
}

// IndexPackStrict is IndexPack for untrusted input (a client push): it also
// runs git's object checks (the equivalent of receive.fsckObjects), so
// malformed objects and broken links are refused at ingest. Replaying packs
// that are already in the log uses the lenient IndexPack: the log is the truth
// and must stay replayable.
func (r *Repo) IndexPackStrict(ctx context.Context, pack io.Reader) (string, error) {
	return r.indexPack(ctx, pack, true)
}

func (r *Repo) indexPack(ctx context.Context, pack io.Reader, strict bool) (string, error) {
	args := []string{"index-pack", "--stdin", "--fix-thin"}
	if strict {
		args = append(args, "--strict")
	}
	out, err := r.run(ctx, pack, args...)
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return "", fmt.Errorf("git: unexpected index-pack output %q", out)
	}
	return filepath.Join(r.Dir, "objects", "pack", "pack-"+f[1]+".pack"), nil
}

// Refs returns all refs and their object ids.
func (r *Repo) Refs(ctx context.Context) (map[string]string, error) {
	out, err := r.run(ctx, nil, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l == "" {
			continue
		}
		sha, name, _ := strings.Cut(l, " ")
		m[name] = sha
	}
	return m, nil
}

// UpdateRef sets ref to newSHA only if it currently equals oldSHA (git's own
// compare-and-swap). A zero newSHA deletes; a zero oldSHA requires absence.
func (r *Repo) UpdateRef(ctx context.Context, ref, newSHA, oldSHA string) error {
	zero := strings.Repeat("0", 40)
	if oldSHA == "" {
		oldSHA = zero
	}
	if strings.Trim(newSHA, "0") == "" {
		_, err := r.run(ctx, nil, "update-ref", "-d", "--", ref, oldSHA)
		return err
	}
	_, err := r.run(ctx, nil, "update-ref", "--", ref, newSHA, oldSHA)
	return err
}

// HasObject reports whether the object exists locally.
func (r *Repo) HasObject(ctx context.Context, sha string) bool {
	_, err := r.run(ctx, nil, "cat-file", "-e", sha+"^{object}")
	return err == nil
}

// CheckConnected verifies that every object reachable from the given tips
// exists locally (the equivalent of receive-pack's connectivity check).
func (r *Repo) CheckConnected(ctx context.Context, tips []string) error {
	if len(tips) == 0 {
		return nil
	}
	_, err := r.run(ctx, strings.NewReader(strings.Join(tips, "\n")+"\n"), "rev-list", "--objects", "--stdin", "--quiet")
	return err
}

// Fsck runs a full integrity check.
func (r *Repo) Fsck(ctx context.Context) error {
	_, err := r.run(ctx, nil, "fsck", "--no-dangling", "--strict")
	return err
}

// Advertise returns the smart HTTP ref advertisement body for a service
// ("git-upload-pack" or "git-receive-pack"), without the service header.
func (r *Repo) Advertise(ctx context.Context, service string) ([]byte, error) {
	return r.run(ctx, nil, strings.TrimPrefix(service, "git-"), "--stateless-rpc", "--advertise-refs", ".")
}

// Serve runs upload-pack in stateless-rpc mode for one request.
func (r *Repo) ServeUploadPack(ctx context.Context, in io.Reader, out io.Writer) error {
	c := exec.CommandContext(ctx, "git", "upload-pack", "--stateless-rpc", r.Dir)
	c.Stdin, c.Stdout = in, out
	var errb bytes.Buffer
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		return &Error{Args: []string{"upload-pack"}, Stderr: errb.String(), Err: err}
	}
	return nil
}

// Packs lists pack files in the repository.
func (r *Repo) Packs() ([]string, error) {
	m, err := filepath.Glob(filepath.Join(r.Dir, "objects", "pack", "*.pack"))
	sort.Strings(m)
	return m, err
}

var ErrNotARepo = errors.New("git: not a repository")

// PackReachable builds one self-contained pack of everything reachable from
// tips. It is deterministic about content (exactly the reachable set), which
// is what a snapshot needs, independent of the local pack layout.
func (r *Repo) PackReachable(ctx context.Context, tips []string) ([]byte, error) {
	if len(tips) == 0 {
		return nil, nil
	}
	c := r.cmd(ctx, "pack-objects", "--revs", "--stdout", "-q")
	c.Stdin = strings.NewReader(strings.Join(tips, "\n") + "\n")
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return nil, &Error{Args: []string{"pack-objects"}, Stderr: errb.String(), Err: err}
	}
	return out.Bytes(), nil
}

// RepackLocal consolidates local packs. Unreachable objects are kept loose
// (-A) because a concurrent push may have ingested objects whose refs are not
// updated yet.
func (r *Repo) RepackLocal(ctx context.Context) error {
	_, err := r.run(ctx, nil, "repack", "-A", "-d", "-q")
	return err
}

// PackRange builds a pack of everything reachable from tips but not from
// excl: the objects a replica holding the excl state needs to reach tips.
func (r *Repo) PackRange(ctx context.Context, tips, excl []string) ([]byte, error) {
	if len(tips) == 0 {
		return nil, nil
	}
	var in strings.Builder
	for _, t := range tips {
		in.WriteString(t + "\n")
	}
	for _, x := range excl {
		in.WriteString("^" + x + "\n")
	}
	c := r.cmd(ctx, "pack-objects", "--revs", "--stdout", "-q")
	c.Stdin = strings.NewReader(in.String())
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return nil, &Error{Args: []string{"pack-objects"}, Stderr: errb.String(), Err: err}
	}
	return out.Bytes(), nil
}

// Intact is a stat-only check that the directory still has the three things
// git needs to recognise a bare repository: HEAD, objects/ and refs/. It does
// not spawn a process.
func (r *Repo) Intact() bool {
	if st, err := os.Stat(filepath.Join(r.Dir, "HEAD")); err != nil || st.IsDir() {
		return false
	}
	for _, d := range []string{"objects", "refs"} {
		if st, err := os.Stat(filepath.Join(r.Dir, d)); err != nil || !st.IsDir() {
			return false
		}
	}
	return true
}

// HasAnyRef reports whether at least one ref exists, without spawning git: a
// loose ref file under refs/ or an entry in packed-refs. It stops at the
// first hit, so it is a handful of stat calls for a healthy repository.
func (r *Repo) HasAnyRef() bool {
	found := false
	filepath.WalkDir(filepath.Join(r.Dir, "refs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasSuffix(p, ".lock") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if found {
		return true
	}
	if b, err := os.ReadFile(filepath.Join(r.Dir, "packed-refs")); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if l != "" && l[0] != '#' && l[0] != '^' {
				return true
			}
		}
	}
	return false
}

// HasAnyObjects reports whether the object database holds at least one pack
// or loose object directory (a directory listing, no process).
func (r *Repo) HasAnyObjects() bool {
	if f, err := os.Open(filepath.Join(r.Dir, "objects", "pack")); err == nil {
		names, _ := f.Readdirnames(1)
		f.Close()
		if len(names) > 0 {
			return true
		}
	}
	m, err := os.ReadDir(filepath.Join(r.Dir, "objects"))
	if err != nil {
		return false
	}
	for _, e := range m {
		if e.IsDir() && len(e.Name()) == 2 {
			return true
		}
	}
	return false
}
