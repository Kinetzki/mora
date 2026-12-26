package cli

import (
	"strings"
	"testing"
	"time"
)

// Goes through the hooks an agent runs, in a real clone: what counts is what git
// says is changed when the turn ends, not what the agent claimed.
func TestAFinishedSessionLetsGoOfItsFiles(t *testing.T) {
	alice, skip := hosting(t)
	one, two := openWindow(alice, "claude:1:1", "s1"), openWindow(alice, "claude:2:2", "s2")
	stop := func(w *person, session string, commands ...string) {
		t.Helper()
		running := []map[string]any{}
		for _, c := range commands {
			running = append(running, map[string]any{"id": "b1", "type": "shell", "status": "running", "command": c})
		}
		w.hook("stop", map[string]any{"session_id": session, "background_tasks": running})
	}
	board := func(why string, has, lacks []string) {
		t.Helper()
		out := alice.mustRun("status")
		for _, s := range has {
			if !strings.Contains(out, s) {
				t.Fatalf("%s: the board lacks %q:\n%s", why, s, out)
			}
		}
		for _, s := range lacks {
			if strings.Contains(out, s) {
				t.Fatalf("%s: the board has %q:\n%s", why, s, out)
			}
		}
	}
	const left = "Uncommitted changes nobody is working on."

	one.prompt("s1", "rename Foo")
	callText(t, connectMCPProxy(t, one), "claim_scope", map[string]any{"paths": []string{"src/a.go", "src/b.go"}, "intent": "rename Foo"})
	writeFile(t, alice.root, "src/a.go", "package src\n\nfunc Bar() {}\n")
	stop(one, "s1", "go test ./...")
	skip(3 * time.Minute)
	board("while its tests still run", []string{"src/a.go", "src/b.go"}, []string{left})

	one.prompt("s1", "<task-notification>\n<task-id>b1</task-id>")
	stop(one, "s1", "mora agent listen")
	skip(2 * time.Minute)
	board("once it is finished", []string{left, "alice (claude 1)  main  4h00m left  src/a.go\n"}, []string{"src/b.go"})

	if out := two.edit("s2", "src/a.go"); strings.Contains(out, "deny") || !strings.Contains(out, "src/a.go has uncommitted changes that alice (claude 1) left in it") {
		t.Fatalf("the other window's edit: %s", out)
	}
	if out := one.prompt("s1", "and the callers"); !strings.Contains(out, "you no longer hold these files, and others may have changed them since: src/a.go, src/b.go.") {
		t.Fatalf("its next prompt: %s", out)
	}

	gitCmd(t, alice.root, "commit", "-qam", "rename Foo")
	two.mustRun("git", "post-commit")
	stop(two, "s2")
	skip(2 * time.Minute)
	board("once that is committed", []string{"Nobody holds any file."}, []string{left})
}
