// Package textsafe cleans free text that one participant writes and other
// participants' agents and terminals later read: intents, summaries, names,
// branch labels. It defends against prompt injection tricks and terminal
// escape sequences. It is not an HTML escaper.
package textsafe

import (
	"strings"
	"unicode"
)

// Clean drops ANSI escape sequences, control characters and invisible format
// characters (bidirectional overrides, zero-width spaces, BOMs), collapses
// whitespace runs to single spaces, trims, and truncates to maxRunes runes
// with a trailing ellipsis. maxRunes <= 0 means no limit.
func Clean(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	pendingSpace := false
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '\x1b':
			i = skipEscape(runes, i)
			continue
		case r == '\u009b': // C1 control sequence introducer
			i = skipCSI(runes, i+1)
			continue
		case unicode.IsSpace(r):
			pendingSpace = b.Len() > 0
			continue
		case r == unicode.ReplacementChar, unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return truncate(b.String(), maxRunes)
}

// skipEscape returns the index of the last rune of the escape sequence that
// starts with ESC at runes[i].
func skipEscape(runes []rune, i int) int {
	if i+1 >= len(runes) {
		return i
	}
	switch runes[i+1] {
	case '[':
		return skipCSI(runes, i+2)
	case ']': // operating system command, ends with BEL or ESC \
		for j := i + 2; j < len(runes); j++ {
			if runes[j] == '\a' {
				return j
			}
			if runes[j] == '\x1b' && j+1 < len(runes) && runes[j+1] == '\\' {
				return j + 1
			}
		}
		return len(runes) - 1
	default:
		return i + 1
	}
}

// skipCSI returns the index of the final byte of a control sequence whose
// parameters start at runes[i].
func skipCSI(runes []rune, i int) int {
	for j := i; j < len(runes); j++ {
		if runes[j] >= 0x40 && runes[j] <= 0x7e {
			return j
		}
	}
	return len(runes) - 1
}

func truncate(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return strings.TrimRight(string(runes[:maxRunes-1]), " ") + "…"
}
