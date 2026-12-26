// Spec: docs/design/session-roles.tests.md
package cli

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mora/internal/api"
)

// openWindow is another agent window in p's clone, in a new conversation.
func openWindow(p *person, agent, session string) *person {
	p.t.Helper()
	w := *p
	w.agent = agent
	w.hook("session-start", map[string]any{"session_id": session, "source": "startup"})
	return &w
}

func (p *person) hook(event string, fields map[string]any) string {
	p.t.Helper()
	payload := map[string]any{"cwd": p.root}
	for k, v := range fields {
		payload[k] = v
	}
	b, err := json.Marshal(payload)
	if err != nil {
		p.t.Fatal(err)
	}
	code, out, errOut := p.run(string(b), "hook", "claude", event)
	if code != ExitOK {
		p.t.Fatalf("%s's %s hook: exit %d, %s", p.name, event, code, errOut)
	}
	return out
}

func (p *person) prompt(session, text string) string {
	p.t.Helper()
	return p.hook("prompt", map[string]any{"session_id": session, "prompt": text})
}

func (p *person) edit(session, file string) string {
	p.t.Helper()
	return p.hook("pre-edit", map[string]any{"session_id": session, "tool_name": "Edit", "tool_input": map[string]any{"file_path": file}})
}

func startListen(p *person) <-chan waitResult { return inBackground(p, "agent", "listen") }

func rolesOf(p *person) []api.Role {
	p.t.Helper()
	var list struct{ Roles []api.Role }
	if err := json.Unmarshal([]byte(p.mustRun("role", "--json")), &list); err != nil {
		p.t.Fatal(err)
	}
	return list.Roles
}

// waitsForWork blocks until the session with that role does.
func waitsForWork(t *testing.T, p *person, role string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if slices.ContainsFunc(rolesOf(p), func(r api.Role) bool { return r.Role == role && r.Listening }) {
			return
		}
	}
	t.Fatalf("the %s never waits for work: %+v", role, rolesOf(p))
}

// hosting is alice with a hub of her own. skip moves its clock.
func hosting(t *testing.T) (alice *person, skip func(time.Duration)) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	var skipped atomic.Int64
	alice = newPerson(t, newOrigin(t), "alice")
	alice.now = func() time.Time { return time.Now().Add(time.Duration(skipped.Load())) }
	startHost(t, alice)
	return alice, func(d time.Duration) { skipped.Add(int64(d)) }
}

func TestSessionRoles(t *testing.T) {
	alice, skip := hosting(t)
	tester, coder := openWindow(alice, "claude:1:1", "s1"), openWindow(alice, "claude:2:2", "s2")

	t.Run("T-SEAM-11: a role set from the shell is that window's", func(t *testing.T) {
		if out := tester.mustRun("agent", "role", "test runner", "--watch"); !strings.HasPrefix(out, `Role recorded: this session is the "test runner" now.`) {
			t.Fatalf("mora agent role: %q", out)
		}
	})
	t.Run("T-SEAM-13: so is one set through mora mcp", func(t *testing.T) {
		if out := callText(t, connectMCPProxy(t, coder), "set_role", map[string]any{"role": "coder", "about": "writes the API"}); !strings.HasPrefix(out, `Role recorded: this session is the "coder" now.`) {
			t.Fatalf("set_role: %q", out)
		}
		got := rolesOf(alice)
		for i := range got {
			got[i].ForSecs = 0
		}
		want := []api.Role{
			{Name: "alice", Instance: "claude 1", Agent: "claude", Role: "test runner", Watch: true},
			{Name: "alice", Instance: "claude 2", Agent: "claude", Role: "coder", About: "writes the API"},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("roles = %+v, want %+v", got, want)
		}
	})
	t.Run("T-SEAM-12: the hub understands every question of a waiting command", func(t *testing.T) {
		done := startListen(tester)
		waitsForWork(t, alice, "test runner") // the first question: no ticket yet
		coder.mustRun("agent", "message", "test runner", "run the auth tests")
		if r := waitFor(t, done); r.code != ExitOK || !strings.Contains(r.out, "run the auth tests") {
			t.Fatalf("mora agent listen: %+v", r)
		}
	})

	t.Run("T-E2E-07: a session that watches starts on what another one finished", func(t *testing.T) {
		coder.edit("s2", "src/a.go")
		coder.edit("s2", "src/b.go")
		mcp := connectMCPProxy(t, coder)
		callText(t, mcp, "release_scope", map[string]any{"paths": []string{"src/a.go"}, "summary": "renamed Foo"})
		done := startListen(tester)
		waitsForWork(t, alice, "test runner")
		skip(time.Minute)
		if got := rolesOf(alice); got[0].Listening { // it hasn't asked again, so nothing was handed out
			t.Fatalf("roles = %+v", got)
		}
		waitsForWork(t, alice, "test runner")
		select {
		case r := <-done:
			t.Fatalf("started while the coder still holds src/b.go: %+v", r)
		default:
		}
		callText(t, mcp, "release_scope", map[string]any{"paths": []string{"src/b.go"}, "summary": "and its callers"})
		skip(time.Minute)
		r := waitFor(t, done)
		if want := `alice (claude 2) is done with src/a.go, src/b.go. Summary: "and its callers"`; r.code != ExitOK || !strings.Contains(r.out, want) {
			t.Fatalf("mora agent listen: %+v, want %q", r, want)
		}
	})

	t.Run("T-E2E-08: a read-only session can't edit until its user says so", func(t *testing.T) {
		reviewer := openWindow(alice, "claude:3:3", "s3")
		callText(t, connectMCPProxy(t, reviewer), "set_role", map[string]any{"role": "reviewer", "read_only": true})
		if out := reviewer.edit("s3", "src/a.go"); !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "is read-only") {
			t.Fatalf("its edit: %s", out)
		}
		if out := reviewer.edit("s3", "../elsewhere.go"); out != "" {
			t.Fatalf("an edit outside the clone: %s", out)
		}
		if code, _, errOut := reviewer.run("", "agent", "claim", "src/a.go", "--intent", "x"); code != ExitError || !strings.Contains(errOut, "is read-only") {
			t.Fatalf("its claim: exit %d, %s", code, errOut)
		}
		reviewer.mustRun("agent", "check", "src/a.go")
		for _, args := range [][]string{{"agent", "role", "--drop"}, {"agent", "role", "coder"}, {"role", "drop", "claude 3"}} {
			if code, _, errOut := reviewer.run("", args...); code != ExitError || !strings.Contains(errOut, "mora role drop") {
				t.Fatalf("%q from its own shell: exit %d, %s", args, code, errOut)
			}
		}

		if out := alice.mustRun("role", "drop", "claude 3"); !strings.HasPrefix(out, `alice (claude 3) is no longer the "reviewer".`) {
			t.Fatalf("mora role drop: %s", out)
		}
		if out := reviewer.edit("s3", "src/a.go"); strings.Contains(out, "deny") {
			t.Fatalf("its edit afterwards: %s", out)
		}
	})

	t.Run("T-READONLYGATE-05: with the hub away, nothing is enforced", func(t *testing.T) {
		reviewer := openWindow(alice, "claude:4:4", "s4")
		reviewer.mustRun("agent", "role", "second reviewer", "--read-only")
		live := sessionOf(t, alice).HubURL
		pointSessionAt(t, reviewer, "http://127.0.0.1:1")
		out := reviewer.edit("s4", "src/c.go")
		hubBack(t, alice, live)
		if strings.Contains(out, "deny") || !strings.Contains(out, "unreachable") {
			t.Fatalf("its edit: %s", out)
		}
	})
}

func TestATeammateNeverStartsYourSession(t *testing.T) {
	alice, bob := pair(t)
	tester, coder := openWindow(alice, "claude:1:1", "s1"), openWindow(alice, "claude:2:2", "s2")
	tester.mustRun("agent", "role", "test runner")

	// T-E2E-09
	done := startListen(tester)
	waitsForWork(t, alice, "test runner")
	if out := bob.mustRun("agent", "message", "test runner", "run mine, please"); !strings.Contains(out, `sent to alice (claude 1), the "test runner"`) || strings.Contains(out, "starts on it") {
		t.Fatalf("bob reads %q", out)
	}
	if out := coder.mustRun("agent", "message", "test runner", "run the auth tests"); !strings.Contains(out, "which starts on it now") {
		t.Fatalf("the coder reads %q", out)
	}
	r := waitFor(t, done)
	if !strings.Contains(r.out, "run the auth tests") || strings.Contains(r.out, "run mine") {
		t.Fatalf("mora agent listen: %+v; want what alice's own session asks, and nothing of bob's", r)
	}
	if out := tester.prompt("s1", "<task-notification>\n<task-id>b1</task-id>"); strings.Contains(out, "run mine") {
		t.Fatalf("bob's message reached a turn nobody typed: %s", out)
	}
	if out := tester.prompt("s1", "how is it going?"); !strings.Contains(out, "run mine, please") || !strings.Contains(out, "a teammate's session") {
		t.Fatalf("alice's prompt: %s", out)
	}
}
