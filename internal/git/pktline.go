package git

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Minimal pkt-line framing, enough to split a receive-pack request into its
// command list and the raw pack that follows, and to format the response.

var ErrShortPkt = errors.New("git: truncated pkt-line")

// ReadPkt returns the payload of the next pkt-line. flush is true for "0000".
func ReadPkt(r io.Reader) (payload []byte, flush bool, err error) {
	var hdr [4]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return nil, false, err
	}
	n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
	if err != nil {
		return nil, false, fmt.Errorf("git: bad pkt-line header %q", hdr[:])
	}
	if n == 0 {
		return nil, true, nil
	}
	if n < 4 {
		return nil, false, fmt.Errorf("git: bad pkt-line length %d", n)
	}
	payload = make([]byte, n-4)
	if _, err = io.ReadFull(r, payload); err != nil {
		return nil, false, ErrShortPkt
	}
	return payload, false, nil
}

func AppendPkt(dst []byte, payload string) []byte {
	return append(dst, fmt.Sprintf("%04x%s", len(payload)+4, payload)...)
}

func AppendFlush(dst []byte) []byte { return append(dst, "0000"...) }

// Command is one reference update requested by a pusher.
type Command struct{ Old, New, Ref string }

// ParseReceivePack splits a receive-pack request body.
func ParseReceivePack(body []byte) (cmds []Command, caps []string, pack []byte, err error) {
	r := bytes.NewReader(body)
	for first := true; ; first = false {
		p, flush, e := ReadPkt(r)
		if e != nil {
			return nil, nil, nil, e
		}
		if flush {
			break
		}
		line := string(bytes.TrimSuffix(p, []byte("\n")))
		if first {
			if i := bytes.IndexByte(p, 0); i >= 0 {
				line = string(bytes.TrimSuffix(p[:i], []byte("\n")))
				caps = splitFields(string(bytes.TrimSuffix(p[i+1:], []byte("\n"))))
			}
		}
		var c Command
		if len(line) < 83 || line[40] != ' ' || line[81] != ' ' {
			return nil, nil, nil, fmt.Errorf("git: bad command %q", line)
		}
		c.Old, c.New, c.Ref = line[:40], line[41:81], line[82:]
		cmds = append(cmds, c)
	}
	rest := make([]byte, r.Len())
	copy(rest, body[len(body)-r.Len():])
	return cmds, caps, rest, nil
}

func splitFields(s string) []string {
	var out []string
	cur := ""
	for _, ch := range s {
		if ch == ' ' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(ch)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func HasCap(caps []string, name string) bool {
	for _, c := range caps {
		if c == name {
			return true
		}
	}
	return false
}

// ReportStatus formats a receive-pack response. failed maps ref to reason;
// refs absent from failed are reported ok. unpackErr, when set, fails all.
// safeRef makes a client supplied ref name printable in a report line: control
// characters (newline above all) would otherwise forge extra report lines.
func safeRef(ref string) string {
	if len(ref) > 256 {
		ref = ref[:256] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, ref)
}

func ReportStatus(cmds []Command, failed map[string]string, unpackErr string, sideband bool) []byte {
	var inner []byte
	if unpackErr != "" {
		inner = AppendPkt(inner, "unpack "+unpackErr+"\n")
	} else {
		inner = AppendPkt(inner, "unpack ok\n")
	}
	for _, c := range cmds {
		ref := safeRef(c.Ref)
		if reason, bad := failed[c.Ref]; bad {
			inner = AppendPkt(inner, "ng "+ref+" "+reason+"\n")
		} else if unpackErr != "" {
			inner = AppendPkt(inner, "ng "+ref+" unpacker error\n")
		} else {
			inner = AppendPkt(inner, "ok "+ref+"\n")
		}
	}
	inner = AppendFlush(inner)
	if !sideband {
		return inner
	}
	var out []byte
	for len(inner) > 0 {
		n := min(len(inner), 65515)
		out = AppendPkt(out, "\x01"+string(inner[:n]))
		inner = inner[n:]
	}
	return AppendFlush(out)
}
