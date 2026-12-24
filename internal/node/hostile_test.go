package node_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/chaos"
	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/testkit"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

// rawPush sends a receive-pack request made of the given raw command payloads
// (the first one carries the capabilities) followed by pack.
func rawPush(t *testing.T, url string, cmds []string, pack []byte) (int, string) {
	t.Helper()
	var body []byte
	for i, c := range cmds {
		if i == 0 {
			c += "\x00report-status"
		}
		body = git.AppendPkt(body, c)
	}
	body = git.AppendFlush(body)
	body = append(body, pack...)
	resp, err := http.Post(url+"/git-receive-pack", "application/x-git-receive-pack-request", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func indexOf(t *testing.T, st storage.Store, r string) *index.Index {
	t.Helper()
	idx, _, err := index.Load(context.Background(), st, r)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestHostileCommandsRejectedNoWAL(t *testing.T) {
	f := newFixture(t)
	srv := httptest.NewServer(f.n.Handler())
	defer srv.Close()
	url := srv.URL + "/" + repo + ".git"
	f.push("refs/heads/main") // a non empty repository
	c := chaos.MakeCommit(rand.New(rand.NewSource(9)), "", "hostile")
	z := wal.ZeroSHA
	good := f.tips["refs/heads/main"]
	cases := map[string][]string{
		"newline injection": {z + " " + c.SHA + " refs/heads/ok\n" + z + " " + c.SHA + " refs/heads/injected"},
		"HEAD":              {z + " " + c.SHA + " HEAD"},
		"ORIG_HEAD":         {z + " " + c.SHA + " ORIG_HEAD"},
		"leading dash":      {z + " " + c.SHA + " refs/heads/-x"},
		"double dot":        {z + " " + c.SHA + " refs/heads/a..b"},
		"10KB name":         {z + " " + c.SHA + " refs/heads/" + strings.Repeat("a", 10<<10)},
		"non hex new":       {z + " " + strings.Repeat("z", 40) + " refs/heads/x"},
		"non hex old":       {strings.Repeat("g", 40) + " " + c.SHA + " refs/heads/x"},
		"uppercase sha":     {z + " " + strings.ToUpper(c.SHA) + " refs/heads/x"},
		"control char":      {z + " " + c.SHA + " refs/heads/a\x01b"},
		"mixed with valid":  {z + " " + c.SHA + " refs/heads/fine", z + " " + c.SHA + " HEAD"},
		"duplicate ref":     {z + " " + c.SHA + " refs/heads/d", z + " " + c.SHA + " refs/heads/d"},
		"lock suffix":       {z + " " + c.SHA + " refs/heads/x.lock"},
	}
	for name, cmds := range cases {
		t.Run(name, func(t *testing.T) {
			before := indexOf(t, f.store, repo)
			keys, _ := f.store.List(context.Background(), "")
			code, body := rawPush(t, url, cmds, c.Pack)
			if code != 200 {
				t.Fatalf("status %d (want a 200 report-status with ng): %s", code, body)
			}
			if !strings.Contains(body, "ng ") {
				t.Fatalf("no ng line in report: %q", body)
			}
			if strings.Contains(body, "ok refs/") {
				t.Fatalf("a command was acknowledged: %q", body)
			}
			after := indexOf(t, f.store, repo)
			if after.LastSeq != before.LastSeq || len(after.Refs) != len(before.Refs) || after.Refs["refs/heads/main"] != good {
				t.Fatalf("index changed: %+v -> %+v", before.Refs, after.Refs)
			}
			keys2, _ := f.store.List(context.Background(), "")
			if len(keys2) != len(keys) {
				t.Fatalf("objects were staged for a rejected push: %d -> %d", len(keys), len(keys2))
			}
			f.wantRefs()
			// The node is still healthy afterwards.
			if _, err := f.n.Fresh(context.Background(), repo); err != nil {
				t.Fatal(err)
			}
		})
	}
	// The local repository must not have grown a stray ref either.
	out, _ := exec.Command("git", "-C", f.dir(), "for-each-ref").Output()
	if n := strings.Count(string(out), "\n"); n != 1 {
		t.Fatalf("local repo has %d refs: %s", n, out)
	}
}

// A previously published entry with an invalid name (written by an older
// version) must neither stall the replica nor be applied.
func TestPoisonedPublishedEntryIsSkipped(t *testing.T) {
	st := storage.NewMemory()
	n, err := node.New(node.Config{Name: "n1", Store: st, DataDir: t.TempDir(), Log: testkit.Quiet})
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(3))
	c := chaos.MakeCommit(rng, "", "a")
	ctx := context.Background()
	e, err := wal.Stage(ctx, st, repo, "poison-1", "old", c.Pack, []wal.RefUpdate{
		{Ref: "HEAD", Old: wal.ZeroSHA, New: c.SHA},
		{Ref: "refs/heads/good", Old: wal.ZeroSHA, New: c.SHA},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Publish bypassing validation, as an older version would have: build the
	// index by hand.
	idx := &index.Index{Version: index.Version, Repo: repo, LastSeq: 1, Refs: map[string]string{"HEAD": c.SHA, "refs/heads/good": c.SHA},
		Entries: []index.Pointer{{Seq: 1, ID: e.ID, Key: e.StoredKey(), Size: e.Pack.Size}}, RecentIDs: []string{e.ID}}
	b, _ := jsonMarshal(idx)
	if _, err := st.PutIf(ctx, wal.IndexKey(repo), b, ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		lr, err := n.Fresh(ctx, repo)
		if err != nil {
			t.Fatalf("read %d failed: %v", i, err)
		}
		got, _ := lr.Refs(ctx)
		if len(got) != 1 || got["refs/heads/good"] != c.SHA {
			t.Fatalf("refs = %v", got)
		}
	}
	if _, err := n.Scrub(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if n.Stats.Rebuilds.Load() > 1 {
		t.Fatalf("the replica keeps rebuilding: %d", n.Stats.Rebuilds.Load())
	}
}

func TestIndexRejectsInvalidRefNames(t *testing.T) {
	st := storage.NewMemory()
	ctx := context.Background()
	rng := rand.New(rand.NewSource(4))
	c := chaos.MakeCommit(rng, "", "a")
	for _, bad := range []string{"HEAD", "refs/heads/a\nb", "refs/heads/-x"} {
		e, err := wal.Stage(ctx, st, repo, "id-"+fmt.Sprint(len(bad)), "n", c.Pack, []wal.RefUpdate{{Ref: bad, Old: wal.ZeroSHA, New: c.SHA}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = index.Publish(ctx, st, e, index.Options{Node: "n"})
		if err == nil || !errorsIs(err, wal.ErrInvalidRef) {
			t.Fatalf("publish of %q: err = %v, want ErrInvalidRef", bad, err)
		}
	}
	if idx := indexOf(t, st, repo); idx.LastSeq != 0 {
		t.Fatal("index advanced")
	}
}
