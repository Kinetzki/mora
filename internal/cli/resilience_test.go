package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
)

// pair is alice hosting and bob joined, each in their own clone.
func pair(t *testing.T) (alice, bob *person) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob = newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	bob.mustRun("join", link, "--agents", "none", "--name", "bob")
	return alice, bob
}

func shellPayload(t *testing.T, root, event, id string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_id": "sess-1", "cwd": root, "hook_event_name": event, "tool_name": "Bash",
		"tool_use_id": id, "tool_input": map[string]any{"command": "make gen"}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Claude Code fires PostToolUseFailure, not PostToolUse, when a command exits
// non-zero. The command may have changed files all the same.
func TestAFailedShellCommandIsReported(t *testing.T) {
	alice, bob := pair(t)
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")

	bob.run(shellPayload(t, bob.root, "PreToolUse", "tu-1"), "hook", "claude", "pre-shell")
	writeFile(t, bob.root, "src/a.go", "package src // half-finished codegen\n")
	writeFile(t, bob.root, "src/new.go", "package src\n")
	code, out, errOut := bob.run(shellPayload(t, bob.root, "PostToolUseFailure", "tu-1"), "hook", "claude", "post-shell-failed")
	if code != ExitOK || !strings.Contains(out, "CONFLICT") || !strings.Contains(out, `"hookEventName":"PostToolUseFailure"`) {
		t.Fatalf("after a failed command: exit %d, stdout %q, stderr %q; want the conflict on alice's file", code, out, errOut)
	}
	if l := leaseOf(t, alice, "src/new.go"); l == nil || l.Name != "bob" {
		t.Fatalf("src/new.go = %+v; the failed command created it, so it should be bob's", l)
	}
}

// A file that was already modified before the command is still a change when
// the command modifies it again.
func TestAShellEditToAnAlreadyModifiedFileIsReported(t *testing.T) {
	alice, bob := pair(t)
	writeFile(t, bob.root, "src/a.go", "package src // bob's uncommitted work\n")
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")
	shell := func(id string, during func()) string {
		bob.run(shellPayload(t, bob.root, "PreToolUse", id), "hook", "claude", "pre-shell")
		during()
		_, out, _ := bob.run(shellPayload(t, bob.root, "PostToolUse", id), "hook", "claude", "post-shell")
		return out
	}

	// git stash, a checkout or a formatter with nothing to do rewrites files
	// without changing them.
	untouched := shell("tu-1", func() {
		later := time.Now().Add(time.Minute)
		if err := os.Chtimes(filepath.Join(bob.root, "src", "a.go"), later, later); err != nil {
			t.Fatal(err)
		}
	})
	if untouched != "" {
		t.Fatalf("a command that left the content alone reported %q", untouched)
	}
	changed := shell("tu-2", func() { writeFile(t, bob.root, "src/a.go", "package src // sed went over it\n") })
	if !strings.Contains(changed, "CONFLICT") {
		t.Fatalf("stdout = %q; bob's command changed a file alice holds", changed)
	}
}

// Snapshots of commands that never ended are cleared away, and one whose command
// still runs has to survive that.
func TestAShellCommandThatRanForLongIsReported(t *testing.T) {
	t.Parallel()
	alice, bob := pair(t)
	snapshots := func() []string {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(bob.home, "shell", "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	began := func(ago time.Duration) {
		t.Helper()
		for _, path := range snapshots() {
			if err := os.Chtimes(path, time.Now().Add(-ago), time.Now().Add(-ago)); err != nil {
				t.Fatal(err)
			}
		}
	}
	bob.run(shellPayload(t, bob.root, "PreToolUse", "never ends"), "hook", "claude", "pre-shell")
	began(25 * time.Hour)
	bob.run(shellPayload(t, bob.root, "PreToolUse", "long"), "hook", "claude", "pre-shell")
	if n := len(snapshots()); n != 1 {
		t.Fatalf("%d snapshots, want only that of the new command", n)
	}
	began(23 * time.Hour)
	bob.run(shellPayload(t, bob.root, "PreToolUse", "short"), "hook", "claude", "pre-shell")
	writeFile(t, bob.root, "src/b.go", "package src // generated\n")
	bob.run(shellPayload(t, bob.root, "PostToolUse", "long"), "hook", "claude", "post-shell")

	if l := leaseOf(t, alice, "src/b.go"); l == nil || l.Name != "bob" {
		t.Fatalf("src/b.go = %+v; a command of bob's that ran for 23 hours changed it", l)
	}
}

// git can fail once, as when the machine is busy starting up. mora mcp lives as
// long as its agent, so it has to get over that.
func TestMCPRecoversWhenGitFailedAsItStarted(t *testing.T) {
	t.Parallel()
	_, bob := pair(t)
	dotGit, away := filepath.Join(bob.root, ".git"), filepath.Join(bob.root, "git-away")
	if err := os.Rename(dotGit, away); err != nil {
		t.Fatal(err)
	}
	cs := connectMCPProxy(t, bob)
	board := func() *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "check_workspace_intents", Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := board(); !res.IsError || !strings.Contains(textOf(res), "isn't inside a git clone") {
		t.Fatalf("while there is no repository: %s", textOf(res))
	}
	if err := os.Rename(away, dotGit); err != nil {
		t.Fatal(err)
	}
	if res := board(); res.IsError {
		t.Fatalf("once git answers: %s", textOf(res))
	}
}

func TestOnlyAMissingRepositoryIsCalledOne(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	outside := t.TempDir()
	for name, tt := range map[string]struct {
		dir     string
		missing bool
	}{
		"outside any repository": {outside, true},
		"git can't run":          {filepath.Join(outside, "gone"), false},
	} {
		p := &person{t: t, name: "solo", root: tt.dir, home: t.TempDir()}
		code, _, errOut := p.run("", "status")
		if code != ExitError || strings.Contains(errOut, "run mora inside your clone") != tt.missing {
			t.Errorf("%s: mora status exits %d, %q", name, code, errOut)
		}
		if res, err := connectMCPProxy(t, p).CallTool(context.Background(), &mcp.CallToolParams{Name: "check_workspace_intents", Arguments: map[string]any{}}); err != nil || !res.IsError || strings.Contains(textOf(res), "isn't inside a git clone") != tt.missing {
			t.Errorf("%s: the MCP tool says %v, %s", name, err, textOf(res))
		}
	}
}

// hubBack sends p's hooks to url again, with the last failure long past.
func hubBack(t *testing.T, p *person, url string) {
	t.Helper()
	pointSessionAt(t, p, url)
	sess := sessionOf(t, p)
	sess.HubDownAt = time.Now().Add(-time.Hour)
	if err := sess.Save(); err != nil {
		t.Fatal(err)
	}
}

// Claude Code runs the hooks of parallel tool calls in parallel, so several
// edits made while the hub is down are recorded at the same moment.
func TestEveryOfflineEditIsClaimedOnceTheHubIsBack(t *testing.T) {
	alice, bob := pair(t)
	live := sessionOf(t, bob).HubURL
	pointSessionAt(t, bob, "http://127.0.0.1:1")
	files := []string{"src/p1.go", "src/p2.go", "src/p3.go", "src/p4.go", "src/p5.go"}
	var wg sync.WaitGroup
	for _, f := range files {
		wg.Go(func() { bob.run(hookPayload(t, bob.root, f), "hook", "claude", "pre-edit") })
	}
	wg.Wait()
	alice.mustRun("agent", "claim", "src/p3.go", "--intent", "meanwhile")

	hubBack(t, bob, live)
	prompt, _ := json.Marshal(map[string]any{"session_id": "sess-1", "cwd": bob.root, "hook_event_name": "UserPromptSubmit"})
	_, out, _ := bob.run(string(prompt), "hook", "claude", "prompt")
	if !strings.Contains(out, "CONFLICT") || !strings.Contains(out, "src/p3.go") {
		t.Errorf("stdout = %q; bob's agent edited a file alice claimed meanwhile, and must hear of it", out)
	}
	for _, f := range files {
		want := "bob"
		if f == "src/p3.go" {
			want = "alice"
		}
		if l := leaseOf(t, alice, f); l == nil || l.Name != want {
			t.Errorf("%s = %+v, want it held by %s", f, l, want)
		}
	}
}

func TestTheAgentHearsThatTheSessionEndedEvenIfStopFoundOutFirst(t *testing.T) {
	_, bob := pair(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGone)
		json.NewEncoder(w).Encode(api.ErrorBody{Error: api.ErrorDetail{Code: api.ErrorCodeUnauthorized, Message: "the host ended this session"}})
	}))
	t.Cleanup(srv.Close)
	pointSessionAt(t, bob, srv.URL)
	event := func(name, event string) string {
		payload, _ := json.Marshal(map[string]any{"session_id": "sess-1", "cwd": bob.root, "hook_event_name": name})
		_, out, _ := bob.run(string(payload), "hook", "claude", event)
		return out
	}

	event("Stop", "stop") // its output never reaches the agent
	if out := event("UserPromptSubmit", "prompt"); !strings.Contains(out, "session has ended") {
		t.Fatalf("next prompt = %q; nobody was told that edits are no longer coordinated", out)
	}
	if out := event("UserPromptSubmit", "prompt"); out != "" {
		t.Fatalf("said again on every prompt: %q", out)
	}
}

// Closing a window and resuming its conversation starts a new process with
// the same session id (captured from Claude Code 2.1.354).
func TestAResumedConversationKeepsItsFilesAndTask(t *testing.T) {
	alice, _ := pair(t)
	before, after := *alice, *alice
	before.agent, after.agent = "claude:4100:1", "claude:5200:9"
	start := func(p *person, source string) string {
		payload, _ := json.Marshal(map[string]any{"session_id": "sess-1", "cwd": p.root, "hook_event_name": "SessionStart", "source": source})
		_, out, _ := p.run(string(payload), "hook", "claude", "session-start")
		return out
	}
	start(&before, "startup")
	before.mustRun("agent", "task", "bid validation")
	before.run(hookPayload(t, alice.root, "src/a.go"), "hook", "claude", "pre-edit")

	if out := start(&after, "resume"); !strings.Contains(out, "bid validation") {
		t.Errorf("briefing after resuming = %s; want the task it was on", out)
	}
	if _, out, _ := after.run(hookPayload(t, alice.root, "src/a.go"), "hook", "claude", "pre-edit"); strings.Contains(out, "deny") {
		t.Fatalf("the resumed conversation is locked out of its own file: %s", out)
	}
	var st api.StatusResponse
	json.Unmarshal([]byte(alice.mustRun("status", "--json")), &st)
	if len(st.Tasks) != 1 {
		t.Fatalf("tasks = %+v, want the one task, not a ghost of the closed window", st.Tasks)
	}
}

func TestHostingProtectsTheHostsWorkInProgress(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	writeFile(t, alice.root, "src/a.go", "package src // alice was in the middle of this\n")
	startHost(t, alice)

	if l := leaseOf(t, alice, "src/a.go"); l == nil || !l.Edited {
		t.Fatalf("src/a.go = %+v; a guest's modified files are claimed on joining, the host's should be too", l)
	}
}

// git status lists a repository inside the clone as "vendored/", which is no
// file and can't be leased.
func TestJoiningWithARepositoryInsideTheCloneStillClaimsTheRest(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	writeFile(t, bob.root, "src/a.go", "package src // bob's work\n")
	writeFile(t, bob.root, "vendored/x.go", "package x\n")
	gitCmd(t, filepath.Join(bob.root, "vendored"), "init", "-q")
	configUser(t, filepath.Join(bob.root, "vendored"), "bob")
	gitCmd(t, filepath.Join(bob.root, "vendored"), "add", ".")
	gitCmd(t, filepath.Join(bob.root, "vendored"), "commit", "-q", "-m", "x")

	_, out, errOut := bob.run("", "join", link, "--agents", "none", "--name", "bob")
	if l := leaseOf(t, alice, "src/a.go"); l == nil || l.Name != "bob" {
		t.Fatalf("src/a.go = %+v; one odd entry kept all of bob's files unclaimed\nstdout: %s\nstderr: %s", l, out, errOut)
	}
}

func TestCommittingARenameOfATeammatesFileWarns(t *testing.T) {
	alice, bob := pair(t)
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")
	gitCmd(t, bob.root, "mv", "src/a.go", "src/moved.go")
	if _, _, errOut := bob.run("", "git", "pre-commit"); !strings.Contains(errOut, "src/a.go is held by alice") {
		t.Fatalf("pre-commit stderr = %q; the rename takes src/a.go away from alice", errOut)
	}
}

func TestNoRehydrateLeavesModifiedFilesUnclaimed(t *testing.T) {
	alice, bob := pair(t)
	bob.mustRun("leave")
	writeFile(t, bob.root, "src/a.go", "package src // bob's experiment\n")
	link := inviteRE.FindString(alice.mustRun("invite"))
	bob.mustRun("join", link, "--agents", "none", "--name", "bob", "--no-rehydrate")
	if l := leaseOf(t, alice, "src/a.go"); l != nil {
		t.Fatalf("src/a.go = %+v; bob asked for his modified files to be left alone", l)
	}
}

// Whichever window's hook runs first once the hub is back reports what every
// window edited meanwhile. It must not end up holding the others' files.
func TestOfflineEditsStayWithTheWindowThatMadeThem(t *testing.T) {
	alice, _ := pair(t)
	window1, window2 := *alice, *alice
	window1.agent, window2.agent = "claude:4100:1", "claude:4200:2"
	live := sessionOf(t, alice).HubURL
	pointSessionAt(t, alice, "http://127.0.0.1:1")
	window1.run(hookPayload(t, alice.root, "src/a.go"), "hook", "claude", "pre-edit")

	hubBack(t, alice, live)
	other := strings.Replace(hookPayload(t, alice.root, "src/b.go"), "sess-1", "sess-2", 1)
	window2.run(other, "hook", "claude", "pre-edit")
	if l := leaseOf(t, alice, "src/a.go"); l == nil || l.Instance != "" {
		t.Fatalf("src/a.go = %+v, want it held for the developer until an agent works on it", l)
	}
	if _, out, _ := window1.run(hookPayload(t, alice.root, "src/a.go"), "hook", "claude", "pre-edit"); strings.Contains(out, "deny") {
		t.Fatalf("window 1 is locked out of the file it edited while the hub was down: %s", out)
	}
}

func TestDoctorPointsOutWhatAnOlderVersionWrote(t *testing.T) {
	alice, _ := pair(t)
	alice.mustRun("install", "claude")
	doctor := func() string {
		_, out, _ := alice.run("", "doctor")
		return out
	}
	const oldHooks, oldRules = "differ from the ones", "another version wrote them"
	if out := doctor(); strings.Contains(out, oldHooks) || strings.Contains(out, oldRules) {
		t.Fatalf("what was just installed is called outdated:\n%s", out)
	}
	rules := filepath.Join(alice.root, ".claude", "rules", "mora.md")
	if err := os.WriteFile(rules, []byte("<!-- managed by mora -->\n\n# One session, one task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := doctor(); !strings.Contains(out, oldRules+": run mora install claude") || strings.Contains(out, oldHooks) {
		t.Fatalf("doctor doesn't say the rules are old:\n%s", out)
	}
	alice.mustRun("install", "claude")
	settings := filepath.Join(alice.root, ".claude", "settings.local.json")
	old := strings.Replace(readFile(t, alice.root, ".claude/settings.local.json"), "PostToolUseFailure", "SomethingElse", 1)
	if err := os.WriteFile(settings, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := doctor(); !strings.Contains(out, oldHooks) || strings.Contains(out, oldRules) {
		t.Fatalf("doctor doesn't say the wiring lacks a hook:\n%s", out)
	}
}
