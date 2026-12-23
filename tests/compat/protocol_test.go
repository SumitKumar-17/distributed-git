package compat

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/git"
)

func TestProtocolVersions(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 3)
		tagged := rev(t, a, "HEAD")
		must(t, a, "tag", "-a", "-m", "t", "rel")
		must(t, a, "push", "-q", "origin", "rel")
		for _, v := range []int{0, 1, 2} {
			pv := fmt.Sprint(v)
			env := traceEnv
			dst := filepath.Join(t.TempDir(), "c")
			out := mustEnv(t, t.TempDir(), env, "-c", "protocol.version="+pv, "clone", tg.Alt("o/r"), dst)
			if got := protoOf(out); got != v {
				t.Errorf("protocol.version=%d: client spoke v%d", v, got)
			}
			if rev(t, dst, "HEAD") != rev(t, a, "HEAD") {
				t.Errorf("v%d clone differs", v)
			}
			if rev(t, dst, "rel^{commit}") != tagged {
				t.Errorf("v%d: annotated tag not fetched", v)
			}
			// ls-remote, incremental fetch and symref reporting under this version.
			ls := mustEnv(t, t.TempDir(), nil, "-c", "protocol.version="+pv, "ls-remote", "--symref", tg.URL("o/r"))
			for _, want := range []string{"ref: refs/heads/main\tHEAD", "refs/tags/rel^{}"} {
				if !strings.Contains(ls, want) {
					t.Errorf("v%d ls-remote missing %q:\n%s", v, want, ls)
				}
			}
			commit(t, a, fmt.Sprintf("v%d.txt", v), "x\n")
			must(t, a, "push", "-q", "origin", "main")
			mustEnv(t, dst, nil, "-c", "protocol.version="+pv, "pull", "-q", "--ff-only", "origin", "main")
			if rev(t, dst, "HEAD") != rev(t, a, "HEAD") {
				t.Errorf("v%d incremental fetch missed the push", v)
			}
		}
	})
}

// A v2 client talking to a node that is behind must not see stale refs: the
// capability advertisement carries no refs, so ls-refs and fetch POSTs each
// have to pass the freshness check.
func TestProtocolV2PerRequestFreshness(t *testing.T) {
	tg := newTarget(t, "node", nil)
	n2 := tg.cluster.Nodes["n2"]
	before := n2.Stats.Syncs.Load()
	a := seeded(t, tg.URL("o/r"), 1) // pushed through n1
	// n2 has never seen the repo, so every v2 request on it must sync.
	b := clone(t, tg.Alt("o/r"), "-c", "protocol.version=2")
	if rev(t, b, "HEAD") != rev(t, a, "HEAD") {
		t.Fatal("v2 clone via lagging node returned stale data")
	}
	if n2.Stats.Syncs.Load()-before < 2 {
		t.Fatalf("v2 clone ran only %d freshness checks on n2 (want one per POST)", n2.Stats.Syncs.Load()-before)
	}
	// And a push through n1 is visible to the next v2 ls-refs on n2.
	h := commit(t, a, "x", "x")
	must(t, a, "push", "-q", "origin", "main")
	out := mustEnv(t, t.TempDir(), nil, "-c", "protocol.version=2", "ls-remote", tg.Alt("o/r"), "refs/heads/main")
	if !strings.HasPrefix(out, h) {
		t.Fatalf("v2 ls-refs saw stale main: %s want %s", out, h)
	}
}

func TestProtocolV2RawAdvertisementShape(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		seeded(t, tg.URL("o/r"), 1)
		code, body := httpDo(t, "GET", tg.URL("o/r")+"/info/refs?service=git-upload-pack", map[string]string{"Git-Protocol": "version=2"}, nil)
		if code != 200 || !bytes.HasPrefix(body, []byte("000eversion 2\n")) {
			t.Fatalf("v2 advertisement: %d %q", code, firstN(body, 80))
		}
		if bytes.Contains(body, []byte("# service=")) {
			t.Fatal("v2 advertisement must not carry the service preamble")
		}
		for _, c := range []string{"ls-refs", "fetch=", "object-format=sha1"} {
			if !bytes.Contains(body, []byte(c)) {
				t.Errorf("v2 advertisement lacks %s", c)
			}
		}
		// Without the header (and with garbage) the classic advertisement is used.
		for _, h := range []string{"", "version=0", "!!bad", "version=2\nX: y"} {
			hdr := map[string]string{}
			if h != "" {
				hdr["Git-Protocol"] = strings.SplitN(h, "\n", 2)[0]
			}
			_, body := httpDo(t, "GET", tg.URL("o/r")+"/info/refs?service=git-upload-pack", hdr, nil)
			if h == "version=2\nX: y" {
				continue
			}
			if !bytes.HasPrefix(body, []byte("001e# service=git-upload-pack\n0000")) {
				t.Errorf("header %q: want v0 advertisement, got %q", h, firstN(body, 60))
			}
		}
		// receive-pack never speaks v2: a v2 header must still get v0.
		_, body = httpDo(t, "GET", tg.URL("o/r")+"/info/refs?service=git-receive-pack", map[string]string{"Git-Protocol": "version=2"}, nil)
		if !bytes.HasPrefix(body, []byte("001f# service=git-receive-pack\n0000")) || !bytes.Contains(body, []byte("report-status")) {
			t.Errorf("receive-pack advertisement under v2 header: %q", firstN(body, 80))
		}
	})
}

func firstN(b []byte, n int) []byte { return b[:min(n, len(b))] }

func TestSidebandProgress(t *testing.T) {
	eachWithBaseline(t, func(t *testing.T, tg *target) {
		a := newRepo(t, tg.URL("o/r"))
		for i := 0; i < 50; i++ {
			commit(t, a, fmt.Sprintf("f%d", i), strings.Repeat("progress ", i+1))
		}
		out := mustEnv(t, a, nil, "push", "--progress", "origin", "main")
		_ = out
		for _, v := range []string{"0", "2"} {
			dst := filepath.Join(t.TempDir(), "c")
			out := mustEnv(t, t.TempDir(), nil, "-c", "protocol.version="+v, "clone", "--progress", tg.Alt("o/r"), dst)
			if !strings.Contains(out, "remote: Enumerating objects") && !strings.Contains(out, "remote: Total") {
				t.Errorf("v%s: no server progress via sideband:\n%s", v, out)
			}
		}
	})
}

func TestGzipRequestBodies(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		// Many refs make the client's fetch request large enough that git gzips it.
		a := seeded(t, tg.URL("o/r"), 1)
		for i := 0; i < 400; i++ {
			must(t, a, "update-ref", fmt.Sprintf("refs/heads/topic/gzip-%04d", i), "HEAD")
		}
		must(t, a, "push", "-q", "origin", "--all")
		dst := filepath.Join(t.TempDir(), "c")
		out := mustEnv(t, t.TempDir(), []string{"GIT_TRACE_CURL=1"}, "-c", "protocol.version=0", "clone", "--mirror", tg.Alt("o/r"), dst)
		if !strings.Contains(out, "Content-Encoding: gzip") {
			t.Error("git client did not gzip the fetch request; the gzip path is untested")
		}
		if n := must(t, dst, "for-each-ref", "--count=1000"); strings.Count(n, "\n") < 399 {
			t.Fatalf("mirror clone has too few refs")
		}

		// A hand-made gzip receive-pack request: one new ref, empty pack.
		h := rev(t, a, "HEAD")
		var req []byte
		req = git.AppendPkt(req, strings.Repeat("0", 40)+" "+h+" refs/heads/gz\x00report-status side-band-64k\n")
		req = git.AppendFlush(req)
		pack := emptyPack()
		req = append(req, pack...)
		var z bytes.Buffer
		zw := gzip.NewWriter(&z)
		zw.Write(req)
		zw.Close()
		code, body := httpDo(t, "POST", tg.URL("o/r")+"/git-receive-pack", map[string]string{
			"Content-Type": "application/x-git-receive-pack-request", "Content-Encoding": "gzip"}, z.Bytes())
		if code != 200 || !bytes.Contains(body, []byte("ok refs/heads/gz")) {
			t.Fatalf("gzip receive-pack: %d %q", code, body)
		}
		if out := must(t, t.TempDir(), "ls-remote", tg.URL("o/r"), "refs/heads/gz"); !strings.HasPrefix(out, h) {
			t.Fatalf("gzip push not applied: %q", out)
		}
	})
}

// emptyPack returns an empty pack (header plus checksum).
func emptyPack() []byte {
	// "PACK" v2, zero objects, SHA-1 of the 12 header bytes.
	return []byte("PACK\x00\x00\x00\x02\x00\x00\x00\x00\x02\x9d\x08\x82\x3b\xd8\xa8\xea\xb5\x10\xad\x6a\xc7\x5c\x82\x3c\xfd\x3e\xd3\x1e")
}

// git sends a 4-byte "0000" probe POST before a chunked push to check auth.
func TestEmptyReceivePackProbe(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		seeded(t, tg.URL("o/r"), 1)
		code, _ := httpDo(t, "POST", tg.URL("o/r")+"/git-receive-pack", map[string]string{"Content-Type": "application/x-git-receive-pack-request"}, []byte("0000"))
		if code != 200 {
			t.Fatalf("probe POST: HTTP %d, want 200 (git http-backend accepts it)", code)
		}
	})
}

func TestChunkedPushViaPostBuffer(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := newRepo(t, tg.URL("o/r"))
		writeRandom(t, filepath.Join(a, "blob.bin"), 6<<20)
		must(t, a, "add", ".")
		must(t, a, "commit", "-qm", "blob")
		out := mustEnv(t, a, []string{"GIT_TRACE_CURL=1"}, "-c", "http.postBuffer=65536", "push", "-q", "origin", "main")
		if !strings.Contains(out, "Transfer-Encoding: chunked") {
			t.Errorf("client did not use chunked encoding; trace:\n%s", tail(out))
		}
		b := clone(t, tg.Alt("o/r"))
		if rev(t, b, "HEAD") != rev(t, a, "HEAD") {
			t.Fatal("chunked push lost")
		}
		must(t, b, "fsck", "--no-dangling")
	})
}

// The server, not only the client, must refuse an update whose old value is
// stale: this is the compare-and-swap that serialises concurrent pushers.
func TestServerRejectsStaleOldValue(t *testing.T) {
	each(t, func(t *testing.T, tg *target) {
		a := seeded(t, tg.URL("o/r"), 2)
		head, prev := rev(t, a, "HEAD"), rev(t, a, "HEAD~1")
		bogus := strings.Repeat("1", 40)
		send := func(old, ref string) (int, string) {
			var req []byte
			req = git.AppendPkt(req, old+" "+prev+" "+ref+"\x00report-status\n")
			req = git.AppendFlush(req)
			req = append(req, emptyPack()...)
			code, body := httpDo(t, "POST", tg.URL("o/r")+"/git-receive-pack", map[string]string{"Content-Type": "application/x-git-receive-pack-request"}, req)
			return code, string(body)
		}
		if code, body := send(bogus, "refs/heads/main"); code != 200 || !strings.Contains(body, "ng refs/heads/main") {
			t.Fatalf("stale old value accepted: %d %q", code, body)
		}
		if out := must(t, t.TempDir(), "ls-remote", tg.URL("o/r"), "refs/heads/main"); !strings.HasPrefix(out, head) {
			t.Fatalf("main moved: %s", out)
		}
		// Correct old value, non-fast-forward (rewind): stock git allows it
		// (receive.denyNonFastForwards is off), and so do we.
		if code, body := send(head, "refs/heads/main"); code != 200 || !strings.Contains(body, "ok refs/heads/main") {
			t.Fatalf("rewind with correct old value refused: %d %q", code, body)
		}
	})
}
