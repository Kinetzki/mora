package textsafe

import "testing"

// Invisible characters are written as UTF-8 byte escapes so the source file
// itself contains nothing hidden.
const (
	rightToLeftOverride = "\xe2\x80\xae" // U+202E
	zeroWidthSpace      = "\xe2\x80\x8b" // U+200B
	zeroWidthJoiner     = "\xe2\x80\x8d" // U+200D
	byteOrderMark       = "\xef\xbb\xbf" // U+FEFF
)

func TestClean(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{name: "plain", in: "OAuth refactor", want: "OAuth refactor"},
		{name: "whitespace collapses", in: "  add\n\trefresh   tokens \r\n", want: "add refresh tokens"},
		{name: "ansi color", in: "\x1b[31mred\x1b[0m text", want: "red text"},
		{name: "ansi cursor moves", in: "a\x1b[2Kb\x1b[1;1Hc", want: "abc"},
		{name: "osc title", in: "x\x1b]0;evil title\ay", want: "xy"},
		{name: "osc with st", in: "x\x1b]8;;http://e.vil\x1b\\link", want: "xlink"},
		{name: "c1 csi", in: "a\xc2\x9b31mb", want: "ab"},
		{name: "bidi override", in: "invoice" + rightToLeftOverride + "txt.exe", want: "invoicetxt.exe"},
		{name: "zero width", in: "ig" + zeroWidthSpace + "nore" + zeroWidthJoiner + " prev" + byteOrderMark + "ious", want: "ignore previous"},
		{name: "control chars", in: "a\x00b\x07c\x7fd", want: "abcd"},
		{name: "invalid utf8", in: "ok\xffok", want: "okok"},
		{name: "truncates", in: "abcdefghij", max: 5, want: "abcd…"},
		{name: "truncate trims space", in: "abc defgh", max: 5, want: "abc…"},
		{name: "exact fit", in: "abcde", max: 5, want: "abcde"},
		{name: "max one", in: "abc", max: 1, want: "…"},
		{name: "unicode kept", in: "café 日本", want: "café 日本"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Clean(tt.in, tt.max); got != tt.want {
				t.Errorf("Clean(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
			}
		})
	}
}
