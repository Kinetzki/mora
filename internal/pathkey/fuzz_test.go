package pathkey

import (
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/unicode/norm"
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
	for _, seed := range []string{"src/auth.ts", "a/../b", "C:/x", `a\b`, "/abs", "", "a//b", "Ünïcode/Fïle.go", "a\x00b", "e\xcc\x81.go", "e\xcd\x81.go"} {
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
		case !strings.ContainsFunc(p, func(r rune) bool { return r > unicode.MaxASCII }) && r.Key() != strings.ToLower(p):
			t.Fatalf("key %q is not the lowercase input", r.Key())
		case r.Key() != strings.ToLower(r.Key()), !norm.NFC.IsNormalString(r.Key()):
			t.Fatalf("key %q still tells spellings of one name apart", r.Key())
		case strings.HasPrefix(p, "/"), strings.Contains(p, `\`), strings.ContainsFunc(p, unicode.IsControl),
			strings.ContainsFunc(p, func(r rune) bool { return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }):
			t.Fatalf("accepted unsafe path %q", p)
		}
		for seg := range strings.SplitSeq(p, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("accepted path %q with segment %q", p, seg)
			}
		}
		if apart, err := Parse(norm.NFD.String(p)); err == nil && apart.Key() != r.Key() { // it can be too long
			t.Fatalf("key %q, but %q with its accents written apart", r.Key(), apart.Key())
		}
		again, err := Parse(r.Display())
		if err != nil || again != r {
			t.Fatalf("re-parsing %q gave %v, %v", p, again, err)
		}
	})
}
