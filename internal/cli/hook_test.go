package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mora/internal/api"
)

// otherSpelling returns another way to name dir: a symlink to it, or where
// Windows won't allow one, the /c/... form Git Bash uses.
func otherSpelling(t *testing.T, dir string) string {
	t.Helper()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err == nil {
		return link
	}
	if vol := filepath.VolumeName(dir); runtime.GOOS == "windows" && len(vol) == 2 {
		return "/" + strings.ToLower(vol[:1]) + filepath.ToSlash(dir[2:])
	}
	t.Skip("can't create a symlink here")
	return ""
}

func leasesOf(t *testing.T, p *person) []api.Lease {
	t.Helper()
	var st api.StatusResponse
	if err := json.Unmarshal([]byte(p.mustRun("status", "--json")), &st); err != nil {
		t.Fatal(err)
	}
	return st.Leases
}

func leaseOf(t *testing.T, p *person, path string) *api.Lease {
	t.Helper()
	for _, l := range leasesOf(t, p) {
		if l.Path == path {
			return &l
		}
	}
	return nil
}

// T-HOOK-01
func TestHookThatPanicsStillExitsZero(t *testing.T) {
	p := &person{t: t, name: "solo", root: t.TempDir(), home: t.TempDir()}
	var out, errOut syncBuffer
	env := p.env("", &out, &errOut)
	env.Stdin = nil // reading it panics, as a bug anywhere in the hook would

	code := Main(context.Background(), env, []string{"hook", "claude", "pre-edit"})
	if code != ExitOK || out.String() != "" {
		t.Fatalf("exit %d, stdout %q; an agent reads anything but a clean exit 0 as a block", code, out.String())
	}
	if !strings.Contains(errOut.String(), "internal error") || !strings.Contains(errOut.String(), "hook_cmd.go") {
		t.Fatalf("stderr = %q; want the failure and where it happened", errOut.String())
	}
}

// T-HOOK-02
func TestHookFindsTheSessionThroughAnotherSpellingOfTheClone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	bob.mustRun("join", link, "--agents", "none", "--name", "bob")
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")

	spelled := otherSpelling(t, bob.root)
	payload, _ := json.Marshal(map[string]any{
		"session_id": "sess-1", "cwd": spelled, "hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": spelled + "/src/a.go"},
	})
	code, out, errOut := bob.run(string(payload), "hook", "claude", "pre-edit")
	if code != ExitOK || !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("pre-edit through %s: exit %d, stdout %q, stderr %q; want alice's file denied", spelled, code, out, errOut)
	}
}

// T-HOOK-03
func TestStopHookSkipsTheSnapshotWhenGitCannotListFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	bob.mustRun("join", link, "--agents", "none", "--name", "bob")

	writeFile(t, bob.root, "src/b.go", "package src // bob's work in progress\n")
	post := strings.Replace(hookPayload(t, bob.root, "src/b.go"), "PreToolUse", "PostToolUse", 1)
	bob.run(post, "hook", "claude", "post-edit")
	if l := leaseOf(t, alice, "src/b.go"); l == nil || !l.Edited {
		t.Fatalf("lease after bob's edit = %+v, want it marked edited", l)
	}

	if err := os.WriteFile(filepath.Join(bob.root, ".git", "index"), []byte("not an index"), 0o644); err != nil {
		t.Fatal(err)
	}
	stop, _ := json.Marshal(map[string]any{"session_id": "sess-1", "cwd": bob.root, "hook_event_name": "Stop"})
	code, _, errOut := bob.run(string(stop), "hook", "claude", "stop")
	if code != ExitOK || !strings.Contains(errOut, "snapshot was skipped") {
		t.Fatalf("stop hook: exit %d, stderr %q; want it to say the snapshot was skipped", code, errOut)
	}
	if l := leaseOf(t, alice, "src/b.go"); l == nil || !l.Edited {
		t.Fatalf("lease after the failed snapshot = %+v; an empty file list must not read as a revert", l)
	}
}

// subagentPayload is a Claude Code tool-hook payload fired inside a subagent:
// the parent's session id, plus agent_id.
func subagentPayload(t *testing.T, root string, fields map[string]any) string {
	t.Helper()
	payload := map[string]any{"session_id": "sess-1", "cwd": root, "agent_id": "a7f3", "agent_type": "general-purpose"}
	for k, v := range fields {
		payload[k] = v
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestASubagentsEditIsDeniedWithoutAskingTheHub(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	url, calls := stubHub(t, api.HookResponse{})
	pointSessionAt(t, alice, url)
	edit := func(file string) map[string]any {
		return map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": file}}
	}
	own := worktree(t, alice, "agent-a7f3") // where one with isolation: worktree works
	for _, root := range []string{alice.root, own.root} {
		code, out, errOut := alice.run(subagentPayload(t, root, edit(filepath.Join(root, "src", "a.go"))), "hook", "claude", "pre-edit")
		if code != ExitOK || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "main conversation") {
			t.Fatalf("a subagent's edit in %s: exit %d, stdout %q, stderr %q; want it denied, saying who makes the change", root, code, out, errOut)
		}
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("hub calls = %v; a denied subagent edit must not claim the file for its parent", got)
	}

	// A subagent's scratch file outside the clone is none of mora's business.
	code, out, _ := alice.run(subagentPayload(t, alice.root, edit(filepath.Join(t.TempDir(), "notes.md"))), "hook", "claude", "pre-edit")
	if code != ExitOK || out != "" {
		t.Fatalf("a subagent writing outside the clone: exit %d, stdout %q; want no verdict", code, out)
	}

	code, out, _ = alice.run(hookPayload(t, alice.root, "src/a.go"), "hook", "claude", "pre-edit")
	if code != ExitOK || strings.Contains(out, "deny") {
		t.Fatalf("the main conversation's edit: exit %d, stdout %q; want it allowed", code, out)
	}
	if got := calls(); len(got) != 1 || got[0] != "/v1/hook/pre-edit" {
		t.Fatalf("hub calls = %v, want the main conversation's pre-edit", got)
	}

	solo := &person{t: t, name: "solo", root: t.TempDir(), home: t.TempDir()}
	code, out, errOut := solo.run(subagentPayload(t, solo.root, edit(filepath.Join(solo.root, "a.go"))), "hook", "claude", "pre-edit")
	if code != ExitOK || out != "" || errOut != "" {
		t.Fatalf("a subagent outside a session: exit %d, stdout %q, stderr %q; mora has no say there", code, out, errOut)
	}
}

func TestASubagentsShellEditIsReportedWithAWarning(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	shell := func(id string) map[string]any {
		return map[string]any{"tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]any{"command": "gofmt -w ."}}
	}

	alice.run(subagentPayload(t, alice.root, shell("tu-1")), "hook", "claude", "pre-shell")
	writeFile(t, alice.root, "src/a.go", "package src // rewritten by a subagent's command\n")
	code, out, errOut := alice.run(subagentPayload(t, alice.root, shell("tu-1")), "hook", "claude", "post-shell")
	if code != ExitOK || !strings.Contains(out, "src/a.go from inside a subagent") {
		t.Fatalf("post-shell in a subagent: exit %d, stdout %q, stderr %q; want the changed file called out", code, out, errOut)
	}
	if l := leaseOf(t, alice, "src/a.go"); l == nil || !l.Edited {
		t.Fatalf("lease = %+v; the file did change, so teammates must still be kept off it", l)
	}

	main, _ := json.Marshal(map[string]any{"session_id": "sess-1", "cwd": alice.root, "tool_name": "Bash", "tool_use_id": "tu-2"})
	alice.run(string(main), "hook", "claude", "pre-shell")
	writeFile(t, alice.root, "src/b.go", "package src // rewritten by the main conversation's command\n")
	if _, out, _ := alice.run(string(main), "hook", "claude", "post-shell"); strings.Contains(out, "subagent") {
		t.Fatalf("post-shell in the main conversation = %q; nothing to warn about", out)
	}
	if l := leaseOf(t, alice, "src/b.go"); l == nil {
		t.Fatal("the main conversation's shell edit wasn't claimed")
	}
}

func TestANewConversationDropsTheTaskAndAResumedOneKeepsIt(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	window := *alice
	window.agent = "claude:4100:1"
	start := func(session, source string) string {
		payload, _ := json.Marshal(map[string]any{"session_id": session, "cwd": alice.root, "hook_event_name": "SessionStart", "source": source})
		code, out, errOut := window.run(string(payload), "hook", "claude", "session-start")
		if code != ExitOK {
			t.Fatalf("session-start (%s): exit %d, %s", source, code, errOut)
		}
		return out
	}

	start("conv-1", "startup")
	window.mustRun("agent", "task", "bid validation")
	if out := start("conv-2", "resume"); !strings.Contains(out, "bid validation") {
		t.Fatalf("a resumed conversation's briefing = %s; want the task it was on", out)
	}
	if out := start("conv-3", "clear"); strings.Contains(out, "bid validation") || !strings.Contains(out, "start_task") {
		t.Fatalf("a new conversation's briefing = %s; want no task, and a prompt to name one", out)
	}
}
