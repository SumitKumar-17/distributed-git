package compat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloneFetchPushPullRebase(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 2)
		b := clone(t, tg.Alt("o/r"))
		if rev(t, a, "HEAD") != rev(t, b, "HEAD") {
			t.Fatal("clone differs")
		}
		// Divergent histories: a pushes, b commits locally, b pull --rebase.
		ha := commit(t, a, "a.txt", "from a\n")
		must(t, a, "push", "-q", "origin", "main")
		commit(t, b, "b.txt", "from b\n")
		must(t, b, "pull", "-q", "--rebase", "origin", "main")
		if got := must(t, b, "rev-parse", "HEAD~1"); got != ha {
			t.Fatalf("rebase base %s want %s", got, ha)
		}
		must(t, b, "push", "-q", "origin", "main")
		must(t, a, "fetch", "-q", "origin")
		if rev(t, a, "origin/main") != rev(t, b, "HEAD") {
			t.Fatal("fetch did not see rebased push")
		}
		for _, f := range []string{"a.txt", "b.txt", "f0.txt"} {
			if _, err := os.Stat(filepath.Join(b, f)); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestLsRemote(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		must(t, a, "tag", "v1")
		must(t, a, "tag", "-a", "-m", "ann", "v2")
		must(t, a, "branch", "dev")
		must(t, a, "push", "-q", "origin", "dev", "v1", "v2")
		out := must(t, t.TempDir(), "ls-remote", tg.Alt("o/r"))
		for _, want := range []string{"HEAD", "refs/heads/main", "refs/heads/dev", "refs/tags/v1", "refs/tags/v2", "refs/tags/v2^{}"} {
			if !strings.Contains(out, want) {
				t.Errorf("ls-remote missing %s:\n%s", want, out)
			}
		}
		if out := must(t, t.TempDir(), "ls-remote", "--heads", tg.URL("o/r")); strings.Contains(out, "tags") {
			t.Errorf("--heads leaked tags:\n%s", out)
		}
	})
}

func TestTagsLightweightAnnotatedAndPushTags(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		h := rev(t, a, "HEAD")
		must(t, a, "tag", "light")
		must(t, a, "tag", "-a", "-m", "annotated", "ann")
		must(t, a, "push", "-q", "origin", "light")
		must(t, a, "push", "-q", "origin", "ann")
		must(t, a, "tag", "bulk1")
		must(t, a, "tag", "-a", "-m", "x", "bulk2")
		must(t, a, "push", "-q", "--tags", "origin")
		b := clone(t, tg.Alt("o/r"))
		for _, tag := range []string{"light", "ann", "bulk1", "bulk2"} {
			if rev(t, b, tag+"^{commit}") != h {
				t.Errorf("tag %s does not peel to %s", tag, h)
			}
		}
		if must(t, b, "cat-file", "-t", "ann") != "tag" || must(t, b, "cat-file", "-t", "light") != "commit" {
			t.Error("tag object types wrong")
		}
		// Tag deletion and fetch --prune --tags.
		must(t, a, "push", "-q", "origin", ":refs/tags/bulk1")
		must(t, b, "fetch", "-q", "--prune", "--prune-tags", "origin")
		if out, err := run(t, b, nil, "rev-parse", "-q", "--verify", "refs/tags/bulk1"); err == nil {
			t.Errorf("deleted tag survived prune: %s", out)
		}
	})
}

func TestBranchDelete(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		must(t, a, "branch", "gone")
		must(t, a, "push", "-q", "origin", "gone")
		must(t, a, "push", "-q", "origin", "--delete", "gone")
		if out := must(t, t.TempDir(), "ls-remote", "--heads", tg.Alt("o/r")); strings.Contains(out, "gone") {
			t.Fatalf("branch survived delete:\n%s", out)
		}
		// Deleting an absent branch must fail, not silently succeed.
		if out, err := run(t, a, nil, "push", "origin", "--delete", "never-existed"); err == nil {
			t.Fatalf("delete of missing ref succeeded:\n%s", out)
		}
	})
}

func TestForcePushAndNonFastForwardRejected(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 2)
		b := clone(t, tg.URL("o/r"))
		commit(t, b, "b.txt", "b\n")
		must(t, b, "push", "-q", "origin", "main")

		// a is now behind and diverges: plain push is rejected locally (stale
		// remote-tracking ref) or by the server; either way it must fail.
		commit(t, a, "a.txt", "a\n")
		if out, err := run(t, a, nil, "push", "origin", "main"); err == nil {
			t.Fatalf("non-fast-forward push accepted:\n%s", out)
		}
		// Rewrite history with an up-to-date tracking ref so the server decides.
		must(t, a, "fetch", "-q", "origin")
		out, err := run(t, a, nil, "push", "origin", "main")
		if err == nil {
			t.Fatalf("non-fast-forward push accepted after fetch:\n%s", out)
		}
		// Force replaces, with lease and without.
		must(t, a, "push", "-q", "--force-with-lease", "origin", "main")
		c := clone(t, tg.Alt("o/r"))
		if rev(t, c, "HEAD") != rev(t, a, "HEAD") {
			t.Fatal("forced update not visible")
		}
		must(t, a, "reset", "-q", "--hard", "HEAD~1")
		must(t, a, "push", "-q", "-f", "origin", "main")
		must(t, c, "fetch", "-q", "origin")
		if rev(t, c, "origin/main") != rev(t, a, "HEAD") {
			t.Fatal("force rewind not visible")
		}
	})
}

func TestForcePushWithStaleLeaseRejected(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		b := clone(t, tg.URL("o/r"))
		commit(t, b, "b.txt", "b\n")
		must(t, b, "push", "-q", "origin", "main")
		commit(t, a, "a.txt", "a\n")
		// a's lease expects the old remote value, so the push must lose.
		if out, err := run(t, a, nil, "push", "--force-with-lease=main:"+rev(t, a, "origin/main"), "origin", "main"); err == nil {
			t.Fatalf("stale lease accepted:\n%s", out)
		}
	})
}

func TestAtomicPush(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		b := clone(t, tg.URL("o/r"))
		// b moves main so that a's push of main will be rejected by the server.
		commit(t, b, "b.txt", "b\n")
		must(t, b, "push", "-q", "origin", "main")

		must(t, a, "checkout", "-q", "-b", "side")
		commit(t, a, "s.txt", "s\n")
		must(t, a, "checkout", "-q", "main")
		commit(t, a, "m.txt", "m\n")
		// Use a refspec push with explicit lease-less force off: main is
		// non-ff on the server. Non-atomic would land `side`; atomic must not.
		must(t, a, "fetch", "-q", "origin") // so the failure comes from policy, not stale info
		out, err := run(t, a, nil, "push", "--atomic", "origin", "main", "side")
		if err == nil {
			t.Fatalf("atomic push with a rejected ref succeeded:\n%s", out)
		}
		if ls := must(t, t.TempDir(), "ls-remote", "--heads", tg.URL("o/r")); strings.Contains(ls, "refs/heads/side") {
			t.Fatalf("atomic push partially applied:\n%s", ls)
		}
		// And an all-good atomic push lands every ref in one go.
		must(t, a, "branch", "x1")
		must(t, a, "branch", "x2")
		must(t, a, "push", "-q", "--atomic", "origin", "x1", "x2", "side")
		ls := must(t, t.TempDir(), "ls-remote", "--heads", tg.Alt("o/r"))
		for _, r := range []string{"x1", "x2", "side"} {
			if !strings.Contains(ls, "refs/heads/"+r) {
				t.Errorf("missing %s:\n%s", r, ls)
			}
		}
	})
}

func TestPushOptions(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		commit(t, a, "x.txt", "x\n")
		out, err := run(t, a, nil, "push", "-o", "ci.skip", "-o", "topic=foo", "origin", "main")
		if err != nil {
			t.Fatalf("push -o failed: %v\n%s", err, out)
		}
		b := clone(t, tg.Alt("o/r"))
		if rev(t, b, "HEAD") != rev(t, a, "HEAD") {
			t.Fatal("push with options not applied")
		}
	})
}
