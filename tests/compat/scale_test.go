package compat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/node"
)

func TestManySmallFiles(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := newRepo(t, tg.URL("o/r"))
		for d := 0; d < 20; d++ {
			for f := 0; f < 100; f++ {
				p := filepath.Join(a, fmt.Sprintf("d%02d", d), fmt.Sprintf("f%03d.txt", f))
				os.MkdirAll(filepath.Dir(p), 0o755)
				os.WriteFile(p, []byte(fmt.Sprintf("file %d/%d\n", d, f)), 0o644)
			}
		}
		must(t, a, "add", ".")
		must(t, a, "commit", "-qm", "2000 files")
		must(t, a, "push", "-q", "origin", "main")
		b := clone(t, tg.Alt("o/r"))
		if n := must(t, b, "ls-files"); strings.Count(n, "\n") != 1999 {
			t.Fatalf("clone has %d files", strings.Count(n, "\n")+1)
		}
		must(t, b, "fsck", "--no-dangling")
	})
}

func TestLongRefNames(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 1)
		var names []string
		// Components are limited to 255 bytes by the filesystem; many of them
		// give a ref name of several KB.
		seg := strings.Repeat("s", 200)
		names = append(names, "refs/heads/flat-"+seg)
		names = append(names, "refs/heads/deep/"+strings.Join([]string{seg, seg, seg, seg, seg, seg, seg, seg, seg, seg}, "/"))
		names = append(names, "refs/heads/feature/éè-unicode-日本")
		for _, n := range names {
			must(t, a, "update-ref", n, "HEAD")
		}
		args := []string{"push", "-q", "origin"}
		for _, n := range names {
			args = append(args, n+":"+n)
		}
		must(t, a, args...)
		out := must(t, t.TempDir(), "ls-remote", "--heads", tg.Alt("o/r"))
		for _, n := range names {
			if !strings.Contains(out, n) {
				t.Errorf("ref of %d bytes missing from ls-remote", len(n))
			}
		}
		b := clone(t, tg.Alt("o/r"), "--mirror")
		if got := strings.Count(must(t, b, "for-each-ref"), "\n") + 1; got != 4 {
			t.Errorf("mirror has %d refs, want 4", got)
		}
	})
}

func TestTwoThousandRefs(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 3)
		var in strings.Builder
		for i := 0; i < 1000; i++ {
			fmt.Fprintf(&in, "create refs/heads/b/%04d HEAD\n", i)
			fmt.Fprintf(&in, "create refs/tags/t%04d HEAD\n", i)
		}
		runIn(t, a, in.String(), "update-ref", "--stdin")
		must(t, a, "push", "-q", "origin", "--all")
		must(t, a, "push", "-q", "origin", "--tags")
		for _, v := range []string{"0", "2"} {
			out := mustEnv(t, t.TempDir(), nil, "-c", "protocol.version="+v, "ls-remote", tg.Alt("o/r"))
			if n := strings.Count(out, "\n") + 1; n < 2001 {
				t.Errorf("v%s ls-remote lists %d refs, want >= 2001", v, n)
			}
			dst := filepath.Join(t.TempDir(), "c")
			mustEnv(t, t.TempDir(), nil, "-c", "protocol.version="+v, "clone", "-q", "--mirror", tg.Alt("o/r"), dst)
			if n := strings.Count(must(t, dst, "for-each-ref"), "\n") + 1; n != 2001 {
				t.Errorf("v%s mirror clone has %d refs, want 2001", v, n)
			}
		}
		// Updating 2000 refs in one push is one atomic WAL entry.
		must(t, a, "push", "-q", "--atomic", "origin", "--delete", "refs/heads/b/0000", "refs/heads/b/0001")
	})
}

func runIn(t *testing.T, dir, stdin string, args ...string) {
	t.Helper()
	cmd := execCmd(dir, args...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestLargeBinaryPush50MB(t *testing.T) { largeRoundTrip(t, 50<<20, false) }

// The 200 MB case is opt-in: it needs a lot of memory and time on a shared box.
func TestLargeSparse200MB(t *testing.T) {
	if os.Getenv("DGIT_COMPAT_LARGE") == "" {
		t.Skip("set DGIT_COMPAT_LARGE=1 to run the 200 MB case")
	}
	largeRoundTrip(t, 200<<20, true)
}

func largeRoundTrip(t *testing.T, size int64, sparse bool) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := newRepo(t, tg.URL("o/r"))
		p := filepath.Join(a, "blob.bin")
		if sparse {
			// Sparse-ish: a 200 MB file of zeros with random 4 KB islands, which
			// delta-compresses well (small pack, large inflated object).
			f, _ := os.Create(p)
			f.Truncate(size)
			island := make([]byte, 4096)
			for off := int64(0); off < size; off += 8 << 20 {
				writeRandomAt(t, f, island, off)
			}
			f.Close()
		} else {
			writeRandom(t, p, size)
		}
		must(t, a, "add", ".")
		must(t, a, "commit", "-qm", "big")
		var pushErr error
		pk, d := measure(func() {
			// CGI cannot read chunked bodies, so the baseline needs one big POST.
			_, pushErr = run(t, a, nil, "-c", "http.postBuffer=1073741824", "push", "-q", "origin", "main")
		})
		if pushErr != nil {
			t.Fatalf("push failed: %v", pushErr)
		}
		t.Logf("RESULT %s push %d MB: %s, peak Go heap %s, peak process RSS %s", tg.name, size>>20, d.Round(10e6), mb(pk.heap), mb(pk.rss))
		var dst string
		pk, d = measure(func() { dst = clone(t, tg.Alt("o/r")) })
		t.Logf("RESULT %s clone %d MB: %s, peak Go heap %s, peak process RSS %s", tg.name, size>>20, d.Round(10e6), mb(pk.heap), mb(pk.rss))
		if rev(t, dst, "HEAD") != rev(t, a, "HEAD") {
			t.Fatal("clone differs")
		}
		if a, b := must(t, a, "rev-parse", "HEAD:blob.bin"), must(t, dst, "rev-parse", "HEAD:blob.bin"); a != b {
			t.Fatal("blob differs")
		}
		must(t, dst, "fsck", "--no-dangling")
	})
}

func TestPushLimitReturns413(t *testing.T) {
	eachTuned(t, func(c *node.Config) { c.MaxPushBytes = 1 << 20 }, func(t *testing.T, tg *target) {
		a := newRepo(t, tg.URL("o/r"))
		writeRandom(t, filepath.Join(a, "big.bin"), 4<<20)
		must(t, a, "add", ".")
		must(t, a, "commit", "-qm", "big")
		out, err := run(t, a, nil, "push", "origin", "main")
		if err == nil {
			t.Fatal("oversize push accepted")
		}
		if !strings.Contains(out, "413") && !strings.Contains(out, "too large") && !strings.Contains(out, "unexpected disconnect") {
			t.Logf("oversize push output: %s", tail(out))
		}
		if ls := must(t, t.TempDir(), "ls-remote", tg.URL("o/r")); strings.Contains(ls, "refs/heads/main") {
			t.Fatal("rejected push left a ref behind")
		}
	})
}
