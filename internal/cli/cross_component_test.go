// What is skipped isn't built yet. Spec: docs/design/next-features.tests.md
package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCrossComponentSeams(t *testing.T) {
	t.Run("T-SEAM-01: the check job's command runs with a taken version → it fails with VersionCheck's message", func(t *testing.T) {
		// Given: the repository's tags
		// When: the check job's command runs with a taken version
		// Then: it fails with VersionCheck's message
		// Covers: R6
		t.Skip("pending: T-SEAM-01")
	})
	t.Run("T-SEAM-03: PostCommit posts a commit → the hub frees what CommitRule says", func(t *testing.T) {
		// Given: a real hub and clone
		// When: PostCommit posts a commit
		// Then: the hub frees what CommitRule says
		// Covers: R1, F10
		t.Skip("pending: T-SEAM-03")
	})
	t.Run("T-SEAM-04: the hub handles it → the state receives that agent and StatusKnown", func(t *testing.T) {
		// Given: a commit posted with an agent header
		// When: the hub handles it
		// Then: the state receives that agent and `StatusKnown`
		// Covers: R1, F2
		t.Skip("pending: T-SEAM-04")
	})
	t.Run("T-SEAM-06, T-SEAM-08: what a denial promises is what the installed hook does", func(t *testing.T) {
		t.Parallel()
		alice, bob := pair(t)
		alice.mustRun("install", "claude", "--claude-wake", "on")
		holder, denied, bobs := openWindow(alice, "claude:1:1", "a1"), openWindow(alice, "claude:2:2", "a2"), openWindow(bob, "claude:2:2", "b1")
		callText(t, connectMCPProxy(t, holder), "claim_scope", map[string]any{"paths": []string{"src/a.go"}, "intent": "rename Foo"})

		const starts, command = "mora starts this session again when they are free", "mora agent wait src/a.go"
		claim := map[string]any{"paths": []string{"src/a.go"}, "intent": "add Baz"}
		headless := *denied
		headless.vars = map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-cli"}
		for name, tt := range map[string]struct {
			who       *person
			session   string
			want, not string
		}{
			"a window in a clone that asked for it": {denied, "a2", starts, command},
			"claude -p in that clone":               {&headless, "a2", command, starts},
			"a clone that didn't":                   {bobs, "b1", command, starts},
		} {
			for how, got := range map[string]string{
				"claim_scope": callText(t, connectMCPProxy(t, tt.who), "claim_scope", claim), "its edit": tt.who.edit(tt.session, "src/a.go"),
			} {
				if !strings.Contains(got, tt.want) || strings.Contains(got, tt.not) {
					t.Errorf("%s, %s: %s", name, how, got)
				}
			}
		}

		var settings struct {
			Hooks map[string][]struct {
				Hooks []struct{ Command string }
			}
		}
		if err := json.Unmarshal([]byte(readFile(t, alice.root, ".claude/settings.local.json")), &settings); err != nil {
			t.Fatal(err)
		}
		var installed []<-chan waitResult
		for _, group := range settings.Hooks["Stop"] {
			for _, h := range group.Hooks {
				args := strings.Fields(h.Command)
				if len(args) < 2 || args[0] != "mora" {
					t.Fatalf("the hook runs %q", h.Command)
				}
				done, payload := make(chan waitResult, 1), turnEnd(t, denied)
				go func() {
					code, out, errOut := denied.run(payload, args[1:]...)
					done <- waitResult{code, out, errOut}
				}()
				installed = append(installed, done)
			}
		}
		if len(installed) != 2 {
			t.Fatalf("%d hooks run at the end of a turn, want 2", len(installed))
		}
		if r := waitFor(t, installed[0]); r.code != ExitOK {
			t.Fatalf("the hook for a finished turn: %+v", r)
		}
		time.Sleep(200 * time.Millisecond)
		callText(t, connectMCPProxy(t, holder), "release_scope", map[string]any{"paths": []string{"src/a.go"}, "summary": "Foo is Bar now"})
		if r := waitFor(t, installed[1]); r.code != 2 || r.out != "" || !strings.Contains(r.err, `- src/a.go, denied to you under a minute ago when you wanted: "add Baz"`) {
			t.Fatalf("the waiting hook: %+v", r)
		}
		if got := denied.edit("a2", "src/a.go"); strings.Contains(got, "deny") {
			t.Fatalf("the edit it was started for: %s", got)
		}
	})
	t.Run("T-SEAM-07: one person's hook never hears of another's files", func(t *testing.T) {
		t.Parallel()
		alice, bob := pair(t)
		openWindow(alice, "claude:1:1", "a1").edit("a1", "src/a.go")
		openWindow(alice, "claude:2:2", "a2").edit("a2", "src/a.go")
		bobs := openWindow(bob, "claude:2:2", "b1") // the same process number, on another machine
		if r := waitFor(t, startWake(t, bobs)); r != (waitResult{}) {
			t.Fatalf("bob's hook: %+v", r)
		}
	})
}
