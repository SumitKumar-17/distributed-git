package auth

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// Environment variables read by FromEnv and ServiceToken.
const (
	EnvTokens       = "DGIT_AUTH_TOKENS"
	EnvAdminEnabled = "DGIT_ADMIN_ENABLED"
	EnvMetricsToken = "DGIT_METRICS_TOKEN"
	EnvServiceToken = "DGIT_SERVICE_TOKEN"
)

// ServiceToken is the credential this process presents to other Halyard
// services (node to coordinator heartbeats, coordinator to node calls,
// gateway to coordinator). It has the admin role.
func ServiceToken() string { return strings.TrimSpace(os.Getenv(EnvServiceToken)) }

// SetService adds the service credential, if configured, to an outgoing request.
func SetService(r *http.Request) {
	if t := ServiceToken(); t != "" {
		r.Header.Set("Authorization", "Bearer "+t)
	}
}

// FromEnv builds the policy from DGIT_AUTH_TOKENS, DGIT_SERVICE_TOKEN (also
// accepted as an admin token so one value configures every service),
// DGIT_ADMIN_ENABLED and DGIT_METRICS_TOKEN.
func FromEnv(getenv func(string) string) (*Policy, error) {
	toks, err := Parse(getenv(EnvTokens))
	if err != nil {
		return nil, err
	}
	if s := strings.TrimSpace(getenv(EnvServiceToken)); s != "" {
		if strings.ContainsAny(s, ":,") {
			return nil, fmt.Errorf("%s may not contain ':' or ','", EnvServiceToken)
		}
		for _, t := range toks {
			if t.Secret == s {
				return nil, fmt.Errorf("%s duplicates a token in %s", EnvServiceToken, EnvTokens)
			}
		}
		toks = append(toks, Token{Secret: s, Role: RoleAdmin})
	}
	adm := getenv(EnvAdminEnabled)
	return New(toks, Options{AdminEnabled: adm == "1" || strings.EqualFold(adm, "true"), MetricsToken: strings.TrimSpace(getenv(EnvMetricsToken))}), nil
}

// OSEnv is FromEnv over the process environment.
func OSEnv() (*Policy, error) { return FromEnv(os.Getenv) }

// Describe logs the effective posture. With no tokens it warns loudly.
func (p *Policy) Describe(log *slog.Logger, component string) {
	if p.Enabled() {
		var r, w, a int
		for _, e := range p.entries {
			switch e.role {
			case RoleRead:
				r++
			case RoleWrite:
				w++
			case RoleAdmin:
				a++
			}
		}
		log.Info("authentication enabled", "component", component, "read_tokens", r, "write_tokens", w, "admin_tokens", a, "metrics_protected", p.metrics != nil)
		if p.weak > 0 {
			log.Warn("some auth tokens are shorter than the recommended minimum; use long random values", "count", p.weak, "min_length", MinTokenLen)
		}
		return
	}
	if p.adminOpen {
		log.Warn("SECURITY WARNING: authentication is DISABLED and the admin and fault endpoints are ENABLED (DGIT_ADMIN_ENABLED=1). Anyone who can reach this port can read, write, kill nodes and wipe disks. Use only in test or demo environments; set DGIT_AUTH_TOKENS otherwise.", "component", component)
		return
	}
	log.Warn("SECURITY WARNING: authentication is DISABLED (DGIT_AUTH_TOKENS is not set): anyone who can reach this port can read and write every repository. Admin and fault endpoints are disabled; set DGIT_ADMIN_ENABLED=1 only in test environments.", "component", component)
}
