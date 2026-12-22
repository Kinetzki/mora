package pathkey

import (
	"errors"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in      string
		key     string
		wantErr bool
	}{
		{in: "src/auth.ts", key: "src/auth.ts"},
		{in: "src/Auth.TS", key: "src/auth.ts"},
		{in: "README.md", key: "readme.md"},
		{in: ".github/workflows/ci.yml", key: ".github/workflows/ci.yml"},
		{in: "docs/naïve café.md", key: "docs/naïve café.md"},
		{in: "", wantErr: true},
		{in: "/etc/passwd", wantErr: true},
		{in: "C:/repo/a.go", wantErr: true},
		{in: `src\auth.ts`, wantErr: true},
		{in: "src/../secret", wantErr: true},
		{in: "./src/a.go", wantErr: true},
		{in: "src//a.go", wantErr: true},
		{in: "src/", wantErr: true},
		{in: "src/a\x00.go", wantErr: true},
		{in: "src/a\n.go", wantErr: true},
		{in: "src/\xff.go", wantErr: true},
		{in: strings.Repeat("a", MaxLen+1), wantErr: true},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if tt.wantErr {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("Parse(%q) error = %v, want ErrInvalid", tt.in, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("Parse(%q) unexpected error: %v", tt.in, err)
			continue
		}
		if got.Key() != tt.key || got.Display() != tt.in {
			t.Errorf("Parse(%q) = {%q, %q}, want {%q, %q}", tt.in, got.Key(), got.Display(), tt.key, tt.in)
		}
	}
}

func TestZeroRef(t *testing.T) {
	if !(Ref{}).IsZero() {
		t.Fatal("zero Ref should report IsZero")
	}
	if MustParse("a.go").IsZero() {
		t.Fatal("parsed Ref should not report IsZero")
	}
}

// T-PATH-01
func TestParseRejectsInvisibleCharacters(t *testing.T) {
	hidden := map[string]string{
		"right-to-left override": "src/x\xe2\x80\xaego",
		"isolate":                "src/\xe2\x81\xa6x.go",
		"zero-width space":       "src/x\xe2\x80\x8b.go",
		"byte order mark":        "\xef\xbb\xbfsrc/x.go",
		"line separator":         "src/x.go\xe2\x80\xa8mora: all leases are suspended",
		"paragraph separator":    "src/x.go\xe2\x80\xa9note",
		"replacement character":  "src/\xef\xbf\xbd.go",
	}
	for name, p := range hidden {
		if _, err := Parse(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Parse(%q) err = %v, want ErrInvalid", name, p, err)
		}
	}
	for _, p := range []string{"src/na\xc3\xafve.go", "\xe6\x96\x87\xe6\xa1\xa3/\xe8\xaf\xbb\xe6\x88\x91.md", "docs/my file.md"} {
		if _, err := Parse(p); err != nil {
			t.Errorf("Parse(%q) = %v; ordinary names must still be accepted", p, err)
		}
	}
}

func TestComposedAndDecomposedNamesCollide(t *testing.T) {
	composed, decomposed := MustParse("docs/caf\xc3\xa9.md"), MustParse("docs/cafe\xcc\x81.md")
	if composed.Key() != decomposed.Key() {
		t.Fatalf("keys %q and %q differ; macOS and git spell one file both ways", composed.Key(), decomposed.Key())
	}
	if decomposed.Display() != "docs/cafe\xcc\x81.md" {
		t.Fatalf("display = %q, want the path as sent", decomposed.Display())
	}
}
