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
