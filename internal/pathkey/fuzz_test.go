package pathkey

import (
	"strings"
	"testing"
	"unicode"
)

func TestMustParsePanicsOnInvalidPath(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("MustParse accepted an absolute path")
		}
	}()
	MustParse("/etc/passwd")
}

// FuzzParse checks that every accepted path is safe to use as a lease key and
// round-trips, and that Parse never panics.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{"src/auth.ts", "a/../b", "C:/x", `a\b`, "/abs", "", "a//b", "Ünïcode/Fïle.go", "a\x00b"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		r, err := Parse(p)
		if err != nil {
			if !r.IsZero() {
				t.Fatalf("Parse(%q) failed but returned a non-zero Ref", p)
			}
			return
		}
		switch {
		case r.Display() != p:
			t.Fatalf("display %q != input %q", r.Display(), p)
		case r.Key() != strings.ToLower(p):
			t.Fatalf("key %q is not the lowercase input", r.Key())
		case strings.HasPrefix(p, "/"), strings.Contains(p, `\`), strings.ContainsFunc(p, unicode.IsControl),
			strings.ContainsFunc(p, func(r rune) bool { return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }):
			t.Fatalf("accepted unsafe path %q", p)
		}
		for seg := range strings.SplitSeq(p, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("accepted path %q with segment %q", p, seg)
			}
		}
		again, err := Parse(r.Display())
		if err != nil || again != r {
			t.Fatalf("re-parsing %q gave %v, %v", p, again, err)
		}
	})
}
