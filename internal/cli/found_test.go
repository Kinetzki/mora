package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// agentWindow is one agent session of a person: its hooks name the window they
// run in, as those of a real one do.
type agentWindow struct {
	*person
	session string
}

func window(t *testing.T, p *person, agent, session string) *agentWindow {
	t.Helper()
	w := *p
	w.agent = agent
	win := &agentWindow{&w, session}
	win.hook(t, "session-start", map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	return win
}

func (w *agentWindow) hook(t *testing.T, event string, fields map[string]any) string {
	t.Helper()
	payload := map[string]any{"session_id": w.session, "cwd": w.root}
	for k, v := range fields {
		payload[k] = v
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := w.run(string(b), "hook", "claude", event)
	if code != ExitOK || errOut != "" {
		t.Fatalf("%s in %s: exit %d, stderr %q", event, w.agent, code, errOut)
	}
	return out
}

// shell runs a command in the window during which during happens.
func (w *agentWindow) shell(t *testing.T, id string, during func()) string {
	t.Helper()
	tool := map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]any{"command": "make"}}
	w.hook(t, "pre-shell", tool)
	during()
	tool["hook_event_name"] = "PostToolUse"
	return w.hook(t, "post-shell", tool)
}

func (w *agentWindow) finish(t *testing.T) {
	t.Helper()
	w.hook(t, "stop", map[string]any{"hook_event_name": "Stop", "background_tasks": []any{}, "session_crons": []any{}})
}

func TestWorkIsCreditedToTheSessionThatDidIt(t *testing.T) {
	alice, bob := pair(t)
	one, two := window(t, bob, "claude:1:1", "sess-1"), window(t, bob, "claude:2:2", "sess-2")

	// Window 1 runs the tests while window 2's work changes files.
	out := one.shell(t, "tu-1", func() {
		writeFile(t, bob.root, "src/render.txt", "new\n")
		writeFile(t, bob.root, "src/__pycache__/tool.cpython-313.pyc", "bytecode")
	})
	if !strings.Contains(out, "can't tell which of your user's sessions changed them: src/render.txt. If your command did") {
		t.Fatalf("after the command: %q; want window 1 asked about the file, and not about the cache", out)
	}
	if l := leaseOf(t, alice, "src/render.txt"); l == nil || l.Instance != "" || !l.Parked {
		t.Fatalf("src/render.txt = %+v, want it protected under nobody's name", l)
	}
	if code, _, _ := alice.run("", "agent", "claim", "src/render.txt", "--intent", "x"); code != ExitDenied {
		t.Fatalf("a teammate claiming it: exit %d, want denied", code)
	}

	// Nobody else is at work any more, so what changes now is window 2's.
	one.finish(t)
	time.Sleep(20 * time.Millisecond) // a command starts when its snapshot was written, and Linux stamps files with a clock some ms behind
	two.shell(t, "tu-2", func() { writeFile(t, bob.root, "src/gen.go", "package src\n") })
	if l := leaseOf(t, alice, "src/gen.go"); l == nil || l.Instance != "claude 2" || l.Parked {
		t.Fatalf("src/gen.go = %+v, want it with window 2", l)
	}
	if out := bob.mustRun("status"); !strings.Contains(out, "bob (claude 2)") || strings.Contains(out, "pycache") {
		t.Fatalf("status:\n%s", out)
	}
}
