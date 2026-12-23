package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// Wire protocol helpers beyond plain v0: the Git-Protocol header (protocol v1
// and v2 negotiation), and a streaming receive-pack request header parser.
// We still never implement the protocol ourselves: the negotiated version is
// handed to the upstream git process through GIT_PROTOCOL, exactly as
// git-http-backend does.

// SanitizeProtocol validates the value of a Git-Protocol header before it is
// placed in the environment of a child process. Only the characters git itself
// uses ("version=2", "version=1:foo=bar") are kept; anything else yields "".
func SanitizeProtocol(h string) string {
	if h == "" || len(h) > 256 {
		return ""
	}
	for _, c := range h {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '=' || c == ':' || c == '-' || c == '_' || c == '.' || c == ',':
		default:
			return ""
		}
	}
	return h
}

// ProtocolVersion returns the highest protocol version requested by a
// (sanitized) Git-Protocol value: 0 when absent.
func ProtocolVersion(proto string) int {
	v := 0
	for _, kv := range strings.Split(proto, ":") {
		if n, ok := strings.CutPrefix(kv, "version="); ok && len(n) == 1 && n[0] >= '0' && n[0] <= '2' {
			v = max(v, int(n[0]-'0'))
		}
	}
	return v
}

// ServerConfig is passed to every served git process with -c.
func serverConfig(service string) []string {
	if service == "upload-pack" {
		return []string{"-c", "uploadpack.allowFilter=true"}
	}
	return []string{"-c", "receive.advertisePushOptions=true"}
}

func (r *Repo) serviceCmd(ctx context.Context, service, proto string, args ...string) *exec.Cmd {
	c := r.cmd(ctx, append(serverConfig(service), append([]string{service}, args...)...)...)
	if proto != "" {
		c.Env = append(c.Env, "GIT_PROTOCOL="+proto)
	}
	return c
}

// AdvertiseProto is Advertise with a negotiated protocol (the sanitized
// Git-Protocol header value). For version 2 the body is the capability
// advertisement, which carries no ref list.
func (r *Repo) AdvertiseProto(ctx context.Context, service, proto string) ([]byte, error) {
	svc := strings.TrimPrefix(service, "git-")
	if svc != "upload-pack" {
		proto = "" // receive-pack has no v2; stay on v0 for pushes
	}
	c := r.serviceCmd(ctx, svc, proto, "--stateless-rpc", "--advertise-refs", ".")
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return nil, &Error{Args: []string{svc, "--advertise-refs"}, Stderr: errb.String(), Err: err}
	}
	return out.Bytes(), nil
}

// ServeUploadPackProto serves one stateless upload-pack request (a v0 fetch
// POST, or one v2 command such as ls-refs or fetch) under the negotiated
// protocol.
func (r *Repo) ServeUploadPackProto(ctx context.Context, proto string, in io.Reader, out io.Writer) error {
	c := r.serviceCmd(ctx, "upload-pack", proto, "--stateless-rpc", ".")
	c.Stdin, c.Stdout = in, out
	var errb bytes.Buffer
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		return &Error{Args: []string{"upload-pack"}, Stderr: errb.String(), Err: err}
	}
	return nil
}

// ReceivePackHeader is the part of a receive-pack request that precedes the
// pack: the command list, capabilities, shallow lines and push options.
type ReceivePackHeader struct {
	Commands    []Command
	Caps        []string
	Shallow     []string
	PushOptions []string
}

// ReadReceivePackHeader consumes exactly the command list (and push options
// when negotiated) from r, leaving r positioned at the first byte of the pack.
// r must not be wrapped in a buffering reader that is read past this point
// by anyone else.
func ReadReceivePackHeader(r io.Reader) (*ReceivePackHeader, error) {
	h := &ReceivePackHeader{}
	for {
		p, flush, err := ReadPkt(r)
		if err != nil {
			return nil, err
		}
		if flush {
			break
		}
		line := string(bytes.TrimSuffix(p, []byte("\n")))
		// Capabilities ride on the first command line, which may follow
		// shallow lines.
		if i := bytes.IndexByte(p, 0); i >= 0 && h.Caps == nil {
			line = string(bytes.TrimSuffix(p[:i], []byte("\n")))
			h.Caps = splitFields(string(bytes.TrimSuffix(p[i+1:], []byte("\n"))))
		}
		if sha, ok := strings.CutPrefix(line, "shallow "); ok {
			h.Shallow = append(h.Shallow, sha)
			continue
		}
		if len(line) < 83 || line[40] != ' ' || line[81] != ' ' {
			return nil, fmt.Errorf("git: bad command %q", line)
		}
		h.Commands = append(h.Commands, Command{Old: line[:40], New: line[41:81], Ref: line[82:]})
	}
	if HasCap(h.Caps, "push-options") {
		for {
			p, flush, err := ReadPkt(r)
			if err != nil {
				return nil, err
			}
			if flush {
				break
			}
			h.PushOptions = append(h.PushOptions, string(bytes.TrimSuffix(p, []byte("\n"))))
		}
	}
	return h, nil
}
