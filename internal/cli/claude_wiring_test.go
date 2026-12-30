// Spec: docs/design/next-features.tests.md
package cli

import (
	"strings"
	"testing"

	"mora/internal/adapters"
)

func wakes(p *person) bool { return adapters.ClaudeWakes(adapters.Env{RepoRoot: p.root}) }

func TestClaudeWiring(t *testing.T) {
	const question = "Once the file is free, should it"

	t.Run("T-WIRING-03: mora init asks whether a waiting session goes on by itself", func(t *testing.T) {
		t.Parallel()
		origin := newOrigin(t)
		alice := newPerson(t, origin, "alice")
		run := withHubs(t, alice)
		code, out, errOut := run("1\nalice\n1\n1\n\n1\n2\n", "init") // host, name, Claude Code, .mcp.json, the default, wait, just me
		if code != ExitOK || !strings.Contains(out, question) || !wakes(alice) {
			t.Fatalf("hosting: exit %d, wakes: %v\n%s\n%s", code, wakes(alice), out, errOut)
		}
		link := inviteRE.FindString(out)
		for name, tt := range map[string]struct {
			answers string
			asked   bool
			want    bool
		}{
			"bob":   {"1\n1\n2\n", true, false}, // Claude Code, .mcp.json, wait for me
			"carol": {"1\n1\n\n", true, true},
			"dave":  {"none\n", false, false},
		} {
			p := newPerson(t, origin, name)
			code, out, errOut := p.run("2\n"+link+"\n"+name+"\n"+tt.answers, "init")
			if code != ExitOK || strings.Contains(out, question) != tt.asked || wakes(p) != tt.want {
				t.Errorf("%s joins: exit %d, wakes: %v, want %v\n%s\n%s", name, code, wakes(p), tt.want, out, errOut)
			}
		}

		// The clone keeps the choice, whoever writes its hooks again.
		alice.mustRun("install", "claude", "--claude-wake", "off")
		if code, out, errOut := run("", "restart"); code != ExitOK || wakes(alice) {
			t.Fatalf("mora restart: exit %d, wakes: %v\n%s\n%s", code, wakes(alice), out, errOut)
		}
	})

	t.Run("T-WIRING-04: mora doctor says which it is, and a wrong choice is refused", func(t *testing.T) {
		t.Parallel()
		alice, bob := pair(t)
		const on, off = "[ok  ] claude: a session that waits for a file starts again by itself", "To have it start again by itself: mora install claude --claude-wake on"
		doctor := func() string { _, out, _ := alice.run("", "doctor"); return out }
		alice.mustRun("install", "claude")
		if out := doctor(); !strings.Contains(out, off) || strings.Contains(out, on) {
			t.Errorf("off:\n%s", out)
		}
		alice.mustRun("install", "claude", "--claude-wake", "on")
		if out := doctor(); !strings.Contains(out, on) || strings.Contains(out, off) || strings.Contains(out, "those hooks differ") {
			t.Errorf("on:\n%s", out)
		}
		bob.mustRun("leave")
		for _, args := range [][]string{{"install", "claude"}, {"host"}, {"join", "http://127.0.0.1:1/j/code"}} {
			if code, _, errOut := bob.run("", append(args, "--claude-wake", "maybe")...); code != ExitUsage || !strings.Contains(errOut, "--claude-wake must be on or off") {
				t.Errorf("mora %s --claude-wake maybe: exit %d, %s", args[0], code, errOut)
			}
		}
	})
}
