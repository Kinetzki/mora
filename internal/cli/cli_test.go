package cli

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"vibe-team/internal/client"
)

func TestParseFlagsInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	intent := fs.String("intent", "", "")
	asJSON := fs.Bool("json", false, "")

	pos, err := parseFlags(fs, []string{"a.go", "--intent", "fix it", "b.go", "--json"})

	if err != nil || !slices.Equal(pos, []string{"a.go", "b.go"}) || *intent != "fix it" || !*asJSON {
		t.Fatalf("pos %v, intent %q, json %v, err %v", pos, *intent, *asJSON, err)
	}
	if _, err := parseFlags(fs, []string{"--nope"}); exitCode(err) != ExitUsage {
		t.Fatalf("unknown flag: %v", err)
	}
}

func TestExitCodes(t *testing.T) {
	tests := []struct {
		err  error
		want int
	}{
		{nil, ExitOK},
		{flag.ErrHelp, ExitOK},
		{usagef("x"), ExitUsage},
		{errDenied, ExitDenied},
		{fmt.Errorf("wrapped: %w", client.ErrUnreachable), ExitUnreachable},
		{client.ErrNoSession, ExitNotJoined},
		{&client.Error{Status: 410}, ExitNotJoined},
		{&client.Error{Status: 401}, ExitNotJoined},
		{&client.Error{Status: 403}, ExitError},
		{errors.New("boom"), ExitError},
	}
	for _, tt := range tests {
		if got := exitCode(tt.err); got != tt.want {
			t.Errorf("exitCode(%v) = %d, want %d", tt.err, got, tt.want)
		}
	}
}

func TestSafeSessionID(t *testing.T) {
	if got := safeSessionID("3f2a9c1e-77b0-4d4e"); got != "3f2a9c1e-77b0-4d4e" {
		t.Fatalf("valid id changed: %q", got)
	}
	for _, bad := range []string{"", "has space", "a/b", strings.Repeat("x", 200)} {
		got := safeSessionID(bad)
		if !strings.HasPrefix(got, "h-") || got != safeSessionID(bad) {
			t.Errorf("safeSessionID(%q) = %q, want a stable hash", bad, got)
		}
	}
}

func TestUsageAndUnknownCommand(t *testing.T) {
	p := &person{t: t, root: t.TempDir(), home: t.TempDir()}
	code, out, _ := p.run("", "help")
	if code != ExitOK || !strings.Contains(out, "init") || !strings.Contains(out, "unlock") {
		t.Fatalf("help: exit %d\n%s", code, out)
	}
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, "  ") {
			continue
		}
		if name := strings.Fields(line)[0]; slices.Contains([]string{"hook", "git", "agent", "claim", "release", "plan", "check"}, name) {
			t.Errorf("help lists %q; people's help shows setup, monitoring and management only", name)
		}
	}
	if code, out, _ := p.run("", "agent"); code != ExitOK || !strings.Contains(out, "claim") || !strings.Contains(out, "release") {
		t.Fatalf("vibe agent: exit %d\n%s", code, out)
	}
	if code, _, errOut := p.run("", "agent", "frob"); code != ExitUsage || !strings.Contains(errOut, "unknown agent command") {
		t.Fatalf("vibe agent frob: exit %d, %s", code, errOut)
	}
	if code, _, _ := p.run("", "claim", "a.go", "--intent", "x"); code != ExitUsage {
		t.Fatalf("top-level claim: exit %d, want it gone (usage error)", code)
	}
	if code, _, errOut := p.run("", "frobnicate"); code != ExitUsage || !strings.Contains(errOut, "unknown command") {
		t.Fatalf("unknown command: exit %d, %s", code, errOut)
	}
	if code, out, _ := p.run("", "version"); code != ExitOK || !strings.Contains(out, "protocol") {
		t.Fatalf("version: %d %s", code, out)
	}
	if code, out, _ := p.run("", "instructions"); code != ExitOK || !strings.Contains(out, "vibe agent claim") {
		t.Fatalf("instructions: %d %s", code, out)
	}
	if code, _, _ := p.run("", "status"); code != ExitError {
		t.Fatalf("status outside a repo: exit %d, want 1", code)
	}
}

func TestBundledClaudeCLI(t *testing.T) {
	home := t.TempDir()
	name := "claude"
	if runtime.GOOS == "windows" {
		name = "claude.exe"
	}
	place := func(editor, version string, age time.Duration) string {
		dir := filepath.Join(home, editor, "extensions", "anthropic.claude-code-"+version, "resources", "native-binary")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		os.Chtimes(p, when, when)
		return p
	}
	if got := bundledClaude(home); got != "" {
		t.Fatalf("found %q in an empty home", got)
	}
	place(".vscode", "2.1.200-win32-x64", 48*time.Hour)
	newest := place(".cursor", "2.1.306-win32-x64", time.Hour)

	if got := bundledClaude(home); got != newest {
		t.Fatalf("bundledClaude = %q, want the newest install %q", got, newest)
	}
	env := &Env{UserHome: home, LookPath: func(string) (string, error) { return "", errors.New("not found") }}
	if got := claudeCLI(env); got != newest {
		t.Fatalf("claudeCLI = %q, want the bundled CLI when none is on PATH", got)
	}
	if found := detectAgents(env); !slices.Contains(found, "claude") {
		t.Fatalf("detectAgents = %v; a Claude Code extension counts as having Claude", found)
	}
	env.LookPath = func(string) (string, error) { return "/usr/local/bin/claude", nil }
	if got := claudeCLI(env); got != "/usr/local/bin/claude" {
		t.Fatalf("claudeCLI = %q, want PATH to win", got)
	}
}

func TestMCPStdinDropsALeadingBOM(t *testing.T) {
	for in, want := range map[string]string{
		"\xef\xbb\xbf{\"id\":1}\n": "{\"id\":1}\n",
		"{\"id\":1}\n":             "{\"id\":1}\n",
		"\xef\xbb":                 "\xef\xbb", // a cut-off mark isn't one
		"":                         "",
	} {
		got, err := io.ReadAll(&stdinWithoutBOM{in: bufio.NewReader(strings.NewReader(in))})
		if err != nil || string(got) != want {
			t.Errorf("read %q = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestPushedChangesWarnsWhenStdinFails(t *testing.T) {
	var errOut bytes.Buffer
	env := &Env{Stdin: iotest.ErrReader(errors.New("pipe broke")), Stderr: &errOut}
	shas, paths := pushedChanges(env, nil)
	if len(shas)+len(paths) != 0 || !strings.Contains(errOut.String(), "pipe broke") {
		t.Fatalf("shas %v, paths %v, stderr %q; want nothing found and the read error reported", shas, paths, errOut.String())
	}
}

func TestLinePrompter(t *testing.T) {
	var out bytes.Buffer
	p := &linePrompter{in: bufio.NewReader(strings.NewReader("9\n2\n\n1,3\nbad\n\nAda\n")), out: &out}

	if i, err := p.Select("pick", []option{{Label: "a"}, {Label: "b"}}, 0); err != nil || i != 1 {
		t.Fatalf("Select = %d, %v (an invalid answer should re-ask)", i, err)
	}
	if i, _ := p.Select("pick", []option{{Label: "a"}, {Label: "b"}}, 1); i != 1 {
		t.Fatalf("Select default = %d", i)
	}
	sel, err := p.MultiSelect("agents", "", []option{{Label: "a"}, {Label: "b"}, {Label: "c"}}, []bool{false, true, false})
	if err != nil || !slices.Equal(sel, []bool{true, false, true}) {
		t.Fatalf("MultiSelect = %v, %v", sel, err)
	}
	sel, _ = p.MultiSelect("agents", "", []option{{Label: "a"}}, []bool{true})
	if !slices.Equal(sel, []bool{true}) {
		t.Fatalf("MultiSelect after a bad answer = %v, want the default", sel)
	}
	name, err := p.Text("name", "", func(s string) error {
		if s == "" {
			return errors.New("required")
		}
		return nil
	})
	if err != nil || name != "Ada" {
		t.Fatalf("Text = %q, %v", name, err)
	}
	if _, err := p.Text("more", "", nil); !errors.Is(err, errCanceled) {
		t.Fatalf("Text at EOF: %v, want canceled", err)
	}
}

// ttyHarness feeds a keystroke script to a ttyPrompter through a pipe in one
// write, the way a fast typist, a held key or a paste arrives.
func ttyHarness(t *testing.T, keys string) *ttyPrompter {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	go func() {
		w.Write([]byte(keys))
		w.Close()
	}()
	return &ttyPrompter{in: r, out: io.Discard, raw: func() (func(), error) { return func() {}, nil }}
}

func TestDecodeKey(t *testing.T) {
	tests := []struct {
		in   string
		key  key
		r    rune
		size int
	}{
		{"\x1b[A\x1b[B", keyUp, 0, 3},
		{"\x1bOB", keyDown, 0, 3},
		{"\x1b[1;5C", keyOther, 0, 6}, // Ctrl+Right is consumed whole
		{"\x1b", keyCancel, 0, 1},
		{"\x1bx", keyOther, 0, 2},
		{"\rx", keyEnter, 0, 1},
		{" ", keySpace, 0, 1},
		{"\x03", keyCancel, 0, 1},
		{"\x7f", keyBackspace, 0, 1},
		{"jk", keyRune, 'j', 1},
		{"é!", keyRune, 'é', 2},
		{"\x01", keyOther, 0, 1},
	}
	for _, tt := range tests {
		k, r, size := decodeKey([]byte(tt.in))
		if k != tt.key || r != tt.r || size != tt.size {
			t.Errorf("decodeKey(%q) = %v, %q, %d; want %v, %q, %d", tt.in, k, r, size, tt.key, tt.r, tt.size)
		}
	}
}

func TestTTYPrompter(t *testing.T) {
	t.Run("select with arrows and j/k", func(t *testing.T) {
		p := ttyHarness(t, "\x1b[B\x1b[B\x1b[Ajk\r")
		if i, err := p.Select("pick", []option{{Label: "a"}, {Label: "b"}, {Label: "c"}}, 0); err != nil || i != 1 {
			t.Fatalf("Select = %d, %v", i, err)
		}
	})
	t.Run("select with arrows", func(t *testing.T) {
		p := ttyHarness(t, "\x1b[B\x1b[B\x1b[A\r")
		if i, err := p.Select("pick", []option{{Label: "a"}, {Label: "b"}, {Label: "c"}}, 0); err != nil || i != 1 {
			t.Fatalf("Select = %d, %v", i, err)
		}
	})
	t.Run("multi-select with space", func(t *testing.T) {
		p := ttyHarness(t, " \x1b[B\x1b[B \r")
		sel, err := p.MultiSelect("agents", "", []option{{Label: "a"}, {Label: "b"}, {Label: "c"}}, []bool{false, true, false})
		if err != nil || !slices.Equal(sel, []bool{true, true, true}) {
			t.Fatalf("MultiSelect = %v, %v", sel, err)
		}
	})
	t.Run("text with backspace and default", func(t *testing.T) {
		p := ttyHarness(t, "Jackx\x7f\r")
		if s, err := p.Text("name", "def", nil); err != nil || s != "Jack" {
			t.Fatalf("Text = %q, %v; j and k must type in text fields", s, err)
		}
		p = ttyHarness(t, "\r")
		if s, _ := p.Text("name", "def", nil); s != "def" {
			t.Fatalf("Text default = %q", s)
		}
	})
	t.Run("ctrl-c cancels", func(t *testing.T) {
		p := ttyHarness(t, "\x03")
		if _, err := p.Select("pick", []option{{Label: "a"}}, 0); !errors.Is(err, errCanceled) {
			t.Fatalf("err = %v, want canceled", err)
		}
	})
}
