package gateway

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"time"
)

// Limits bounds what one gateway will accept. Zero disables a limit, except
// SpoolMemBytes where zero means "always spool to disk".
type Limits struct {
	// MaxBodyBytes caps a request body (wire bytes). Larger requests get
	// 413. Default 256 MiB. Nodes apply their own, separate push limit.
	MaxBodyBytes int64
	// SpoolMemBytes is how much of a request body is held in memory.
	// Bodies beyond it are spooled to a temporary file in SpoolDir so that
	// big pushes do not occupy memory. Default 1 MiB.
	SpoolMemBytes int64
	// SpoolDir is where large bodies are spooled (default os.TempDir()).
	SpoolDir string
	// MaxInflight caps concurrent non-trivial requests. Beyond it the
	// gateway answers 503 with Retry-After. Default 512.
	MaxInflight int
	// BodyTimeout bounds how long the client may take to send the body.
	// Default 5 minutes.
	BodyTimeout time.Duration
	// UpstreamTimeout bounds the wait for a node's response headers, per
	// attempt; on expiry the gateway fails over. Default 2 minutes.
	UpstreamTimeout time.Duration
	// RequestTimeout bounds the whole upstream phase including streaming
	// the response (a clone). Default 15 minutes.
	RequestTimeout time.Duration
}

// DefaultLimits returns the defaults documented on Limits.
func DefaultLimits() Limits {
	return Limits{
		MaxBodyBytes:    256 << 20,
		SpoolMemBytes:   1 << 20,
		MaxInflight:     512,
		BodyTimeout:     5 * time.Minute,
		UpstreamTimeout: 2 * time.Minute,
		RequestTimeout:  15 * time.Minute,
	}
}

// replayBody is a request body that can be opened once per upstream attempt.
// Requests without a body (every GET, ref advertisements) cost nothing:
// nothing is read, buffered or copied. Failover of a request with a body
// needs the bytes again, so they are retained (memory, or a temp file for
// large pushes) until the request finishes. That is the price of safe
// failover; see docs/security.md.
type replayBody struct {
	mem  []byte
	file *os.File
	size int64
}

func (b *replayBody) open() io.Reader {
	switch {
	case b.file != nil:
		return io.NewSectionReader(b.file, 0, b.size)
	case b.size == 0:
		return http.NoBody
	}
	return bytes.NewReader(b.mem)
}

func (b *replayBody) Close() {
	if b != nil && b.file != nil {
		b.file.Close()
		os.Remove(b.file.Name())
	}
}

func (g *Gateway) readBody(w http.ResponseWriter, r *http.Request) (*replayBody, error) {
	if r.Body == nil || r.Body == http.NoBody || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return &replayBody{}, nil
	}
	l := g.Limits
	if l.MaxBodyBytes > 0 && r.ContentLength > l.MaxBodyBytes {
		return nil, &http.MaxBytesError{Limit: l.MaxBodyBytes}
	}
	if l.BodyTimeout > 0 {
		// Best effort: not every ResponseWriter supports deadlines.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(l.BodyTimeout))
	}
	var rd io.Reader = r.Body
	if l.MaxBodyBytes > 0 {
		rd = http.MaxBytesReader(w, r.Body, l.MaxBodyBytes)
	}
	// Read up to the in-memory allowance plus one byte to learn whether the
	// body fits.
	mem := make([]byte, 0, min(max(r.ContentLength, 0), l.SpoolMemBytes))
	buf := &appendWriter{b: mem}
	n, err := io.CopyN(buf, rd, l.SpoolMemBytes+1)
	if errors.Is(err, io.EOF) {
		return &replayBody{mem: buf.b, size: n}, nil
	}
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(l.SpoolDir, "halyard-spool-*")
	if err != nil {
		return nil, err
	}
	rb := &replayBody{file: f}
	if _, err := f.Write(buf.b); err != nil {
		rb.Close()
		return nil, err
	}
	m, err := io.Copy(f, rd)
	if err != nil {
		rb.Close()
		return nil, err
	}
	rb.size = n + m
	return rb, nil
}

type appendWriter struct{ b []byte }

func (a *appendWriter) Write(p []byte) (int, error) { a.b = append(a.b, p...); return len(p), nil }
