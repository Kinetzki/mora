// Package pathkey turns repo-relative paths into the keys the hub compares.
//
// Clients do the OS-specific normalization (separators, symlinks, 8.3 names)
// before sending a path. This package re-validates what arrives at the hub
// boundary and derives the key, folding case and Unicode form, so every client
// folds the same way no matter what it runs on.
package pathkey

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// MaxLen is the longest path, in bytes, the hub accepts.
const MaxLen = 1024

// ErrInvalid is wrapped by every error Parse returns.
var ErrInvalid = errors.New("invalid repo-relative path")

// Ref is one file as people see it (Display) and as leases compare it (Key).
// The zero Ref is invalid; only Parse makes valid ones.
type Ref struct {
	key     string
	display string
}

// Key is the folded form used to compare paths. Windows and macOS clones are
// case-insensitive, so src/Auth.ts and src/auth.ts must collide. macOS also
// treats an accented letter and its letter-plus-accent spelling as one name,
// and hands out either.
func (r Ref) Key() string { return r.key }

// Display is the path exactly as the client sent it.
func (r Ref) Display() string { return r.display }

// IsZero reports whether r was never produced by Parse.
func (r Ref) IsZero() bool { return r.key == "" }

func (r Ref) String() string { return r.display }

// MarshalText writes the path as people see it.
func (r Ref) MarshalText() ([]byte, error) { return []byte(r.display), nil }

// UnmarshalText reads a path as Parse does, and refuses what Parse refuses.
func (r *Ref) UnmarshalText(text []byte) error {
	ref, err := Parse(string(text))
	if err != nil {
		return err
	}
	*r = ref
	return nil
}

// Parse validates a repo-relative, slash-separated path and returns its Ref.
func Parse(p string) (Ref, error) {
	if reason := problem(p); reason != "" {
		return Ref{}, fmt.Errorf("%w %q: %s", ErrInvalid, truncate(p), reason)
	}
	return Ref{key: fold(p), display: p}, nil
}

func fold(s string) string { return norm.NFC.String(strings.ToLower(norm.NFC.String(s))) }

// MustParse is Parse for paths known to be valid, such as test fixtures.
func MustParse(p string) Ref {
	r, err := Parse(p)
	if err != nil {
		panic(err)
	}
	return r
}

func problem(p string) string {
	switch {
	case p == "":
		return "empty"
	case len(p) > MaxLen:
		return fmt.Sprintf("longer than %d bytes", MaxLen)
	case !utf8.ValidString(p):
		return "not valid UTF-8"
	case strings.ContainsRune(p, '\\'):
		return "uses backslashes; send forward slashes"
	case strings.HasPrefix(p, "/"), hasDriveLetter(p):
		return "absolute; send a path relative to the repo root"
	}
	if strings.ContainsFunc(p, unreadable) {
		return "contains control or invisible characters"
	}
	for seg := range strings.SplitSeq(p, "/") {
		switch seg {
		case "":
			return "has an empty segment"
		case ".", "..":
			return "contains . or .. segments"
		}
	}
	return ""
}

// unreadable reports runes a path may not contain, because other people's
// agents and terminals read it as text: control characters, invisible format
// characters (bidirectional overrides, zero-width spaces), line and paragraph
// separators, and the replacement character. A path can't be cleaned the way
// free text is, since that would name a different file.
func unreadable(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || r == unicode.ReplacementChar
}

func hasDriveLetter(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ('a' <= p[0] && p[0] <= 'z' || 'A' <= p[0] && p[0] <= 'Z')
}

func truncate(p string) string {
	const keep = 80
	if len(p) <= keep {
		return p
	}
	return p[:keep] + "…"
}
