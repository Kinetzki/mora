package pathkey

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

// maxPatternLen bounds one pattern, which someone wrote by hand.
const maxPatternLen = 200

// Pattern selects files the way a .gitignore line does:
//   - "go.sum" or "*.pb.go" matches a file name in any folder;
//   - "db/schema.sql", with a slash inside or in front, matches from the
//     repository root;
//   - "generated/" matches everything below a folder of that name;
//   - "**" stands for any number of folders;
//   - "!go.sum" takes files out that an earlier pattern matched.
//
// It compares folded, as keys are, so case and Unicode form don't matter.
type Pattern struct {
	segs   []string
	negate bool
}

// Patterns decide together: the last one that matches a path wins.
type Patterns []Pattern

// ParsePatterns parses each pattern and names the first one it can't use.
func ParsePatterns(list ...string) (Patterns, error) {
	out := make(Patterns, 0, len(list))
	for _, s := range list {
		p, err := parsePattern(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// MustParsePatterns is ParsePatterns for patterns known to be valid.
func MustParsePatterns(list ...string) Patterns {
	ps, err := ParsePatterns(list...)
	if err != nil {
		panic(err)
	}
	return ps
}

func parsePattern(s string) (Pattern, error) {
	bad := func(reason string) (Pattern, error) {
		return Pattern{}, fmt.Errorf("invalid file pattern %q: %s", truncate(s), reason)
	}
	body, negate := strings.CutPrefix(s, "!")
	body, anchored := strings.CutPrefix(body, "/")
	body, folder := strings.CutSuffix(body, "/")
	switch {
	case body == "":
		return bad("empty")
	case len(s) > maxPatternLen:
		return bad(fmt.Sprintf("longer than %d bytes", maxPatternLen))
	case !utf8.ValidString(s):
		return bad("not valid UTF-8")
	case strings.ContainsRune(s, '\\'):
		return bad("uses backslashes; write forward slashes")
	case strings.ContainsFunc(s, unreadable):
		return bad("contains control or invisible characters")
	}
	segs := strings.Split(fold(body), "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return bad("has an empty, . or .. segment")
		}
		if _, err := path.Match(seg, ""); err != nil {
			return bad("has an unfinished [ ] group")
		}
	}
	if len(segs) == 1 && !anchored {
		segs = slices.Insert(segs, 0, "**")
	}
	if folder {
		segs = append(segs, "**", "*")
	}
	return Pattern{segs: segs, negate: negate}, nil
}

// Match reports whether the patterns select r.
func (ps Patterns) Match(r Ref) bool {
	segs := strings.Split(r.key, "/")
	for _, p := range slices.Backward(ps) {
		if matchSegments(p.segs, segs) {
			return !p.negate
		}
	}
	return false
}

// matchSegments matches folder by folder. On a mismatch it goes back to the
// last "**" and lets that take one folder more, so it never tries more than
// len(pattern)*len(segs) steps, however many "**" a pattern has.
func matchSegments(pattern, segs []string) bool {
	p, i := 0, 0
	star, taken := -1, 0
	for i < len(segs) {
		switch {
		case p < len(pattern) && pattern[p] == "**":
			star, taken = p, i
			p++
		case p < len(pattern) && matchSegment(pattern[p], segs[i]):
			p++
			i++
		case star >= 0:
			taken++
			p, i = star+1, taken
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == "**" {
		p++
	}
	return p == len(pattern)
}

func matchSegment(pattern, seg string) bool {
	ok, _ := path.Match(pattern, seg) // parsePattern checked the syntax
	return ok
}
