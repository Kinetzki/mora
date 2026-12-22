package pathkey

import (
	"strings"
	"testing"
)

func TestPatternsMatch(t *testing.T) {
	tests := []struct {
		patterns string // space separated
		path     string
		want     bool
	}{
		{"go.sum", "go.sum", true},
		{"go.sum", "tools/lint/go.sum", true},
		{"go.sum", "go.sum.txt", false},
		{"Cargo.lock", "crates/cargo.LOCK", true},
		{"*.pb.go", "api/v1/user.pb.go", true},
		{"*.pb.go", "api/v1/user.go", false},
		{"db/schema.sql", "db/schema.sql", true},
		{"db/schema.sql", "old/db/schema.sql", false},
		{"/README.md", "README.md", true},
		{"/README.md", "docs/README.md", false},
		{"generated/", "generated/a.ts", true},
		{"generated/", "web/generated/x/y.ts", true},
		{"generated/", "generated", false},
		{"web/generated/", "web/generated/x/y.ts", true},
		{"web/generated/", "generated/a.ts", false},
		{"docs/**/*.svg", "docs/a.svg", true},
		{"docs/**/*.svg", "docs/a/b/c.svg", true},
		{"docs/**/*.svg", "docs/a/b/c.png", false},
		{"a/**/b/**/c", "a/x/b/y/b/c", true},
		{"a/**/b/**/c", "a/x/c", false},
		{"go.sum !go.sum", "go.sum", false},
		{"*.lock !yarn.lock", "yarn.lock", false},
		{"*.lock !yarn.lock", "poetry.lock", true},
		{"!yarn.lock *.lock", "yarn.lock", true},
		{"caf\xc3\xa9.lock", "cafe\xcc\x81.lock", true},
		{"", "go.sum", false},
	}
	for _, tt := range tests {
		if got := MustParsePatterns(strings.Fields(tt.patterns)...).Match(MustParse(tt.path)); got != tt.want {
			t.Errorf("%q on %s = %v, want %v", tt.patterns, tt.path, got, tt.want)
		}
	}
}

func TestPatternsRejected(t *testing.T) {
	for _, s := range []string{"", "!", "/", "a//b", "../secrets", "a/./b", `src\gen`, "a[", "bad\x00", "x\xe2\x80\xaey", strings.Repeat("a", 201)} {
		if _, err := ParsePatterns("ok.txt", s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestManyDoubleStarsStayFast(t *testing.T) {
	p := MustParsePatterns(strings.Repeat("**/a/", 30) + "b")
	if p.Match(MustParse(strings.Repeat("a/", 400) + "c")) {
		t.Fatal("matched")
	}
}
