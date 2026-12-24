package wal

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxRefNameLen bounds the length of a reference name accepted from a client.
const MaxRefNameLen = 1024

// ErrInvalidRef marks a reference name or object id that must never enter the
// log. Errors returned by the validators wrap it.
var ErrInvalidRef = errors.New("wal: invalid reference")

func badRef(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRef, fmt.Sprintf(format, a...))
}

// ValidRefName reports whether name may be published: it must live under
// refs/, obey git check-ref-format, and additionally contain no component
// that starts with '-', no control characters, no NUL and be at most
// MaxRefNameLen bytes. Names such as HEAD or ORIG_HEAD are refused because
// they are not listed by for-each-ref and so can never be verified.
func ValidRefName(name string) error {
	if name == "" {
		return badRef("empty name")
	}
	if len(name) > MaxRefNameLen {
		return badRef("name longer than %d bytes", MaxRefNameLen)
	}
	if !utf8.ValidString(name) {
		return badRef("name is not valid UTF-8")
	}
	if !strings.HasPrefix(name, "refs/") {
		return badRef("name must start with refs/")
	}
	if strings.HasSuffix(name, "/") {
		return badRef("name ends with a slash")
	}
	if strings.HasSuffix(name, ".") {
		return badRef("name ends with a dot")
	}
	if strings.Contains(name, "..") {
		return badRef("name contains \"..\"")
	}
	if strings.Contains(name, "@{") {
		return badRef("name contains \"@{\"")
	}
	if name == "@" {
		return badRef("name is @")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c < 0x20 || c == 0x7f:
			return badRef("control character 0x%02x in name", c)
		case strings.IndexByte(" ~^:?*[\\", c) >= 0:
			return badRef("forbidden character %q in name", c)
		}
	}
	comps := strings.Split(name, "/")
	for _, c := range comps {
		switch {
		case c == "":
			return badRef("empty path component")
		case c[0] == '.':
			return badRef("component %q starts with a dot", c)
		case c[0] == '-':
			return badRef("component %q starts with a dash", c)
		case strings.HasSuffix(c, ".lock"):
			return badRef("component %q ends with .lock", c)
		}
	}
	return nil
}

// ValidSHA reports whether s is a 40 digit lowercase hexadecimal object id.
// SHA-256 repositories are not supported (git.Init creates SHA-1 ones).
func ValidSHA(s string) error {
	if len(s) != 40 {
		return badRef("object id %q is not 40 hex digits", truncate(s))
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return badRef("object id %q is not lowercase hex", truncate(s))
		}
	}
	return nil
}

func truncate(s string) string {
	if len(s) > 48 {
		return s[:48] + "..."
	}
	return s
}

// ValidateRefNames checks the names of every update.
func ValidateRefNames(updates []RefUpdate) error {
	for _, u := range updates {
		if err := ValidRefName(u.Ref); err != nil {
			return err
		}
	}
	return nil
}

// ValidateUpdates checks names and both object ids of every update.
func ValidateUpdates(updates []RefUpdate) error {
	if err := ValidateRefNames(updates); err != nil {
		return err
	}
	for _, u := range updates {
		if err := ValidSHA(u.Old); err != nil {
			return err
		}
		if err := ValidSHA(u.New); err != nil {
			return err
		}
	}
	return nil
}
