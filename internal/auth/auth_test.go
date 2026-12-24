package auth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	toks, err := Parse(" a1:read , b2:write:acme/ ,c3:admin")
	if err != nil {
		t.Fatal(err)
	}
	want := []Token{{"a1", RoleRead, ""}, {"b2", RoleWrite, "acme/"}, {"c3", RoleAdmin, ""}}
	if len(toks) != len(want) {
		t.Fatalf("got %v", toks)
	}
	for i := range want {
		if toks[i] != want[i] {
			t.Errorf("%d: got %v want %v", i, toks[i], want[i])
		}
	}
	for _, bad := range []string{"tok", "tok:root", ":read", "a:read:b:c", "tok:write:", "tok:write:/", "tok:read: ", "tok:admin:acme/", "a:read,a:write", "a:read,a:read:acme"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	if _, err := Parse("topsecretvalue:bogus"); err == nil || strings.Contains(err.Error(), "topsecretvalue") {
		t.Errorf("error must exist and not leak the secret: %v", err)
	}
	if toks, err := Parse(""); err != nil || len(toks) != 0 {
		t.Fatal("empty spec must parse to no tokens")
	}
}

func req(method, target string, hdr map[string]string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

func basic(user, pass string) map[string]string {
	return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))}
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func TestClassify(t *testing.T) {
	cases := []struct {
		method, url string
		kind        Kind
		repo        string
	}{
		{"GET", "/healthz", KindPublic, ""},
		{"GET", "/metrics", KindMetrics, ""},
		{"GET", "/org/app.git/info/refs?service=git-upload-pack", KindRead, "org/app"},
		{"GET", "/org/app.git/info/refs?service=git-receive-pack", KindWrite, "org/app"},
		{"POST", "/org/app.git/git-upload-pack", KindRead, "org/app"},
		{"POST", "/org/app.git/git-receive-pack", KindWrite, "org/app"},
		{"GET", "/org/app.git/HEAD", KindRead, "org/app"},
		{"GET", "/admin/status", KindAdmin, ""},
		{"POST", "/admin/fault/kill", KindAdmin, ""},
		{"POST", "/api/fault/n1/kill", KindAdmin, ""},
		{"POST", "/api/rebuild/n1/org/app", KindAdmin, ""},
		{"POST", "/api/heartbeat", KindInternal, ""},
		{"GET", "/api/overview", KindInternal, ""},
		{"GET", "/api/nodes", KindInternal, ""},
		{"GET", "/api/peers", KindInternal, ""},
		{"GET", "/api/placement?repo=x", KindInternal, ""},
		// Reserved prefixes win over a later ".git/".
		{"POST", "/api/rebuild/n1/x.git/y", KindAdmin, ""},
		{"GET", "/admin/repos/foo.git/index", KindAdmin, ""},
		{"POST", "/api/fault/x.git/kill", KindAdmin, ""},
		{"GET", "/gateway/x.git/info/refs", KindAdmin, ""},
		{"GET", "/metrics/x.git/info/refs", KindAdmin, ""},
		{"GET", "/healthz/x.git/info/refs", KindAdmin, ""},
		{"GET", "//api/rebuild/n1/x.git/y", KindAdmin, ""},
		{"GET", "/org/../admin/x.git/y", KindAdmin, ""},
		{"GET", "/metrics.git/info/refs", KindRead, "metrics"},
		{"GET", "/gateway/status", KindAdmin, ""},
		{"GET", "/anything/else", KindAdmin, ""},
	}
	for _, c := range cases {
		k, repo := Classify(req(c.method, c.url, nil))
		if k != c.kind || repo != c.repo {
			t.Errorf("%s %s: got (%v,%q) want (%v,%q)", c.method, c.url, k, repo, c.kind, c.repo)
		}
	}
}

func TestRoleMatrix(t *testing.T) {
	toks, _ := Parse("rd:read,wr:write,ad:admin,sc:write:acme/,sd:read:acme")
	p := New(toks, Options{})
	const (
		fetch = "/acme/app.git/info/refs?service=git-upload-pack"
		upack = "/acme/app.git/git-upload-pack"
		pushA = "/acme/app.git/info/refs?service=git-receive-pack"
		rpack = "/acme/app.git/git-receive-pack"
		other = "/other/app.git/info/refs?service=git-upload-pack"
		oPush = "/other/app.git/git-receive-pack"
		adm   = "/admin/status"
		flt   = "/api/fault/n1/kill"
		hb    = "/api/heartbeat"
	)
	type tc struct {
		tok  string
		path string
		want int // 200, 401 or 403
	}
	post := func(path string) string {
		if strings.HasSuffix(path, "-pack") {
			return "POST"
		}
		return "GET"
	}
	cases := []tc{
		{"", fetch, 401}, {"bad", fetch, 401}, {"bad", adm, 401},
		{"rd", fetch, 200}, {"rd", upack, 200}, {"rd", pushA, 403}, {"rd", rpack, 403}, {"rd", adm, 403}, {"rd", flt, 403}, {"rd", hb, 403},
		{"wr", fetch, 200}, {"wr", pushA, 200}, {"wr", rpack, 200}, {"wr", adm, 403}, {"wr", flt, 403},
		{"ad", fetch, 200}, {"ad", rpack, 200}, {"ad", adm, 200}, {"ad", flt, 200}, {"ad", hb, 200}, {"ad", other, 200},
		{"sc", fetch, 200}, {"sc", rpack, 200}, {"sc", other, 403}, {"sc", oPush, 403}, {"sc", adm, 403},
		{"sd", fetch, 200}, {"sd", other, 403}, {"sd", pushA, 403},
	}
	for _, c := range cases {
		h := map[string]string{}
		if c.tok != "" {
			h = bearer(c.tok)
		}
		got := p.Authorize(req(post(c.path), c.path, h))
		code := 200
		if !got.Allowed {
			code = got.Status
		}
		if code != c.want {
			t.Errorf("token %q %s: got %d want %d", c.tok, c.path, code, c.want)
		}
	}
	// Prefix without trailing slash must not match a sibling ("acme" vs "acmecorp").
	if p.Authorize(req("GET", "/acmecorp/x.git/info/refs?service=git-upload-pack", bearer("sd"))).Allowed {
		t.Error("prefix acme must not match acmecorp/x")
	}
}

func TestBasicAndBearerForms(t *testing.T) {
	p := New([]Token{{"s3cret-token-value", RoleRead, ""}}, Options{})
	url := "/r.git/info/refs?service=git-upload-pack"
	for name, h := range map[string]map[string]string{
		"basic password":      basic("anything", "s3cret-token-value"),
		"basic empty user":    basic("", "s3cret-token-value"),
		"basic token as user": basic("s3cret-token-value", ""),
		"bearer":              bearer("s3cret-token-value"),
		"lowercase scheme":    {"Authorization": "bearer s3cret-token-value"},
	} {
		if !p.Authorize(req("GET", url, h)).Allowed {
			t.Errorf("%s should be allowed", name)
		}
	}
	for name, h := range map[string]map[string]string{
		"wrong":    basic("u", "nope"),
		"garbage":  {"Authorization": "Basic !!!"},
		"scheme":   {"Authorization": "Digest abc"},
		"no space": {"Authorization": "Bearer"},
	} {
		d := p.Authorize(req("GET", url, h))
		if d.Allowed || d.Status != 401 {
			t.Errorf("%s: got %+v", name, d)
		}
	}
}

func TestChallengeHeaders(t *testing.T) {
	p := New([]Token{{"tok-tok-tok-tok-1", RoleRead, ""}}, Options{})
	h := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req("GET", "/r.git/info/refs?service=git-upload-pack", nil))
	if w.Code != 401 || !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("git path: %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req("GET", "/admin/status", nil))
	if w.Code != 401 || strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("admin path: %d %v", w.Code, w.Header())
	}
}

func TestOpenAndDisabledAdmin(t *testing.T) {
	ok := func(p *Policy, m, u string) bool { return p.Authorize(req(m, u, nil)).Allowed }
	closed := New(nil, Options{})
	if !ok(closed, "GET", "/r.git/info/refs?service=git-receive-pack") || !ok(closed, "GET", "/metrics") || !ok(closed, "POST", "/api/heartbeat") {
		t.Error("with auth disabled git, metrics and heartbeat stay open")
	}
	for _, u := range []string{"/admin/status", "/api/fault/n1/kill", "/api/rebuild/n1/x"} {
		d := closed.Authorize(req("POST", u, nil))
		if d.Allowed || d.Status != 403 {
			t.Errorf("%s must be disabled by default: %+v", u, d)
		}
	}
	if !ok(New(nil, Options{AdminEnabled: true}), "POST", "/admin/fault/kill") || !ok(Open(), "GET", "/admin/status") {
		t.Error("DGIT_ADMIN_ENABLED must enable admin")
	}
	// A nil policy never blocks.
	var nilp *Policy
	if !nilp.Authorize(req("GET", "/admin/status", nil)).Allowed {
		t.Error("nil policy blocks")
	}
}

func TestMetricsToken(t *testing.T) {
	p := New([]Token{{"admin-token-0123456", RoleAdmin, ""}}, Options{MetricsToken: "m-token"})
	if p.Authorize(req("GET", "/metrics", nil)).Allowed {
		t.Error("metrics must need a token")
	}
	if !p.Authorize(req("GET", "/metrics", bearer("m-token"))).Allowed || !p.Authorize(req("GET", "/metrics", bearer("admin-token-0123456"))).Allowed {
		t.Error("metrics and admin tokens must work")
	}
	if !p.Authorize(req("GET", "/healthz", nil)).Allowed {
		t.Error("healthz must stay open")
	}
	open := New([]Token{{"admin-token-0123456", RoleAdmin, ""}}, Options{})
	if !open.Authorize(req("GET", "/metrics", nil)).Allowed {
		t.Error("metrics open without DGIT_METRICS_TOKEN")
	}
}

func TestFromEnv(t *testing.T) {
	env := map[string]string{EnvTokens: "r:read", EnvServiceToken: "svc-token-abcdefgh", EnvAdminEnabled: "1"}
	p, err := FromEnv(func(k string) string { return env[k] })
	if err != nil || !p.Enabled() {
		t.Fatal(err, p.Enabled())
	}
	if !p.Authorize(req("GET", "/admin/status", bearer("svc-token-abcdefgh"))).Allowed {
		t.Error("service token must be admin")
	}
	env[EnvServiceToken] = "a:b"
	if _, err := FromEnv(func(k string) string { return env[k] }); err == nil {
		t.Error("service token with colon must fail")
	}
	// Service token alone enables auth.
	p, _ = FromEnv(func(k string) string { return map[string]string{EnvServiceToken: "only-service-token"}[k] })
	if !p.Enabled() || p.Authorize(req("GET", "/r.git/info/refs?service=git-upload-pack", nil)).Allowed {
		t.Error("service token alone must enable auth")
	}
}

func TestReservedRepo(t *testing.T) {
	for _, n := range []string{"admin", "Admin/x", "api/x", "API", "gateway/a/b", "metrics/x", "healthz", "/admin/x"} {
		if !ReservedRepo(n) {
			t.Errorf("%q should be reserved", n)
		}
	}
	for _, n := range []string{"acme/admin", "administrator", "apix/y", "metrics.git", "org/app"} {
		if ReservedRepo(n) {
			t.Errorf("%q should not be reserved", n)
		}
	}
}

func TestNodeNamedLikeRepoCannotReachServiceEndpoints(t *testing.T) {
	toks, _ := Parse("rtok-aaaaaaaaaaaaaa:read,wtok-aaaaaaaaaaaaaa:write,atok-aaaaaaaaaaaaaa:admin")
	p := New(toks, Options{})
	for _, u := range []string{"/api/rebuild/n1/x.git/y", "/admin/repos/foo.git/index", "/api/fault/x.git/kill", "/api/nodes", "/api/peers", "/api/placement"} {
		for _, tok := range []string{"rtok-aaaaaaaaaaaaaa", "wtok-aaaaaaaaaaaaaa"} {
			if d := p.Authorize(req("POST", u, bearer(tok))); d.Allowed || d.Status != 403 {
				t.Errorf("%s with %s: %+v", u, tok, d)
			}
		}
		if d := p.Authorize(req("POST", u, nil)); d.Allowed || d.Status != 401 {
			t.Errorf("%s anonymous: %+v", u, d)
		}
		if d := p.Authorize(req("POST", u, bearer("atok-aaaaaaaaaaaaaa"))); !d.Allowed {
			t.Errorf("%s admin: %+v", u, d)
		}
	}
}

func TestPrefixCaseInsensitive(t *testing.T) {
	toks, err := Parse("tenant-token-0000001:write:Acme/")
	if err != nil {
		t.Fatal(err)
	}
	p := New(toks, Options{})
	for _, u := range []string{"/acme/app.git/git-receive-pack", "/ACME/app.git/git-receive-pack"} {
		if d := p.Authorize(req("POST", u, bearer("tenant-token-0000001"))); !d.Allowed {
			t.Errorf("%s: %+v", u, d)
		}
	}
	if d := p.Authorize(req("POST", "/acmecorp/app.git/git-receive-pack", bearer("tenant-token-0000001"))); d.Allowed {
		t.Error("acmecorp must not match prefix acme/")
	}
}

func TestFromEnvRejectsBadConfig(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for name, m := range map[string]map[string]string{
		"empty prefix":      {EnvTokens: "a1234567890123456:write:"},
		"admin prefix":      {EnvTokens: "a1234567890123456:admin:acme"},
		"duplicate":         {EnvTokens: "a1234567890123456:read,a1234567890123456:write"},
		"service duplicate": {EnvTokens: "a1234567890123456:read", EnvServiceToken: "a1234567890123456"},
	} {
		if _, err := FromEnv(env(m)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
