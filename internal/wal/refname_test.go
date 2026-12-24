package wal

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestValidRefName(t *testing.T) {
	long := "refs/heads/" + strings.Repeat("a", 1100)
	cases := []struct {
		name string
		ok   bool
	}{
		{"refs/heads/main", true},
		{"refs/heads/feature/x-y_z.1", true},
		{"refs/tags/v1.0.0", true},
		{"refs/notes/commits", true},
		{"refs/heads/ünï", true},
		{"refs/foo", true},
		{"", false},
		{"HEAD", false},
		{"ORIG_HEAD", false},
		{"FETCH_HEAD", false},
		{"heads/main", false},
		{"refs", false},
		{"refs/", false},
		{"refs/heads/", false},
		{"/refs/heads/a", false},
		{"refs//heads/a", false},
		{"refs/heads//a", false},
		{"refs/heads/-x", false},
		{"refs/-heads/x", false},
		{"refs/heads/a..b", false},
		{"refs/heads/.hidden", false},
		{"refs/heads/a/.b", false},
		{"refs/heads/a.lock", false},
		{"refs/heads/a.lock/b", false},
		{"refs/heads/a.", false},
		{"refs/heads/a b", false},
		{"refs/heads/a~1", false},
		{"refs/heads/a^", false},
		{"refs/heads/a:b", false},
		{"refs/heads/a?", false},
		{"refs/heads/a*", false},
		{"refs/heads/a[", false},
		{"refs/heads/a\\b", false},
		{"refs/heads/a@{1}", false},
		{"refs/heads/@", true},
		{"refs/heads/a\nb", false},
		{"refs/heads/a\x00b", false},
		{"refs/heads/a\tb", false},
		{"refs/heads/a\x7fb", false},
		{"refs/heads/a\xffb", false},
		{long, false},
	}
	for _, c := range cases {
		err := ValidRefName(c.name)
		if (err == nil) != c.ok {
			t.Errorf("ValidRefName(%q) = %v, want ok=%v", c.name, err, c.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidRef) {
			t.Errorf("error for %q does not wrap ErrInvalidRef: %v", c.name, err)
		}
	}
}

// Everything we accept must be accepted by git, and everything git rejects
// must be rejected by us (we may be stricter, never looser).
func TestValidRefNameAgainstGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	names := []string{
		"refs/heads/main", "refs/heads/a..b", "refs/heads/a.lock", "refs/heads/.x", "refs/heads/a.",
		"refs/heads/a b", "refs/heads/a~", "refs/heads/a^", "refs/heads/a:", "refs/heads/a?", "refs/heads/a*",
		"refs/heads/a[", "refs/heads/a\\", "refs/heads/a@{", "refs/heads//a", "refs/heads/a/", "refs/heads/@",
		"refs/heads/a\tb", "refs/heads/a\x7f", "refs/foo", "refs", "refs/", "HEAD", "refs/heads/-x", "refs/heads/a/b/c",
		"refs/tags/v1", "refs/heads/ü", "refs/heads/a.b", "refs/heads/a..", "refs/heads/@{", "refs/heads/{",
	}
	for i := 0; i < 0x80; i++ {
		names = append(names, "refs/heads/a"+string(rune(i))+"b")
	}
	for _, n := range names {
		if strings.ContainsRune(n, 0) || strings.Contains(n, "\n") {
			continue // cannot be passed as an argv or compared reliably
		}
		gitOK := exec.Command("git", "check-ref-format", n).Run() == nil
		ours := ValidRefName(n) == nil
		if ours && !gitOK {
			t.Errorf("we accept %q but git rejects it", n)
		}
		_ = gitOK
	}
}

func TestValidSHA(t *testing.T) {
	good := []string{ZeroSHA, strings.Repeat("a", 40), "0123456789abcdef0123456789abcdef01234567"}
	bad := []string{"", "abc", strings.Repeat("A", 40), strings.Repeat("g", 40), strings.Repeat("a", 41), strings.Repeat("a", 64), strings.Repeat("a", 39) + "\n"}
	for _, s := range good {
		if err := ValidSHA(s); err != nil {
			t.Errorf("ValidSHA(%q) = %v", s, err)
		}
	}
	for _, s := range bad {
		if err := ValidSHA(s); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("ValidSHA(%q) = %v, want ErrInvalidRef", s, err)
		}
	}
}
