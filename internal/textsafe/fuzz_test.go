package textsafe

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestCleanUnterminatedSequences(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "lone escape at the end", in: "abc\x1b", want: "abc"},
		{name: "two-byte escape", in: "a\x1bcb", want: "ab"},
		{name: "unterminated csi", in: "keep\x1b[31", want: "keep"},
		{name: "unterminated osc", in: "keep\x1b]0;rest of the line", want: "keep"},
		{name: "unterminated c1 csi", in: "keep\xc2\x9b31", want: "keep"},
		{name: "only whitespace", in: " \t\n ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Clean(tt.in, 0); got != tt.want {
				t.Errorf("Clean(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// FuzzClean checks that output never carries anything invisible or
// executable by a terminal, respects the length cap, and is stable.
func FuzzClean(f *testing.F) {
	for _, seed := range []string{"plain", "\x1b[31mred\x1b[0m", "a\x1b]0;t\a", "x\xe2\x80\xaey", " a \n b ", "\xff\xfe", "\xc2\x9b1m"} {
		f.Add(seed, 10)
	}
	f.Fuzz(func(t *testing.T, s string, max int) {
		max = max % 200
		out := Clean(s, max)
		if !utf8.ValidString(out) {
			t.Fatalf("Clean(%q) = %q is not valid UTF-8", s, out)
		}
		for _, r := range out {
			if r == '\x1b' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || (unicode.IsSpace(r) && r != ' ') {
				t.Fatalf("Clean(%q) = %q keeps %U", s, out, r)
			}
		}
		if strings.HasPrefix(out, " ") || strings.HasSuffix(out, " ") || strings.Contains(out, "  ") {
			t.Fatalf("Clean(%q) = %q has stray spaces", s, out)
		}
		if max > 0 && utf8.RuneCountInString(out) > max {
			t.Fatalf("Clean(%q, %d) = %q is %d runes", s, max, out, utf8.RuneCountInString(out))
		}
		if again := Clean(out, max); again != out {
			t.Fatalf("Clean is not stable: %q then %q", out, again)
		}
	})
}
