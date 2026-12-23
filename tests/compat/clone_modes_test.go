package compat

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestShallowCloneDeepenAndPush(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		seeded(t, tg.URL("o/r"), 6)
		{
			s := clone(t, tg.Alt("o/r"), "--depth=2", "--no-single-branch")
			if n := must(t, s, "rev-list", "--count", "HEAD"); n != "2" {
				t.Fatalf("depth=2 clone has %s commits", n)
			}
			if must(t, s, "rev-parse", "--is-shallow-repository") != "true" {
				t.Fatal("not shallow")
			}
			must(t, s, "fetch", "-q", "--deepen=2")
			if n := must(t, s, "rev-list", "--count", "HEAD"); n != "4" {
				t.Fatalf("deepen: %s commits, want 4", n)
			}
			// Pushing from a shallow clone sends "shallow" lines before the commands.
			commit(t, s, "fromshallow.txt", "x\n")
			must(t, s, "push", "-q", "origin", "HEAD:main")
			full := clone(t, tg.URL("o/r"))
			if full == "" || rev(t, full, "HEAD") != rev(t, s, "HEAD") {
				t.Fatal("push from shallow clone lost")
			}
			must(t, full, "fsck", "--no-dangling")
			must(t, s, "fetch", "-q", "--unshallow")
			if must(t, s, "rev-parse", "--is-shallow-repository") != "false" {
				t.Fatal("still shallow after unshallow")
			}
		}
	})
}

func TestShallowSince(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		seeded(t, tg.URL("o/r"), 3)
		s := clone(t, tg.URL("o/r"), "--shallow-since=2000-01-01")
		if n := must(t, s, "rev-list", "--count", "HEAD"); n != "3" {
			t.Fatalf("got %s", n)
		}
	})
}

// Partial clone: the server enables uploadpack.allowFilter, so blob:none is
// honoured (protocol v2) and missing blobs are fetched lazily on checkout.
func TestPartialCloneBlobNone(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := newRepo(t, tg.URL("o/r"))
		commit(t, a, "big.txt", strings.Repeat("hello partial\n", 1000))
		commit(t, a, "small.txt", "s\n")
		must(t, a, "push", "-q", "origin", "main")
		for _, mode := range []string{"2", "0"} {
			dst := filepath.Join(t.TempDir(), "p")
			out, err := run(t, t.TempDir(), nil, "-c", "protocol.version="+mode, "clone", "--filter=blob:none", "--no-checkout", tg.Alt("o/r"), dst)
			if err != nil {
				t.Fatalf("v%s partial clone failed: %v\n%s", mode, err, out)
			}
			if strings.Contains(out, "filtering not recognized") {
				t.Fatalf("v%s: server ignored the filter:\n%s", mode, out)
			}
			if got := must(t, dst, "config", "remote.origin.partialclonefilter"); got != "blob:none" {
				t.Fatalf("v%s: not a partial clone (%q)", mode, got)
			}
			// Blobs are absent until needed, then fetched lazily (a want of an
			// individual blob).
			missing := must(t, dst, "rev-list", "--objects", "--missing=print", "--all")
			if !strings.Contains(missing, "?") {
				t.Fatalf("v%s: no blobs were omitted:\n%s", mode, missing)
			}
			if mode == "2" {
				must(t, dst, "checkout", "-q", "main")
				if b, _ := os.ReadFile(filepath.Join(dst, "big.txt")); len(b) == 0 {
					t.Fatal("lazy blob fetch produced an empty file")
				}
			}
		}
	})
}

func TestEmptyRepoCloneWarns(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		dst := filepath.Join(t.TempDir(), "e")
		out, err := run(t, t.TempDir(), nil, "clone", tg.URL("o/empty"), dst)
		if err != nil {
			t.Fatalf("clone of empty repo failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "empty repository") {
			t.Fatalf("no empty repository warning:\n%s", out)
		}
		// It must be pushable afterwards.
		commit(t, dst, "a", "1")
		must(t, dst, "push", "-q", "origin", "HEAD:main")
		c := clone(t, tg.Alt("o/empty"))
		if rev(t, c, "HEAD") != rev(t, dst, "HEAD") {
			t.Fatal("first push to empty repo lost")
		}
	})
}

func TestConcurrentClones(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 20)
		want := rev(t, a, "HEAD")
		var wg sync.WaitGroup
		errs := make(chan string, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				url := tg.URL("o/r")
				if i%2 == 1 {
					url = tg.Alt("o/r")
				}
				dst := filepath.Join(t.TempDir(), "c")
				if out, err := run(t, t.TempDir(), nil, "clone", "-q", url, dst); err != nil {
					errs <- out
					return
				}
				if got, _ := run(t, dst, nil, "rev-parse", "HEAD"); got != want {
					errs <- "wrong HEAD " + got
				}
			}()
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Error(e)
		}
	})
}

func TestArchiveRemoteUnsupported(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		seeded(t, tg.URL("o/r"), 1)
		out, err := run(t, t.TempDir(), nil, "archive", "--remote="+tg.URL("o/r"), "HEAD")
		if err == nil {
			t.Fatalf("git archive --remote unexpectedly worked (%d bytes)", len(out))
		}
		t.Logf("archive --remote is unsupported over smart HTTP: %s", firstLine(out))
	})
}

func firstLine(s string) string { l, _, _ := strings.Cut(s, "\n"); return l }

func TestSubmoduleGitlink(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := newRepo(t, tg.URL("o/super"))
		commit(t, a, "README", "super\n")
		// A gitlink (mode 160000) pointing at a commit that is not in this repo.
		sha := strings.Repeat("ab", 20)
		must(t, a, "update-index", "--add", "--cacheinfo", "160000,"+sha+",vendor/lib")
		must(t, a, "commit", "-qm", "add submodule")
		must(t, a, "push", "-q", "origin", "main")
		b := clone(t, tg.Alt("o/super"))
		if got := must(t, b, "ls-tree", "HEAD", "vendor/lib"); !strings.HasPrefix(got, "160000 commit "+sha) {
			t.Fatalf("gitlink lost: %q", got)
		}
		must(t, b, "fsck", "--no-dangling")
	})
}

func TestSymbolicHEAD(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		out := must(t, t.TempDir(), "ls-remote", "--symref", tg.Alt("o/r"), "HEAD")
		if !strings.Contains(out, "ref: refs/heads/main\tHEAD") {
			t.Fatalf("HEAD symref not advertised:\n%s", out)
		}
		// HEAD is fixed to refs/heads/main on every repository. A repository
		// whose only branch is something else clones without a checkout.
		b := newRepo(t, tg.URL("o/other"))
		commit(t, b, "x", "1")
		must(t, b, "push", "-q", "origin", "main:trunk")
		dst := filepath.Join(t.TempDir(), "t")
		out, err := run(t, t.TempDir(), nil, "clone", tg.URL("o/other"), dst)
		if err != nil {
			t.Fatalf("clone failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "remote HEAD refers to nonexistent ref") {
			t.Fatalf("expected the documented HEAD limitation, got:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(dst, "x")); err == nil {
			t.Fatal("unexpected checkout: HEAD is no longer fixed to main?")
		}
		// The branch itself is fully usable.
		must(t, dst, "checkout", "-q", "trunk")
		_ = a
	})
}
