package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// S3Config configures the S3 client. Addressing is always path style.
type S3Config struct {
	Endpoint  string // e.g. http://minio:9000
	Bucket    string
	Region    string
	AccessKey string
	SecretKey string
	// MaxRetries bounds retries of idempotent operations on 5xx or network
	// errors. Zero means the default (3).
	MaxRetries int
	// HTTPClient is optional.
	HTTPClient *http.Client
}

// S3ConfigFromEnv reads DGIT_S3_ENDPOINT, _BUCKET, _REGION, _ACCESS_KEY and
// _SECRET_KEY. Region defaults to us-east-1 and bucket to "halyard".
func S3ConfigFromEnv() (S3Config, error) {
	c := S3Config{
		Endpoint:  os.Getenv("DGIT_S3_ENDPOINT"),
		Bucket:    os.Getenv("DGIT_S3_BUCKET"),
		Region:    os.Getenv("DGIT_S3_REGION"),
		AccessKey: os.Getenv("DGIT_S3_ACCESS_KEY"),
		SecretKey: os.Getenv("DGIT_S3_SECRET_KEY"),
	}
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	if c.Bucket == "" {
		c.Bucket = "halyard"
	}
	if c.Endpoint == "" {
		return c, errors.New("storage: DGIT_S3_ENDPOINT is not set")
	}
	return c, nil
}

// S3 is a Store backed by an S3-compatible object store, using a minimal
// in-repo SigV4 client (design decision D12).
type S3 struct {
	cfg  S3Config
	base *url.URL
	hc   *http.Client
}

// NewS3 builds a client without touching the network.
func NewS3(cfg S3Config) (*S3, error) {
	u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("storage: bad s3 endpoint %q", cfg.Endpoint)
	}
	if cfg.Bucket == "" {
		return nil, errors.New("storage: s3 bucket is required")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 3
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &S3{cfg: cfg, base: u, hc: hc}, nil
}

// NewS3EnsureBucket is NewS3 plus creating the bucket when it is missing.
// It retries for a while so it tolerates an object store that is still booting.
func NewS3EnsureBucket(ctx context.Context, cfg S3Config) (*S3, error) {
	s, err := NewS3(cfg)
	if err != nil {
		return nil, err
	}
	if err := s.EnsureBucket(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// EnsureBucket creates the bucket if it does not exist. An already-owned
// bucket is not an error.
func (s *S3) EnsureBucket(ctx context.Context) error {
	var last error
	for i := 0; i < 30; i++ {
		resp, err := s.do(ctx, http.MethodHead, "", nil, nil, nil)
		if err == nil {
			code := resp.StatusCode
			drain(resp)
			if code == 200 {
				return nil
			}
			if code == 404 {
				resp, err = s.do(ctx, http.MethodPut, "", nil, nil, nil)
				if err == nil {
					code = resp.StatusCode
					body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
					resp.Body.Close()
					if code == 200 || strings.Contains(string(body), "BucketAlreadyOwnedByYou") {
						return nil
					}
					last = fmt.Errorf("create bucket: status %d: %s", code, body)
					if code < 500 {
						return fmt.Errorf("%w: %v", ErrUnavailable, last)
					}
				} else {
					last = err
				}
			} else {
				last = fmt.Errorf("head bucket: status %d", code)
				if code < 500 {
					return fmt.Errorf("%w: %v", ErrUnavailable, last)
				}
			}
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("%w: ensure bucket: %v", ErrUnavailable, last)
}

func drain(r *http.Response) {
	io.Copy(io.Discard, io.LimitReader(r.Body, 1<<16))
	r.Body.Close()
}

func cleanETag(e string) Version {
	return Version(strings.Trim(strings.TrimPrefix(e, "W/"), `"`))
}

func quoteETag(v Version) string { return `"` + string(v) + `"` }

// do performs one signed request. key=="" addresses the bucket itself.
func (s *S3) do(ctx context.Context, method, key string, query url.Values, hdr map[string]string, body []byte) (*http.Response, error) {
	u := *s.base
	p := strings.TrimRight(s.base.Path, "/") + "/" + s.cfg.Bucket
	if key != "" {
		p += "/" + key
	}
	u.Path = p
	u.RawPath = ""
	canonPath := uriEncode(p, false)
	canonQuery := canonicalQuery(query)
	u.RawQuery = canonQuery

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.URL.RawPath = canonPath
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}
	s.sign(req, canonPath, canonQuery, body)
	return s.hc.Do(req)
}

func (s *S3) sign(req *http.Request, canonPath, canonQuery string, body []byte) {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Host = req.URL.Host

	names := []string{"host"}
	vals := map[string]string{"host": req.Host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "authorization" || lk == "user-agent" || lk == "content-length" {
			continue
		}
		names = append(names, lk)
		vals[lk] = strings.Join(strings.Fields(strings.Join(v, ",")), " ")
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, n := range names {
		ch.WriteString(n + ":" + vals[n] + "\n")
	}
	signed := strings.Join(names, ";")
	canon := strings.Join([]string{req.Method, canonPath, canonQuery, ch.String(), signed, payloadHash}, "\n")
	scope := date + "/" + s.cfg.Region + "/s3/aws4_request"
	csum := sha256.Sum256([]byte(canon))
	sts := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(csum[:])
	k := hmacSHA([]byte("AWS4"+s.cfg.SecretKey), date)
	k = hmacSHA(k, s.cfg.Region)
	k = hmacSHA(k, "s3")
	k = hmacSHA(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA(k, sts))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKey, scope, signed, sig))
}

func hmacSHA(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// retryable reports whether a failed attempt may be retried.
func retryable(resp *http.Response, err error) bool {
	if err != nil {
		return true
	}
	return resp.StatusCode >= 500
}

// call runs a request with bounded retries when idempotent is true. The
// returned response (if any) has an unread body that the caller must close.
func (s *S3) call(ctx context.Context, idempotent bool, method, key string, query url.Values, hdr map[string]string, body []byte) (*http.Response, error) {
	attempts := 1
	if idempotent {
		attempts += s.cfg.MaxRetries
	}
	backoff := 50 * time.Millisecond
	var lastErr error
	for i := 0; i < attempts; i++ {
		resp, err := s.do(ctx, method, key, query, hdr, body)
		if !retryable(resp, err) {
			return resp, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
		} else {
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
			if i == attempts-1 {
				// Hand the 5xx back so the caller maps it.
				return resp, nil
			}
			drain(resp)
		}
		if i < attempts-1 {
			slog.Debug("s3 retry", "method", method, "key", key, "err", lastErr, "attempt", i+1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
			backoff *= 2
		}
	}
	return nil, fmt.Errorf("%w: %v", ErrUnavailable, lastErr)
}

func unavailable(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUnavailable, fmt.Sprintf(format, a...))
}

func (s *S3) wrapNet(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrUnavailable, err)
}

func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func errBody(resp *http.Response) string {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<12))
	resp.Body.Close()
	return strings.TrimSpace(string(b))
}

func (s *S3) Get(ctx context.Context, key string) ([]byte, Version, error) {
	d, v, _, err := s.get(ctx, key, "")
	return d, v, err
}

func (s *S3) GetIfChanged(ctx context.Context, key string, have Version) ([]byte, Version, bool, error) {
	return s.get(ctx, key, have)
}

func (s *S3) get(ctx context.Context, key string, have Version) ([]byte, Version, bool, error) {
	var hdr map[string]string
	if have != "" {
		hdr = map[string]string{"If-None-Match": quoteETag(have)}
	}
	resp, err := s.call(ctx, true, http.MethodGet, key, nil, hdr, nil)
	if err != nil {
		return nil, "", false, s.wrapNet(ctx, err)
	}
	switch {
	case resp.StatusCode == 304:
		v := cleanETag(resp.Header.Get("ETag"))
		drain(resp)
		if v == "" {
			v = have
		}
		return nil, v, true, nil
	case resp.StatusCode == 200:
		v := cleanETag(resp.Header.Get("ETag"))
		data, err := readBody(resp)
		if err != nil {
			return nil, "", false, s.wrapNet(ctx, err)
		}
		return data, v, false, nil
	case resp.StatusCode == 404:
		drain(resp)
		return nil, "", false, ErrNotFound
	default:
		return nil, "", false, unavailable("get %s: status %d: %s", key, resp.StatusCode, errBody(resp))
	}
}

func (s *S3) Put(ctx context.Context, key string, data []byte) (Version, error) {
	resp, err := s.call(ctx, true, http.MethodPut, key, nil, nil, data)
	if err != nil {
		return "", s.wrapNet(ctx, err)
	}
	if resp.StatusCode == 200 {
		v := cleanETag(resp.Header.Get("ETag"))
		drain(resp)
		return v, nil
	}
	return "", unavailable("put %s: status %d: %s", key, resp.StatusCode, errBody(resp))
}

// PutIf is not retried: a lost acknowledgement followed by a retry would
// report a spurious precondition failure for a write that actually landed.
// Callers (the index layer) already handle that case.
func (s *S3) PutIf(ctx context.Context, key string, data []byte, expected Version) (Version, error) {
	hdr := map[string]string{}
	if expected == "" {
		hdr["If-None-Match"] = "*"
	} else {
		hdr["If-Match"] = quoteETag(expected)
	}
	resp, err := s.call(ctx, false, http.MethodPut, key, nil, hdr, data)
	if err != nil {
		return "", s.wrapNet(ctx, err)
	}
	switch resp.StatusCode {
	case 200:
		v := cleanETag(resp.Header.Get("ETag"))
		drain(resp)
		return v, nil
	case 412, 409:
		drain(resp)
		return "", ErrPreconditionFailed
	case 404:
		// If-Match against a missing key: the expected version does not exist.
		drain(resp)
		if expected != "" {
			return "", ErrPreconditionFailed
		}
		return "", unavailable("putif %s: unexpected 404", key)
	default:
		return "", unavailable("putif %s: status %d: %s", key, resp.StatusCode, errBody(resp))
	}
}

func (s *S3) Delete(ctx context.Context, key string) error {
	resp, err := s.call(ctx, true, http.MethodDelete, key, nil, nil, nil)
	if err != nil {
		return s.wrapNet(ctx, err)
	}
	if resp.StatusCode == 204 || resp.StatusCode == 200 || resp.StatusCode == 404 {
		drain(resp)
		return nil
	}
	return unavailable("delete %s: status %d: %s", key, resp.StatusCode, errBody(resp))
}

type listResult struct {
	IsTruncated           bool     `xml:"IsTruncated"`
	NextContinuationToken string   `xml:"NextContinuationToken"`
	Keys                  []string `xml:"Contents>Key"`
}

func (s *S3) List(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := s.call(ctx, true, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return nil, s.wrapNet(ctx, err)
		}
		if resp.StatusCode != 200 {
			return nil, unavailable("list %q: status %d: %s", prefix, resp.StatusCode, errBody(resp))
		}
		body, err := readBody(resp)
		if err != nil {
			return nil, s.wrapNet(ctx, err)
		}
		var lr listResult
		if err := xml.Unmarshal(body, &lr); err != nil {
			return nil, unavailable("list %q: bad xml: %v", prefix, err)
		}
		out = append(out, lr.Keys...)
		if !lr.IsTruncated || lr.NextContinuationToken == "" {
			break
		}
		token = lr.NextContinuationToken
	}
	sort.Strings(out)
	return out, nil
}
