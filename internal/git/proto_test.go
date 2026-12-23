package git

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestSanitizeProtocol(t *testing.T) {
	for in, want := range map[string]string{
		"version=2":              "version=2",
		"version=1:foo=bar":      "version=1:foo=bar",
		"":                       "",
		"version=2\nX: y":        "",
		"version=2; rm -rf /":    "",
		strings.Repeat("a", 300): "",
	} {
		if got := SanitizeProtocol(in); got != want {
			t.Errorf("SanitizeProtocol(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProtocolVersion(t *testing.T) {
	for in, want := range map[string]int{"": 0, "version=0": 0, "version=1": 1, "version=2": 2, "version=1:version=2": 2, "version=9": 0, "foo=bar": 0} {
		if got := ProtocolVersion(in); got != want {
			t.Errorf("ProtocolVersion(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestReadReceivePackHeaderLeavesPack(t *testing.T) {
	zero, a, b := strings.Repeat("0", 40), strings.Repeat("a", 40), strings.Repeat("b", 40)
	var req []byte
	req = AppendPkt(req, "shallow "+b+"\n")
	req = AppendPkt(req, zero+" "+a+" refs/heads/x\x00report-status push-options atomic\n")
	req = AppendPkt(req, a+" "+b+" refs/heads/y\n")
	req = AppendFlush(req)
	req = AppendPkt(req, "ci.skip\n")
	req = AppendPkt(req, "topic=z")
	req = AppendFlush(req)
	req = append(req, "PACKDATA"...)

	r := bytes.NewReader(req)
	h, err := ReadReceivePackHeader(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Commands) != 2 || h.Commands[0].Ref != "refs/heads/x" || h.Commands[1].Old != a {
		t.Fatalf("commands: %+v", h.Commands)
	}
	if !HasCap(h.Caps, "push-options") || !HasCap(h.Caps, "atomic") {
		t.Fatalf("caps: %v", h.Caps)
	}
	if len(h.Shallow) != 1 || h.Shallow[0] != b {
		t.Fatalf("shallow: %v", h.Shallow)
	}
	if strings.Join(h.PushOptions, ",") != "ci.skip,topic=z" {
		t.Fatalf("push options: %v", h.PushOptions)
	}
	if rest, _ := io.ReadAll(r); string(rest) != "PACKDATA" {
		t.Fatalf("pack not left intact: %q", rest)
	}
}

func TestReadReceivePackHeaderProbeAndGarbage(t *testing.T) {
	h, err := ReadReceivePackHeader(strings.NewReader("0000"))
	if err != nil || len(h.Commands) != 0 {
		t.Fatalf("probe: %+v %v", h, err)
	}
	if _, err := ReadReceivePackHeader(strings.NewReader("0009nope\n")); err == nil {
		t.Fatal("garbage command accepted")
	}
}
