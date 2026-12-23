package git

import (
	"strings"
	"testing"
)

func TestParseReceivePack(t *testing.T) {
	old, nw := strings.Repeat("0", 40), strings.Repeat("a", 40)
	var b []byte
	b = AppendPkt(b, old+" "+nw+" refs/heads/main\x00report-status side-band-64k atomic\n")
	b = AppendPkt(b, nw+" "+old+" refs/heads/dead\n")
	b = AppendFlush(b)
	b = append(b, "PACKdata"...)
	cmds, caps, pack, err := ParseReceivePack(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 2 || cmds[0].Ref != "refs/heads/main" || cmds[1].New != old || cmds[1].Old != nw {
		t.Fatalf("%+v", cmds)
	}
	if !HasCap(caps, "side-band-64k") || HasCap(caps, "push-options") {
		t.Fatalf("%v", caps)
	}
	if string(pack) != "PACKdata" {
		t.Fatalf("%q", pack)
	}
}

func TestReportStatus(t *testing.T) {
	c := []Command{{Ref: "refs/heads/a"}, {Ref: "refs/heads/b"}}
	got := string(ReportStatus(c, map[string]string{"refs/heads/b": "stale"}, "", false))
	if !strings.Contains(got, "unpack ok") || !strings.Contains(got, "ok refs/heads/a") || !strings.Contains(got, "ng refs/heads/b stale") || !strings.HasSuffix(got, "0000") {
		t.Fatal(got)
	}
	sb := string(ReportStatus(c, nil, "", true))
	if !strings.Contains(sb, "\x01") || !strings.HasSuffix(sb, "0000") {
		t.Fatal(sb)
	}
}
