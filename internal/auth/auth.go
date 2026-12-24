// Package auth is Halyard's dependency-free authentication and authorization.
//
// Credentials are static bearer tokens configured through the environment
// (see FromEnv). A token has a role (read, write or admin) and an optional
// repository prefix. Git clients present it as the password of HTTP Basic
// (the user name is ignored), which is what credential helpers and URLs like
// http://x:TOKEN@host/ send, or as "Authorization: Bearer TOKEN".
//
// The same Policy and middleware protect the gateway, the storage nodes and
// the coordinator. Requests are classified by path (see Classify) and each
// class needs a minimum role. Tokens are compared in constant time and are
// never logged.
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"path"
	"strings"
)

// Role is a privilege level. Higher roles imply lower ones.
type Role int

const (
	RoleNone Role = iota
	RoleRead
	RoleWrite
	RoleAdmin
)

func (r Role) String() string {
	switch r {
	case RoleRead:
		return "read"
	case RoleWrite:
		return "write"
	case RoleAdmin:
		return "admin"
	}
	return "none"
}

// ParseRole parses "read", "write" or "admin".
func ParseRole(s string) (Role, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "read":
		return RoleRead, nil
	case "write":
		return RoleWrite, nil
	case "admin":
		return RoleAdmin, nil
	}
	return RoleNone, fmt.Errorf("unknown role %q (want read, write or admin)", s)
}

// Token is one configured credential.
type Token struct {
	Secret string
	Role   Role
	// Prefix limits a token to repositories under it ("acme/" or "acme").
	// Empty means every repository. It only restricts Git paths; the admin
	// and coordinator APIs are not repository scoped, so admin tokens may not
	// carry a prefix (Parse rejects it). Matching is case-insensitive, so
	// tenants whose names differ only by case cannot be told apart (and
	// would alias on a case-insensitive filesystem anyway).
	Prefix string
}

// MinTokenLen is the length below which FromEnv reports a weak token.
const MinTokenLen = 16

// Parse parses "token:role[:repo-prefix],token:role,...". Whitespace around
// entries is ignored. Secrets may not contain ':' or ','. It rejects empty
// tokens, an empty or "/" prefix field (which would silently mean "every
// repository"), an admin token with a prefix (admin is global) and duplicate
// tokens. Callers must treat any error as fatal at startup. The error never
// includes a secret.
func Parse(spec string) ([]Token, error) {
	var out []Token
	seen := map[string]bool{}
	for i, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		f := strings.Split(part, ":")
		if len(f) < 2 || len(f) > 3 {
			return nil, fmt.Errorf("auth token entry %d: want token:role[:repo-prefix]", i+1)
		}
		if f[0] == "" {
			return nil, fmt.Errorf("auth token entry %d: empty token", i+1)
		}
		role, err := ParseRole(f[1])
		if err != nil {
			return nil, fmt.Errorf("auth token entry %d: %w", i+1, err)
		}
		t := Token{Secret: f[0], Role: role}
		if len(f) == 3 {
			t.Prefix = strings.TrimPrefix(strings.TrimSpace(f[2]), "/")
			if t.Prefix == "" {
				return nil, fmt.Errorf("auth token entry %d: empty repo prefix (omit the field for all repositories)", i+1)
			}
			if role == RoleAdmin {
				return nil, fmt.Errorf("auth token entry %d: admin tokens are global and cannot have a repo prefix", i+1)
			}
		}
		if seen[t.Secret] {
			return nil, fmt.Errorf("auth token entry %d: duplicate token", i+1)
		}
		seen[t.Secret] = true
		out = append(out, t)
	}
	return out, nil
}

type entry struct {
	hash   [sha256.Size]byte
	role   Role
	prefix string
}

// Policy decides whether a request may proceed. The zero value is not
// usable; build one with New, Open or FromEnv. A Policy is immutable and safe
// for concurrent use.
type Policy struct {
	entries []entry
	// enabled: tokens are required. When false every request is anonymous.
	enabled bool
	// adminOpen applies when !enabled: whether admin endpoints are served.
	adminOpen bool
	metrics   *[sha256.Size]byte
	weak      int // tokens shorter than MinTokenLen
}

// Options tune New.
type Options struct {
	// AdminEnabled serves admin and fault endpoints when no tokens are
	// configured (test and demo environments). Ignored when tokens exist.
	AdminEnabled bool
	// MetricsToken, when set, is required for /metrics (an admin token also works).
	MetricsToken string
}

// New builds a policy. With no tokens, authentication is disabled.
func New(tokens []Token, o Options) *Policy {
	p := &Policy{enabled: len(tokens) > 0, adminOpen: o.AdminEnabled}
	for _, t := range tokens {
		if len(t.Secret) < MinTokenLen {
			p.weak++
		}
		p.entries = append(p.entries, entry{hash: sha256.Sum256([]byte(t.Secret)), role: t.Role, prefix: t.Prefix})
	}
	if o.MetricsToken != "" {
		h := sha256.Sum256([]byte(o.MetricsToken))
		p.metrics = &h
	}
	return p
}

// Open is the policy for in-process use and tests: no authentication, admin
// endpoints served.
func Open() *Policy { return New(nil, Options{AdminEnabled: true}) }

// Enabled reports whether tokens are required.
func (p *Policy) Enabled() bool { return p != nil && p.enabled }

// AdminServed reports whether admin endpoints respond at all.
func (p *Policy) AdminServed() bool { return p == nil || p.enabled || p.adminOpen }

// Kind is the class of a request, which decides the role it needs.
type Kind int

const (
	// KindPublic needs nothing (/healthz).
	KindPublic Kind = iota
	// KindMetrics is /metrics: open unless a metrics token is configured.
	KindMetrics
	// KindRead is fetch and clone.
	KindRead
	// KindWrite is push.
	KindWrite
	// KindInternal is the coordinator surface used by services (heartbeat,
	// overview, node, peer and placement lists). Admin role (or the service
	// token, which is an admin token) when auth is on, open otherwise.
	KindInternal
	// KindAdmin is /admin/*, fault and rebuild endpoints and gateway status.
	// Admin role when auth is on, disabled unless AdminEnabled otherwise.
	KindAdmin
)

// RepoOf returns the repository of a Git path "/<repo>.git/<rest>".
func RepoOf(path string) (repo, rest string, ok bool) {
	p := strings.TrimPrefix(path, "/")
	i := strings.Index(p, ".git/")
	if i < 0 {
		return "", "", false
	}
	return p[:i], p[i+len(".git/"):], true
}

// reservedSegments are first path segments owned by service endpoints.
var reservedSegments = []string{"admin", "api", "gateway", "metrics", "healthz"}

// ReservedRepo reports whether a repository name collides with a service
// endpoint: its first segment (compared case-insensitively) is admin, api,
// gateway, metrics or healthz. Such a repository would be served under a
// path Classify treats as a service path, so nodes and the coordinator must
// refuse to create it (node.ValidRepo should return false for these).
func ReservedRepo(name string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(name, "/"), "/")
	first = strings.ToLower(first)
	for _, r := range reservedSegments {
		if first == r {
			return true
		}
	}
	return false
}

// Classify maps a request to its kind and, for Git paths, its repository.
// Reserved service prefixes (/admin/, /api/, /gateway/, /metrics, /healthz)
// are matched first, so a ".git/" later in such a path (for example
// /api/rebuild/n1/x.git/y) can never turn a service request into a Git
// read. Unknown paths are KindAdmin (deny by default). The path is cleaned
// first so "/./", "//" and "/../" tricks classify as the path they resolve to.
func Classify(r *http.Request) (Kind, string) {
	p := r.URL.Path
	if p == "" {
		p = "/"
	}
	p = path.Clean(p)
	switch p {
	case "/healthz":
		return KindPublic, ""
	case "/metrics":
		return KindMetrics, ""
	case "/api/heartbeat", "/api/overview", "/api/nodes", "/api/peers", "/api/placement":
		return KindInternal, ""
	}
	if ReservedRepo(p) {
		return KindAdmin, ""
	}
	if repo, rest, ok := RepoOf(p); ok {
		switch {
		case rest == "git-receive-pack":
			return KindWrite, repo
		case rest == "info/refs" && r.URL.Query().Get("service") == "git-receive-pack":
			return KindWrite, repo
		}
		return KindRead, repo
	}
	return KindAdmin, ""
}

// Decision is the outcome of Authorize.
type Decision struct {
	Allowed bool
	Status  int // 401, 403 when not allowed
	Message string
	// Challenge asks the client for Basic credentials (401 on Git paths).
	Challenge bool
}

// token extracts the presented secret: the Basic password (or the user name
// when the password is empty), or the Bearer value.
func token(r *http.Request) string {
	h := r.Header.Get("Authorization")
	scheme, val, ok := strings.Cut(h, " ")
	if !ok {
		return ""
	}
	val = strings.TrimSpace(val)
	switch strings.ToLower(scheme) {
	case "bearer":
		return val
	case "basic":
		raw, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			return ""
		}
		user, pass, _ := strings.Cut(string(raw), ":")
		if pass != "" {
			return pass
		}
		return user
	}
	return ""
}

func prefixOK(prefix, repo string) bool {
	if prefix == "" {
		return true
	}
	prefix, repo = strings.ToLower(prefix), strings.ToLower(repo)
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(repo, prefix)
	}
	return repo == prefix || strings.HasPrefix(repo, prefix+"/")
}

func need(k Kind) Role {
	switch k {
	case KindRead:
		return RoleRead
	case KindWrite:
		return RoleWrite
	}
	return RoleAdmin
}

// Authorize decides one request. It never logs or returns the token.
func (p *Policy) Authorize(r *http.Request) Decision {
	ok := Decision{Allowed: true}
	if p == nil {
		return ok
	}
	kind, repo := Classify(r)
	if kind == KindPublic {
		return ok
	}
	if kind == KindMetrics {
		if p.metrics == nil {
			return ok
		}
		tok := token(r)
		h := sha256.Sum256([]byte(tok))
		match := tok != "" && subtle.ConstantTimeCompare(h[:], p.metrics[:]) == 1
		if match || p.tokenHas(tok, RoleAdmin, "") == 1 {
			return ok
		}
		return Decision{Status: 401, Message: "metrics token required", Challenge: false}
	}
	if !p.enabled {
		if kind == KindAdmin && !p.adminOpen {
			return Decision{Status: http.StatusForbidden, Message: "admin API disabled (set DGIT_ADMIN_ENABLED=1 for test environments or configure DGIT_AUTH_TOKENS)"}
		}
		return ok
	}
	if kind == KindInternal {
		kind = KindAdmin
	}
	git := kind == KindRead || kind == KindWrite
	tok := token(r)
	if tok == "" {
		return Decision{Status: 401, Message: "authentication required", Challenge: git}
	}
	switch p.tokenHas(tok, need(kind), repoScope(git, repo)) {
	case 1:
		return ok
	case 0:
		return Decision{Status: 401, Message: "invalid credentials", Challenge: git}
	}
	return Decision{Status: 403, Message: "insufficient permissions for this request"}
}

func repoScope(git bool, repo string) string {
	if git {
		return repo
	}
	return ""
}

// tokenHas returns 1 if tok authorizes role (and repo, for non-empty repo),
// -1 if tok is a known token that does not, 0 if tok is unknown. Every
// configured entry is compared, with no early exit, in constant time.
func (p *Policy) tokenHas(tok string, role Role, repo string) int {
	h := sha256.Sum256([]byte(tok))
	known, allowed := 0, 0
	for i := range p.entries {
		e := &p.entries[i]
		m := subtle.ConstantTimeCompare(h[:], e.hash[:])
		known |= m
		if e.role >= role && (repo == "" || prefixOK(e.prefix, repo)) {
			allowed |= m
		}
	}
	switch {
	case allowed == 1:
		return 1
	case known == 1:
		return -1
	}
	return 0
}

// Middleware enforces the policy in front of next.
func (p *Policy) Middleware(next http.Handler) http.Handler {
	if p == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := p.Authorize(r)
		if d.Allowed {
			next.ServeHTTP(w, r)
			return
		}
		Deny(w, d)
	})
}

// Deny writes the response for a refused decision.
func Deny(w http.ResponseWriter, d Decision) {
	if d.Status == http.StatusUnauthorized {
		if d.Challenge {
			w.Header().Set("WWW-Authenticate", `Basic realm="halyard", charset="UTF-8"`)
		} else {
			w.Header().Set("WWW-Authenticate", `Bearer realm="halyard"`)
		}
	}
	http.Error(w, d.Message, d.Status)
}
