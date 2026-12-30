package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/adapters"
	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

// worktree is p working in a linked git work tree inside their clone, on a branch
// of the same name: where Claude Code makes its worktrees, in a folder that git
// ignores, as its docs advise.
func worktree(t *testing.T, p *person, name string) *person {
	t.Helper()
	writeFile(t, p.root, ".git/info/exclude", "/.claude/worktrees/\n")
	w := *p
	w.root = filepath.Join(p.root, ".claude", "worktrees", name)
	gitCmd(t, p.root, "worktree", "add", "-q", "-b", name, w.root)
	return &w
}

// change is an agent's edit, with the hooks around it.
func (p *person) change(session, file, content string) {
	p.t.Helper()
	p.edit(session, file)
	writeFile(p.t, p.root, file, content)
	p.hook("post-edit", map[string]any{"session_id": session, "tool_name": "Edit", "tool_input": map[string]any{"file_path": file}})
}

func (p *person) finish(session string) {
	p.t.Helper()
	p.hook("stop", map[string]any{"session_id": session, "background_tasks": []any{}, "session_crons": []any{}})
}

func TestAnEditInAWorktreeIsOneOfTheSameFile(t *testing.T) {
	t.Parallel()
	for mode, onAlicesFile := range map[string]string{
		"deny": `"permissionDecision":"deny"`,
		"warn": "is now being edited on several branches: bob on feat, and alice on main; expect a merge conflict",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			origin := newOrigin(t)
			alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
			bob.mustRun("join", hostHere(t, withHubs(t, alice), "--cross-branch", mode), "--agents", "none", "--name", "bob")
			alice.mustRun("agent", "claim", "src/a.go", "src/b.go", "--intent", "rename Foo")
			feat := worktree(t, bob, "feat")
			if mode == "warn" {
				writeFile(t, bob.root, ".git/info/exclude", "") // whether git ignores the folder makes no difference
			}
			one := openWindow(feat, "claude:1:1", "b1")

			if got := one.edit("b1", "src/a.go"); !strings.Contains(got, onAlicesFile) {
				t.Errorf("an edit from inside the work tree: %q, want %q", got, onAlicesFile)
			}
			fromClone := *one
			fromClone.root = bob.root
			if got := fromClone.edit("b1", filepath.Join(feat.root, "src", "b.go")); !strings.Contains(got, onAlicesFile) {
				t.Errorf("one from the clone: %q, want %q", got, onAlicesFile)
			}

			if got := one.edit("b1", "README.md"); strings.Contains(got, "deny") {
				t.Fatalf("an edit of a free file: %q", got)
			}
			if l := leaseOf(t, alice, "README.md"); l == nil || l.Name != "bob" || l.Branch != "feat" {
				t.Fatalf("README.md = %+v, want it held by bob on feat", l)
			}
			want := map[string]int{"deny": ExitDenied, "warn": ExitOK}[mode]
			if code, out, _ := alice.run("", "agent", "claim", "README.md", "--intent", "docs"); code != want {
				t.Errorf("alice claims it on main: exit %d, want %d\n%s", code, want, out)
			}
			two := openWindow(bob, "claude:2:2", "b2")
			if got := two.edit("b2", "README.md"); !strings.Contains(got, `"permissionDecision":"deny"`) || !strings.Contains(got, "claude 1") {
				t.Errorf("bob's other session edits it in the clone: %q, want it denied", got)
			}
			for _, l := range leasesOf(t, alice) {
				if strings.Contains(l.Path, "worktrees") {
					t.Errorf("%s is leased under a path that nobody else has", l.Path)
				}
			}
		})
	}
}

// A file is held for its changes in one work tree. What happens in another says
// nothing about them.
func TestTheChangesInAWorktreeAreItsOwn(t *testing.T) {
	t.Parallel()
	alice, skip := hosting(t)
	feat := worktree(t, alice, "feat")
	inClone, inFeat := openWindow(alice, "claude:1:1", "a1"), openWindow(feat, "claude:2:2", "a2")
	check := func(when string, want ...string) {
		t.Helper()
		var got []string
		for _, l := range leasesOf(t, alice) {
			if !l.Parked || !l.Edited {
				t.Fatalf("%s: %+v, want it held for its changes", when, l)
			}
			got = append(got, l.Path+" on "+l.Branch)
		}
		if strings.Join(got, ", ") != strings.Join(want, ", ") {
			t.Fatalf("%s: blocked are %q, want %q", when, got, want)
		}
	}
	inFeat.change("a2", "src/a.go", "package src // feat\n")
	inClone.change("a1", "src/b.go", "package src // main\n")
	inFeat.finish("a2")
	inClone.finish("a1")
	skip(3 * time.Minute)
	inFeat.finish("a2") // now that no agent holds them any more
	inClone.finish("a1")
	check("after turns in both", "src/a.go on feat", "src/b.go on main")

	gitCmd(t, feat.root, "checkout", "-q", "src/a.go")
	inClone.finish("a1")
	check("undone in the work tree, seen from the clone", "src/b.go on main")
	gitCmd(t, alice.root, "checkout", "-q", "src/b.go")
	inFeat.finish("a2")
	check("undone in the clone, seen from the work tree")

	inFeat.change("a2", "src/a.go", "package src // feat, again\n")
	inFeat.finish("a2")
	skip(3 * time.Minute)
	writeFile(t, alice.root, "src/a.go", "package src // main has a change of its own\n")
	gitCmd(t, alice.root, "commit", "-qam", "on main")
	alice.mustRun("git", "post-commit")
	check("committed in the clone", "src/a.go on feat")
	gitCmd(t, feat.root, "commit", "-qam", "on feat")
	feat.mustRun("git", "post-commit")
	check("committed in the work tree")
	if log, sha := alice.mustRun("log", "src/a.go"), gitCmd(t, feat.root, "rev-parse", "HEAD")[:7]; !strings.Contains(log, sha) {
		t.Fatalf("the log doesn't name %s: %s", sha, log)
	}

	inFeat.change("a2", "src/a.go", "package src // feat, and never committed\n")
	inFeat.finish("a2")
	fix := worktree(t, alice, "fix")
	inFix := openWindow(fix, "claude:3:3", "a3")
	inFix.change("a3", "src/b.go", "package src // fix, and never committed\n")
	inFix.finish("a3")
	skip(3 * time.Minute)
	check("before the work trees are removed", "src/a.go on feat", "src/b.go on fix")
	gitCmd(t, alice.root, "worktree", "remove", "--force", feat.root)
	gitCmd(t, alice.root, "worktree", "remove", "--force", fix.root)
	inClone.finish("a1")
	check("removed with their changes")
}

func TestAShellCommandInAWorktreeIsReported(t *testing.T) {
	t.Parallel()
	alice, bob := pair(t)
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")
	feat := worktree(t, bob, "feat")
	one := window(t, feat, "claude:1:1", "b1")
	out := one.shell(t, "tu-1", func() {
		writeFile(t, feat.root, "src/a.go", "package src // generated\n")
		writeFile(t, feat.root, "src/gen.go", "package src\n")
	})
	if !strings.Contains(out, "CONFLICT") || !strings.Contains(out, "src/a.go is held by alice") {
		t.Errorf("a command that changed alice's file: %q", out)
	}
	if l := leaseOf(t, alice, "src/gen.go"); l == nil || l.Instance != "claude 1" || l.Branch != "feat" {
		t.Errorf("src/gen.go = %+v, want it held by bob's session on feat", l)
	}

	// Where the command leaves its shell isn't where it ran.
	shell := func(id, from, to string, during func()) string {
		t.Helper()
		tool := map[string]any{"cwd": from, "tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]any{"command": "make && cd"}}
		one.hook(t, "pre-shell", tool)
		during()
		tool["cwd"] = to
		return one.hook(t, "post-shell", tool)
	}
	writeFile(t, bob.root, "src/clone.go", "package src // modified before\n")
	writeFile(t, feat.root, "src/tree.go", "package src // modified before\n")
	shell("tu-2", feat.root, bob.root, func() { writeFile(t, feat.root, "src/moved.go", "package src\n") })
	if l := leaseOf(t, alice, "src/moved.go"); l == nil || l.Branch != "feat" {
		t.Errorf("src/moved.go = %+v, want it held on feat", l)
	}
	if out := shell("tu-3", feat.root, bob.root, func() { gitCmd(t, bob.root, "worktree", "remove", "--force", feat.root) }); out != "" {
		t.Errorf("a command that removed the work tree: %q", out)
	}
	for _, file := range []string{"src/clone.go", "src/tree.go"} {
		if l := leaseOf(t, alice, file); l != nil {
			t.Errorf("one of the commands is said to have changed %+v", l)
		}
	}
}

func TestEditsInAWorktreeWhileTheHubIsAway(t *testing.T) {
	t.Parallel()
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	bob.mustRun("join", link, "--agents", "none", "--name", "bob")
	feat := worktree(t, bob, "feat")
	live, away := sessionOf(t, bob).HubURL, "http://127.0.0.1:1"
	held := func(file, name string) {
		t.Helper()
		if l := leaseOf(t, alice, file); l == nil || l.Name != name || l.Branch != "feat" {
			t.Errorf("%s = %+v, want it held by %s on feat", file, l, name)
		}
	}

	pointSessionAt(t, bob, away)
	feat.edit("s1", "src/a.go")
	hubBack(t, bob, live)
	bob.prompt("s1", "go on") // the session went back to the clone
	held("src/a.go", "bob")

	pointSessionAt(t, bob, away)
	feat.edit("s1", "src/b.go")
	bob.mustRun("join", link, "--agents", "none", "--name", "bob2")
	held("src/b.go", "bob2")
}

func TestMCPCallsInAWorktree(t *testing.T) {
	t.Parallel()
	alice, bob := pair(t)
	feat := worktree(t, bob, "feat")
	clone, inFeat := sessionOf(t, bob).RepoRoot, filepath.Join(feat.root, "src", "a.go")
	alice.mustRun("agent", "claim", "src/b.go", "--intent", "rename Foo")
	for _, tt := range []struct{ name, opened, path, branch string }{
		{"in the clone", bob.root, "src/a.go", "main"},
		{"in the clone, with a whole path", bob.root, filepath.Join(clone, "src", "a.go"), "main"},
		{"in the clone, from the work tree", feat.root, filepath.Join(clone, "src", "a.go"), "main"},
		{"opened in it", feat.root, "src/a.go", "feat"},
		{"opened in it, with a whole path", feat.root, inFeat, "feat"},
		{"moved into it later", bob.root, inFeat, "feat"},
		{"a new file in it, in a new folder", feat.root, "pkg/new/x.go", "feat"},
	} {
		name, w := tt.name, *bob
		w.root, w.vars = t.TempDir(), map[string]string{"CLAUDE_PROJECT_DIR": tt.opened}
		cs := connectMCPProxy(t, &w)
		callText(t, cs, "claim_scope", map[string]any{"paths": []string{tt.path}, "intent": "add Baz"})
		file := "src/a.go"
		if strings.HasPrefix(tt.path, "pkg/") {
			file = tt.path
		}
		if l := leaseOf(t, alice, file); l == nil || l.Name != "bob" || l.Branch != tt.branch {
			t.Errorf("%s: %+v, want %s held on %s", name, l, file, tt.branch)
		}
		if got := callText(t, cs, "message_session", map[string]any{"holder_of": filepath.Join(feat.root, "src", "b.go"), "message": "are you done?"}); !strings.Contains(got, "alice") {
			t.Errorf("%s: a message to the holder of a file: %q", name, got)
		}
		alice.mustRun("agent", "inbox") // she can have only so many unread
		callText(t, cs, "release_scope", map[string]any{"paths": []string{tt.path}, "summary": "done"})
		if left := leasesOf(t, alice); len(left) != 1 {
			t.Errorf("%s: after the release %+v, want only alice's file", name, left)
		}
		folder := []string{filepath.Join(feat.root, "src") + string(filepath.Separator)}
		if res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "claim_scope", Arguments: map[string]any{"paths": folder, "intent": "x"}}); err != nil || !res.IsError {
			t.Errorf("%s: a claim of a folder: %v %s, want it refused", name, err, textOf(res))
		}
	}

	feat.mustRun("agent", "claim", "README.md", "--intent", "docs")
	req := api.ClaimRequest{Paths: []string{"src/c.go"}, Intent: "a call that names no branch is on the clone's"}
	if err := sessionOf(t, bob).Client(requestTimeout).Do(context.Background(), http.MethodPost, "/v1/claim", req, nil); err != nil {
		t.Fatal(err)
	}
	if l := leaseOf(t, alice, "src/c.go"); l == nil || l.Branch != "main" {
		t.Errorf("%+v, want the clone still on main after all that", l)
	}
}

func TestCommandsInAWorktree(t *testing.T) {
	t.Parallel()
	alice := hostless(t)
	hostHere(t, withHubs(t, alice))
	feat := worktree(t, alice, "feat")
	feat.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")
	if l := leaseOf(t, alice, "src/a.go"); l == nil || l.Branch != "feat" {
		t.Fatalf("src/a.go = %+v, want it held on feat", l)
	}
	if code, out, errOut := withHubs(t, feat)("", "restart"); code != ExitOK || !strings.Contains(out, "It goes on where it was") {
		t.Fatalf("mora restart: exit %d\n%s%s", code, out, errOut)
	}
	if l := leaseOf(t, alice, "src/a.go"); l == nil {
		t.Fatal("the clone's session didn't go on")
	}

	// Another repository inside the clone has files of the same names.
	nested := *alice
	nested.root = filepath.Join(alice.root, "vendored")
	writeFile(t, nested.root, "src/a.go", "package vendored\n")
	gitCmd(t, nested.root, "init", "-q")
	configUser(t, nested.root, "alice")
	gitCmd(t, nested.root, "add", ".")
	gitCmd(t, nested.root, "commit", "-qm", "vendored")
	nested.mustRun("agent", "claim", "src/a.go", "--intent", "patch it")
	if l := leaseOf(t, alice, "vendored/src/a.go"); l == nil || l.Branch != "main" {
		t.Fatalf("vendored/src/a.go = %+v, want it held as the clone's file", l)
	}
	before := alice.mustRun("log", "src/a.go")
	nested.mustRun("git", "post-commit")
	if log := alice.mustRun("log", "src/a.go"); log != before {
		t.Fatalf("a commit in another repository counts as one of the team's: %s", log)
	}

	feat.mustRun("end")
	eventually(t, "mora end in a work tree ends the clone's session", func() bool {
		_, err := client.Find(alice.home, alice.root)
		return errors.Is(err, client.ErrNoSession)
	})
}

func TestCallsFromAWorktreeNameIt(t *testing.T) {
	t.Parallel()
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	feat := worktree(t, alice, "feat")
	type call struct {
		path, tree, complete string
		body                 api.HookRequest
	}
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{path: r.URL.Path, tree: r.Header.Get(api.TreeHeader), complete: r.Header.Get(api.CompleteHeader)}
		_ = json.NewDecoder(r.Body).Decode(&c.body) // the other calls have bodies of their own
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, c)
		_, _ = io.WriteString(w, `{"granted":true}`)
	}))
	t.Cleanup(srv.Close)
	made := func() []call {
		mu.Lock()
		defer mu.Unlock()
		got := calls
		calls = nil
		return got
	}
	pointSessionAt(t, alice, srv.URL)

	for _, p := range []*person{alice, feat} {
		want := ""
		if p == feat {
			want = ".claude%2Fworktrees%2Ffeat"
		}
		p.edit("a1", "src/a.go")
		(&agentWindow{p, "a1"}).shell(t, "tu-1", func() { writeFile(t, p.root, "src/a.go", "package src // changed\n") })
		p.mustRun("agent", "claim", "src/b.go", "--intent", "x")
		p.mustRun("agent", "wait", "src/b.go")
		p.mustRun("git", "post-commit")
		p.finish("a1")
		var paths []string
		calls := made()
		for _, c := range calls {
			paths = append(paths, c.path)
			if c.tree != want {
				t.Errorf("%s is about %q, want %q", c.path, c.tree, want)
			}
		}
		if got, want := strings.Join(paths, " "), "/v1/hook/pre-edit /v1/hook/shell-diff /v1/claim /v1/wait /v1/git/commit /v1/hook/stop"; got != want {
			t.Fatalf("calls: %s, want %s", got, want)
		}
		// An older hub knows no work trees. Told that this list is complete, it
		// would free what is modified in the clone itself.
		last := calls[len(calls)-1]
		if strings.Join(last.body.Dirty, " ") != "src/a.go" || last.body.Complete != (p == alice) || (last.complete == "1") != (p == feat) {
			t.Errorf("the list of modified files from %q: %+v", want, last)
		}
	}
}

// A session finds an agent's configs in the work tree it is opened in. One made by
// hand has none, so mora wouldn't check what is edited there.
func TestAWorktreeMadeByHandIsWiredByItself(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	feat := worktree(t, alice, "feat")
	const missing = "'s hooks are in the clone but not in this work tree"
	doctor := func() string { _, out, _ := feat.run("", "doctor"); return out }
	if out := doctor(); strings.Contains(out, missing) || !strings.Contains(out, ".claude/worktrees/feat is a work tree of the clone") {
		t.Errorf("before anything is wired:\n%s", out)
	}
	alice.mustRun("install", "cursor")
	if out := doctor(); !strings.Contains(out, "cursor"+missing) || strings.Contains(out, "claude"+missing) {
		t.Errorf("wired in the clone only:\n%s", out)
	}
	feat.mustRun("install", "cursor")
	if out := doctor(); strings.Contains(out, missing) || !strings.Contains(out, "cursor hooks are configured in "+feat.root) {
		t.Errorf("wired in both:\n%s", out)
	}
	feat.mustRun("uninstall", "cursor")
	if in := func(p *person) bool { return wired(adapters.Cursor{}, wiringIn(alice.root, p.root)) }; in(feat) || !in(alice) {
		t.Error("uninstalling in the work tree has to take out that wiring, and leave the clone's")
	}
}

// On Windows each work tree has local settings of its own. Claude Code copies the
// clone's into the ones it makes, so one made by hand starts like the clone too.
// Elsewhere it reads the clone's settings in all of them.
func TestClaudeCodeInAWorktreeMadeByHand(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	feat := worktree(t, alice, "feat")
	doctor := func() string { _, out, _ := feat.run("", "doctor"); return out }
	wiring := wiringIn(alice.root, feat.root)
	const missing, noRules = "claude's hooks are in the clone but not in this work tree", "claude: the rules that tell its sessions to work through mora are missing here"
	alice.mustRun("install", "claude", "--claude-wake", "on")

	if runtime.GOOS != "windows" {
		if out := doctor(); !strings.Contains(out, "claude hooks are configured in "+alice.root) || !strings.Contains(out, noRules) {
			t.Errorf("wired in the clone only:\n%s", out)
		}
		feat.mustRun("install", "claude")
		if out := doctor(); strings.Contains(out, noRules) || !adapters.ClaudeWakes(wiring) {
			t.Errorf("after an install in the work tree:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(feat.root, ".claude", "settings.local.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the work tree got settings that Claude Code wouldn't look for there: %v", err)
		}
		return
	}

	if out := doctor(); !strings.Contains(out, missing) {
		t.Errorf("wired in the clone only:\n%s", out)
	}
	for _, args := range [][]string{{"--claude-wake", "off"}, nil} {
		feat.mustRun(append([]string{"install", "claude"}, args...)...)
		if wakes(feat) || !wakes(alice) {
			t.Errorf("install claude %v: sessions are started again: %v in the work tree, %v in the clone; want what was chosen for each", args, wakes(feat), wakes(alice))
		}
	}
	feat.mustRun("uninstall", "claude")
	alice.mustRun("install", "claude", "--claude-mcp", "local")
	feat.mustRun("install", "claude")
	if out := doctor(); strings.Contains(out, missing) || strings.Contains(out, noRules) {
		t.Errorf("wired in both:\n%s", out)
	}
	if mode := adapters.ClaudeMCPMode(wiring); mode != adapters.MCPLocal || !wakes(feat) {
		t.Errorf("the work tree reaches the hub through %q, and its sessions are started again: %v; want both as in the clone", mode, wakes(feat))
	}
}

// The hub names the work trees to look at, so git must not run just anywhere it says.
func TestOnlyAWorktreeOfTheCloneIsLookedAt(t *testing.T) {
	t.Parallel()
	bob := newPerson(t, newOrigin(t), "bob")
	repo, err := gitx.Open(bob.root)
	if err != nil {
		t.Fatal(err)
	}
	feat := worktree(t, bob, "feat")
	writeFile(t, feat.root, "src/a.go", "package src // changed\n")
	gitCmd(t, bob.root, "worktree", "add", "-q", "-b", "pages", filepath.Join(".git", "pages")) // as deploy scripts do
	other := filepath.Join(bob.root, "vendored")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, other, "init", "-q")
	writeFile(t, other, "x.go", "package x\n")
	for name, want := range map[string]struct {
		dirty  []string
		gone   bool
		failed bool
	}{
		"":                       {},
		".claude/worktrees/feat": {dirty: []string{"src/a.go"}},
		".git/pages":             {},
		".claude/worktrees/old":  {gone: true},
		"vendored":               {failed: true},
		"src":                    {gone: true},
		"../elsewhere":           {gone: true},
	} {
		at, left, err := changesIn(repo, name)
		if (err != nil) != want.failed || !want.failed && (!left.Complete || strings.Join(left.Dirty, " ") != strings.Join(want.dirty, " ")) || at.name != name {
			t.Errorf("%q: %+v of %q, %v; want %+v", name, left, at.name, err, want)
		}
	}
}

// On Windows each work tree has settings of its own. Elsewhere the clone's count in
// all of them.
func TestWhetherASessionIsStartedAgainIsUpToWhereItWasOpened(t *testing.T) {
	t.Parallel()
	bob := newPerson(t, newOrigin(t), "bob")
	repo, err := gitx.Open(bob.root)
	if err != nil {
		t.Fatal(err)
	}
	feat := worktree(t, bob, "feat")
	wire := func(root string, wakes bool) {
		t.Helper()
		ae := adapters.Env{RepoRoot: root, HubURL: "http://127.0.0.1:1", Token: "t", ClaudeMCP: adapters.MCPProject, ClaudeWake: adapters.WakeOff}
		if wakes {
			ae.ClaudeWake = adapters.WakeOn
		}
		if _, err := (adapters.Claude{}).Install(ae); err != nil {
			t.Fatal(err)
		}
	}
	for _, inClone := range []bool{false, true} {
		inTree := !inClone
		wire(bob.root, inClone)
		wire(feat.root, inTree)
		if runtime.GOOS != "windows" {
			inTree = inClone
		}
		for opened, want := range map[string]bool{"": inClone, bob.root: inClone, feat.root: inTree, filepath.Join(feat.root, "src"): inTree, t.TempDir(): inClone} {
			p := *bob
			p.vars = map[string]string{"CLAUDE_PROJECT_DIR": opened, "CLAUDE_CODE_ENTRYPOINT": "claude-vscode"}
			var out, errOut syncBuffer
			if got := p.env("", &out, &errOut).startedAgain(repo, "claude:1:1"); got != want {
				t.Errorf("the clone starts sessions again: %v; opened in %q: %v, want %v", inClone, opened, got, want)
			}
		}
	}
}
