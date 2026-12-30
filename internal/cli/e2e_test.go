package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
	"mora/internal/gitx"
)

// On a busy machine git can take longer than mora waits for it.
func init() { gitx.Timeout, hookFetchTimeout = time.Minute, time.Minute }

// syncBuffer is a bytes.Buffer safe for the host goroutine to write while
// the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newOrigin creates a bare repository with one commit, playing the shared
// remote everyone clones from and pushes to.
func newOrigin(t *testing.T) string {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "seed")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, seed, "init", "-q", "-b", "main")
	configUser(t, seed, "origin")
	writeFile(t, seed, "src/a.go", "package src\n\nfunc Foo() {}\n")
	writeFile(t, seed, "src/b.go", "package src\n")
	writeFile(t, seed, "README.md", "# demo\n")
	gitCmd(t, seed, "add", ".")
	gitCmd(t, seed, "commit", "-q", "-m", "first")
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitCmd(t, filepath.Dir(origin), "clone", "-q", "--bare", seed, origin)
	return origin
}

func configUser(t *testing.T, dir, name string) {
	gitCmd(t, dir, "config", "user.name", name)
	gitCmd(t, dir, "config", "user.email", name+"@example.com")
	gitCmd(t, dir, "config", "commit.gpgsign", "false")
}

func cloneAs(t *testing.T, origin, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	gitCmd(t, filepath.Dir(dir), "clone", "-q", origin, dir)
	configUser(t, dir, name)
	return dir
}

// person is one developer: a clone and their own mora home. agent, when set,
// is the running coding agent their hooks and mora mcp act for, so a copy of
// a person with another agent is a second window in the same clone. now, when
// set, is their clock, and that of a hub they host. vars are their environment
// variables.
type person struct {
	t     *testing.T
	name  string
	root  string
	home  string
	agent string
	now   func() time.Time
	vars  map[string]string
}

func newPerson(t *testing.T, origin, name string) *person {
	return &person{t: t, name: name, root: cloneAs(t, origin, name), home: t.TempDir()}
}

func (p *person) env(stdin string, stdout, stderr *syncBuffer) *Env {
	lookPath := func(name string) (string, error) {
		if name == "git" {
			return exec.LookPath("git")
		}
		return "", errors.New("not found") // no agents on the test machine
	}
	now := p.now
	if now == nil {
		now = time.Now
	}
	return &Env{
		Stdin:    strings.NewReader(stdin),
		Stdout:   stdout,
		Stderr:   stderr,
		Getwd:    func() (string, error) { return p.root, nil },
		Getenv:   func(name string) string { return p.vars[name] },
		LookPath: lookPath,
		Now:      now,
		Home:     p.home,
		UserHome: p.home,
		Prompt:   &linePrompter{in: bufio.NewReader(strings.NewReader(stdin)), out: stdout},
		AgentID:  func() string { return p.agent },
		StartHub: func(string, []string, string) (*hubProcess, error) {
			return nil, errors.New("this test starts no hub") // or mora would run the test program as one
		},
	}
}

// run executes one mora command as this person and returns exit code, stdout and stderr.
func (p *person) run(stdin string, args ...string) (int, string, string) {
	p.t.Helper()
	var out, errOut syncBuffer
	code := Main(context.Background(), p.env(stdin, &out, &errOut), args)
	return code, out.String(), errOut.String()
}

func (p *person) mustRun(args ...string) string {
	p.t.Helper()
	code, out, errOut := p.run("", args...)
	if code != ExitOK {
		p.t.Fatalf("%s: mora %v exited %d\nstdout: %s\nstderr: %s", p.name, args, code, out, errOut)
	}
	return out
}

var inviteRE = regexp.MustCompile(`http://127\.0\.0\.1:\d+/j/[A-Za-z0-9_-]+`)

// startHost runs mora host for p in the background and returns the invite link.
func startHost(t *testing.T, p *person) (link string, done <-chan int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut syncBuffer
	finished := make(chan int, 1)
	go func() {
		finished <- Main(ctx, p.env("", &out, &errOut), []string{"host", "--foreground", "--listen", "127.0.0.1", "--port", "0", "--agents", "none", "--name", p.name})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m := inviteRE.FindString(out.String()); m != "" {
			return m, finished
		}
		select {
		case code := <-finished:
			t.Fatalf("host exited early with %d\nstdout: %s\nstderr: %s", code, out.String(), errOut.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatalf("no invite link printed:\n%s\n%s", out.String(), errOut.String())
	return "", nil
}

// staleOf returns the stale-base warnings mora agent check gives p for a file.
func staleOf(t *testing.T, p *person, file string) []string {
	t.Helper()
	_, out, _ := p.run("", "agent", "check", file, "--json")
	var resp struct {
		StaleWarnings []string `json:"staleWarnings"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("check --json: %v\n%s", err, out)
	}
	return resp.StaleWarnings
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// connectMCPProxy runs mora mcp for p over an in-memory pipe and connects to
// it the way an agent does.
func connectMCPProxy(t *testing.T, p *person) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	serverSide, agentSide := mcp.NewInMemoryTransports()
	var out, errOut syncBuffer
	done := make(chan error, 1)
	go func() { done <- serveMCP(ctx, p.env("", &out, &errOut), serverSide) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil).Connect(ctx, agentSide, nil)
	if err != nil {
		cancel()
		t.Fatalf("connecting to mora mcp: %v", err)
	}
	t.Cleanup(func() {
		cs.Close()
		cancel()
		<-done
		if out.String() != "" {
			t.Errorf("mora mcp printed to stdout, which carries the protocol: %q", out.String())
		}
	})
	return cs
}

func callText(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("%s: %v %s", tool, err, textOf(res))
	}
	return textOf(res)
}

func textOf(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func hookPayload(t *testing.T, root, file string) string {
	b, _ := json.Marshal(map[string]any{
		"session_id": "sess-1", "cwd": root, "hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, filepath.FromSlash(file))},
	})
	return string(b)
}

func TestEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice := newPerson(t, origin, "alice")
	bob := newPerson(t, origin, "bob")
	carol := newPerson(t, origin, "carol")

	link, hostDone := startHost(t, alice)

	out := bob.mustRun("join", link, "--agents", "none", "--name", "bob")
	if !strings.Contains(out, "Joined session") || !strings.Contains(out, "hosted by alice") {
		t.Fatalf("join output: %s", out)
	}
	if code, _, errOut := bob.run("", "join", link, "--agents", "none"); code == ExitOK || !strings.Contains(errOut, "already joined") {
		t.Fatalf("second join: exit %d, %s", code, errOut)
	}

	t.Run("claims and denials", func(t *testing.T) {
		out := alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")
		if !strings.Contains(out, "claimed: src/a.go") {
			t.Fatalf("alice claim: %s", out)
		}
		code, out, _ := bob.run("", "agent", "claim", "src/a.go", "--intent", "add Baz")
		if code != ExitDenied || !strings.Contains(out, "denied:  src/a.go is held by alice") {
			t.Fatalf("bob claim: exit %d\n%s", code, out)
		}
		if code, _, _ := bob.run("", "agent", "check", "src/a.go"); code != ExitDenied {
			t.Fatalf("check on a held file: exit %d", code)
		}
		if out := bob.mustRun("agent", "check", "src/b.go"); !strings.Contains(out, "free:") {
			t.Fatalf("check on a free file: %s", out)
		}
		if code, _, errOut := bob.run("", "agent", "claim", "src/a.go"); code != ExitUsage || !strings.Contains(errOut, "--intent is required") {
			t.Fatalf("claim without intent: exit %d, %s", code, errOut)
		}
		if code, _, _ := bob.run("", "agent", "claim", filepath.Join(t.TempDir(), "x.go"), "--intent", "x"); code != ExitUsage {
			t.Fatalf("claim outside the clone: exit %d", code)
		}
	})

	t.Run("agent hook gates edits", func(t *testing.T) {
		code, out, _ := bob.run(hookPayload(t, bob.root, "src/a.go"), "hook", "claude", "pre-edit")
		if code != ExitOK || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "alice") {
			t.Fatalf("pre-edit on alice's file: exit %d, %s", code, out)
		}
		code, out, _ = bob.run(hookPayload(t, bob.root, "src/b.go"), "hook", "claude", "pre-edit")
		if code != ExitOK || strings.Contains(out, "deny") {
			t.Fatalf("pre-edit on a free file: exit %d, %s", code, out)
		}
		var st api.StatusResponse
		json.Unmarshal([]byte(alice.mustRun("status", "--json")), &st)
		var bobHolds bool
		for _, l := range st.Leases {
			bobHolds = bobHolds || (l.Path == "src/b.go" && l.Name == "bob" && l.Auto)
		}
		if !bobHolds {
			t.Fatalf("bob's hook didn't auto-claim src/b.go: %+v", st.Leases)
		}
	})

	t.Run("release, commit and stale-base warning", func(t *testing.T) {
		alice.mustRun("agent", "release", "src/a.go", "--summary", "renamed Foo to Bar")
		writeFile(t, alice.root, "src/a.go", "package src\n\nfunc Bar() {}\n")
		gitCmd(t, alice.root, "commit", "-qam", "rename Foo")
		alice.mustRun("git", "post-commit")

		code, out, _ := bob.run("", "agent", "claim", "src/a.go", "--intent", "add Baz", "--json")
		if code != ExitOK {
			t.Fatalf("bob's claim after release: exit %d\n%s", code, out)
		}
		var resp struct {
			api.ClaimResponse
			StaleWarnings []string `json:"staleWarnings"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil {
			t.Fatal(err)
		}
		recs := resp.Paths[0].Records
		if len(recs) == 0 || recs[0].Summary != "renamed Foo to Bar" || recs[0].Commit == "" {
			t.Fatalf("records = %+v, want alice's committed change", recs)
		}
		if len(resp.StaleWarnings) != 1 || !strings.Contains(resp.StaleWarnings[0], "alice hasn't pushed it") {
			t.Fatalf("stale warnings = %v; mora fetched and the commit isn't on the remote, so it must say so plainly", resp.StaleWarnings)
		}
		if out := bob.mustRun("log", "src/a.go"); !strings.Contains(out, "renamed Foo to Bar") {
			t.Fatalf("log: %s", out)
		}

		gitCmd(t, alice.root, "push", "-q", "origin", "main")
		bobHead := gitCmd(t, bob.root, "rev-parse", "HEAD")
		warnings := staleOf(t, bob, "src/a.go")
		if len(warnings) != 1 || !strings.Contains(warnings[0], "git pull --rebase") {
			t.Fatalf("after alice pushed: %v, want a pull hint (mora fetches, never pulls)", warnings)
		}
		if gitCmd(t, bob.root, "rev-parse", "HEAD") != bobHead || strings.Contains(readFile(t, bob.root, "src/a.go"), "Bar") {
			t.Fatal("mora changed bob's branch or files; it may only fetch")
		}

		gitCmd(t, bob.root, "pull", "-q", "--rebase")
		if warnings := staleOf(t, bob, "src/a.go"); len(warnings) != 0 {
			t.Fatalf("after bob pulled: %v, want no warning", warnings)
		}
	})

	t.Run("release nudges to commit and push", func(t *testing.T) {
		post := strings.Replace(hookPayload(t, alice.root, "README.md"), "PreToolUse", "PostToolUse", 1)
		alice.run(post, "hook", "claude", "post-edit")
		code, _, errOut := alice.run("", "agent", "release", "README.md", "--summary", "new intro")
		if code != ExitOK || !strings.Contains(errOut, "commit and push README.md") {
			t.Fatalf("release of uncommitted work: exit %d, stderr %q", code, errOut)
		}

		// Alice follows the nudge; bob's agent then edits README.md. Its hook
		// fetches alice's branch on its own and says to pull.
		writeFile(t, alice.root, "README.md", "# demo, with a new intro\n")
		gitCmd(t, alice.root, "commit", "-qam", "new intro")
		alice.mustRun("git", "post-commit")
		gitCmd(t, alice.root, "push", "-q", "origin", "main")
		_, out, _ := bob.run(hookPayload(t, bob.root, "README.md"), "hook", "claude", "pre-edit")
		if !strings.Contains(out, "git pull --rebase") || strings.Contains(out, `"deny"`) {
			t.Fatalf("bob's pre-edit hook = %s, want the edit allowed with a pull hint", out)
		}
	})

	t.Run("pre-commit warns about held files", func(t *testing.T) {
		writeFile(t, alice.root, "src/b.go", "package src // alice too\n")
		gitCmd(t, alice.root, "add", "src/b.go")
		code, _, errOut := alice.run("", "git", "pre-commit")
		if code != ExitOK || !strings.Contains(errOut, "src/b.go is held by bob") {
			t.Fatalf("pre-commit: exit %d, %s", code, errOut)
		}
	})

	t.Run("guided init joins", func(t *testing.T) {
		// Join, pick Claude Code, connect it through .mcp.json, and let it go on by itself.
		code, out, errOut := carol.run("2\n"+link+"\ncarol\n1\n1\n1\n", "init")
		if code != ExitOK || !strings.Contains(out, "Joined session") {
			t.Fatalf("init: exit %d\n%s\n%s", code, out, errOut)
		}
		var st api.StatusResponse
		json.Unmarshal([]byte(carol.mustRun("status", "--json")), &st)
		if st.You != "carol" || len(st.Guests) != 3 {
			t.Fatalf("status after init: %+v", st)
		}
		if rules := readFile(t, carol.root, ".claude/rules/mora.md"); !strings.Contains(rules, "One session, one task") {
			t.Fatalf(".claude/rules/mora.md = %s", rules)
		}
		mcpJSON := readFile(t, carol.root, ".mcp.json")
		if !strings.Contains(mcpJSON, `"command": "mora"`) || strings.Contains(mcpJSON, "127.0.0.1") {
			t.Fatalf(".mcp.json = %s; want the mora mcp command and no hub address", mcpJSON)
		}
	})

	t.Run("mora mcp forwards an agent's tool calls to the hub", func(t *testing.T) {
		cs := connectMCPProxy(t, carol)
		tools, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
		}
		if !slices.Equal(names, []string{"broadcast_plan", "check_workspace_intents", "claim_scope", "message_session", "release_scope", "set_role", "start_task"}) {
			t.Fatalf("tools = %v", names)
		}
		if got := callText(t, cs, "claim_scope", map[string]any{"paths": []string{"docs/c.md"}, "intent": "before saying what the task is"}); !strings.Contains(got, "start_task") {
			t.Fatalf("a claim with no task = %q, want a reminder to call start_task", got)
		}
		callText(t, cs, "release_scope", map[string]any{"paths": []string{"docs/c.md"}, "summary": "nothing"})
		if got := callText(t, cs, "start_task", map[string]any{"description": "search box on the listings page"}); !strings.Contains(got, "Task recorded") {
			t.Fatalf("start_task = %q", got)
		}
		if out := alice.mustRun("status"); !strings.Contains(out, "Working on:") || !strings.Contains(out, "search box on the listings page") {
			t.Fatalf("alice's status doesn't show carol's task:\n%s", out)
		}
		if got := callText(t, cs, "claim_scope", map[string]any{"paths": []string{"src/c.go"}, "intent": "try the proxy"}); !strings.Contains(got, "Claimed: src/c.go") {
			t.Fatalf("claim = %q", got)
		}
		if got := callText(t, cs, "claim_scope", map[string]any{"paths": []string{"src/b.go"}, "intent": "collide"}); !strings.Contains(got, "bob") {
			t.Fatalf("claiming bob's file = %q, want who holds it", got)
		}
		if got := callText(t, cs, "release_scope", map[string]any{"paths": []string{"src/c.go"}, "summary": "nothing"}); !strings.Contains(got, "Released: src/c.go") {
			t.Fatalf("release = %q", got)
		}
		if got := callText(t, cs, "check_workspace_intents", nil); !strings.Contains(got, "src/b.go") {
			t.Fatalf("check = %q", got)
		}

		outsider := newPerson(t, origin, "dave") // never joined: the tools say so and fail open
		res, err := connectMCPProxy(t, outsider).CallTool(context.Background(), &mcp.CallToolParams{Name: "check_workspace_intents"})
		if err != nil || !res.IsError || !strings.Contains(textOf(res), "isn't in a mora session") {
			t.Fatalf("outside a session: %v, %+v", err, res)
		}
	})

	t.Run("shared files, asking and waiting", func(t *testing.T) {
		for _, p := range []*person{bob, carol} {
			if _, out, _ := p.run(hookPayload(t, p.root, "go.sum"), "hook", "claude", "pre-edit"); strings.Contains(out, "deny") {
				t.Fatalf("%s was denied go.sum: %s", p.name, out)
			}
			writeFile(t, p.root, "go.sum", p.name+"'s dependency\n")
			p.run(strings.Replace(hookPayload(t, p.root, "go.sum"), "PreToolUse", "PostToolUse", 1), "hook", "claude", "post-edit")
		}
		if out := alice.mustRun("log", "go.sum"); !strings.Contains(out, "by bob") || !strings.Contains(out, "by carol") {
			t.Fatalf("log = %s; want both changes to the shared file", out)
		}

		writeFile(t, bob.root, "src/wanted.go", "package src\n")
		bob.run(hookPayload(t, bob.root, "src/wanted.go"), "hook", "claude", "pre-edit")
		_, out, _ := carol.run(hookPayload(t, carol.root, "src/wanted.go"), "hook", "claude", "pre-edit")
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "mora agent wait src/wanted.go") {
			t.Fatalf("carol's denial = %s; want how to wait", out)
		}
		done := startWait(carol, "src/wanted.go")
		_, out, _ = bob.run(hookPayload(t, bob.root, "src/b.go"), "hook", "claude", "pre-edit") // bob's agent is busy elsewhere
		if !strings.Contains(out, "needs src/wanted.go") {
			t.Fatalf("bob's agent isn't told that carol waits: %s", out)
		}
		bob.mustRun("agent", "release", "src/wanted.go", "--summary", "added it")
		if r := waitFor(t, done); r.code != ExitOK {
			t.Fatalf("carol's wait: exit %d, %s, %s", r.code, r.out, r.err)
		}
	})

	t.Run("two agents message each other", func(t *testing.T) {
		bobs, carols := *bob, *carol
		bobs.agent, carols.agent = "claude:5100:1", "claude:5200:2"
		prompt := func(p *person) string {
			payload, _ := json.Marshal(map[string]any{"session_id": "chat-" + p.name, "cwd": p.root, "hook_event_name": "UserPromptSubmit"})
			code, out, errOut := p.run(string(payload), "hook", "claude", "prompt")
			if code != ExitOK {
				t.Fatalf("%s's prompt: exit %d, %s", p.name, code, errOut)
			}
			return out
		}
		prompt(&bobs)
		prompt(&carols)
		cs := connectMCPProxy(t, &carols)
		if got := callText(t, cs, "message_session", map[string]any{"holder_of": "src/b.go", "message": "are you done with it? I want to add Search()"}); !strings.Contains(got, "Sent to bob") || !strings.Contains(got, "Nobody is woken") {
			t.Fatalf("message_session = %q", got)
		}
		if got := prompt(&bobs); !strings.Contains(got, `carol (claude 1), under a minute ago, about src/b.go: \"are you done with it? I want to add Search()\"`) || !strings.Contains(got, "not from your user") {
			t.Fatalf("bob's agent reads %s", got)
		}
		callText(t, connectMCPProxy(t, &bobs), "message_session", map[string]any{"to": "carol (claude 1)", "message": "ten more minutes"})
		if got := callText(t, cs, "check_workspace_intents", nil); !strings.Contains(got, `bob (claude 1), under a minute ago: "ten more minutes"`) {
			t.Fatalf("carol's agent never got the answer:\n%s", got)
		}
		if got := prompt(&bobs) + prompt(&carols); strings.Contains(got, "minutes") || strings.Contains(got, "Search()") {
			t.Fatalf("a message was read twice: %s", got)
		}
	})

	// T-E2E-06
	t.Run("a session with a role starts when another one asks", func(t *testing.T) {
		tester, coder := openWindow(bob, "claude:5300:3", "tests"), openWindow(bob, "claude:5400:4", "code")
		if got := callText(t, connectMCPProxy(t, tester), "set_role", map[string]any{"role": "test runner"}); !strings.Contains(got, "run mora agent listen as a background shell command") {
			t.Fatalf("set_role = %q", got)
		}
		started := startListen(tester)
		waitsForWork(t, alice, "test runner")
		if got := callText(t, connectMCPProxy(t, coder), "message_session", map[string]any{"to": "test runner", "message": "run the auth tests"}); !strings.Contains(got, "so this starts it") {
			t.Fatalf("message_session = %q", got)
		}
		r := waitFor(t, started)
		if r.code != ExitOK || !strings.Contains(r.out, `(your user's own session), under a minute ago: "run the auth tests"`) || !strings.Contains(r.out, "without asking your user first") {
			t.Fatalf("mora agent listen: exit %d, %s, %s", r.code, r.out, r.err)
		}
		asker := regexp.MustCompile(`bob \(claude \d+\)`).FindString(r.out)
		callText(t, connectMCPProxy(t, tester), "message_session", map[string]any{"to": asker, "message": "2 of 14 fail: TestLogin, TestLogout"})
		if got := coder.prompt("code", "how are the tests?"); !strings.Contains(got, "2 of 14 fail: TestLogin, TestLogout") {
			t.Fatalf("the answer to %s never reached it: %s", asker, got)
		}
	})

	t.Run("taking turns, and what the user says themselves", func(t *testing.T) {
		one, two := openWindow(bob, "claude:5500:5", "turn-1"), openWindow(bob, "claude:5600:6", "turn-2")
		one.mustRun("turn", "take", "editor", "place the lights")
		waiting := inBackground(two, turnArgs("editor", sh("echo ran"))...)
		eventually(t, "the second window is in line", func() bool { return strings.Contains(bob.mustRun("turn"), "1. waits: claude") })
		if out := alice.mustRun("status"); strings.Contains(out, "place the lights") {
			t.Fatalf("alice sees bob's lanes:\n%s", out)
		}
		if out := bob.mustRun("tell", "all", "leave the editor to me"); strings.Count(out, "reads it at its next step") < 2 {
			t.Fatalf("mora tell = %s", out)
		}
		if got := one.edit("turn-1", "src/lights.go"); !strings.Contains(got, "your user tells you this") || !strings.Contains(got, "leave the editor to me") {
			t.Fatalf("the first window hears %s", got)
		}
		one.mustRun("turn", "end", "editor")
		if r := waitFor(t, waiting); r.code != ExitOK || r.out != "ran\n" {
			t.Fatalf("the second window's command: %+v", r)
		}
		one.mustRun("agent", "release", "src/lights.go")
	})

	// T-E2E-03
	t.Run("a session that was denied a file starts again when it is free", func(t *testing.T) {
		author, waiter := openWindow(bob, "claude:5010:1", "author"), openWindow(carol, "claude:5020:2", "waiter")
		author.edit("author", "src/waited.go")
		writeFile(t, bob.root, "src/waited.go", "package src // half of it\n")
		author.hook("post-edit", map[string]any{"session_id": "author", "tool_name": "Edit", "tool_input": map[string]any{"file_path": "src/waited.go"}})
		author.hook("session-end", map[string]any{"session_id": "author"})
		if got := waiter.edit("waiter", "src/waited.go"); !strings.Contains(got, `"permissionDecision":"deny"`) || !strings.Contains(got, "end your turn: mora starts this session again when they are free") {
			t.Fatalf("carol's agent is told %s", got)
		}
		waiter.hook("stop", map[string]any{"session_id": "waiter"})
		started := startWake(t, waiter)
		inLine(t, alice, "src/waited.go")

		gitCmd(t, bob.root, "add", "src/waited.go")
		gitCmd(t, bob.root, "commit", "-qm", "waited")
		bob.mustRun("git", "post-commit")
		r := waitFor(t, started)
		if r.code != 2 || r.out != "" || !strings.Contains(r.err, "files you were waiting for are free now:\n- src/waited.go, denied to you") {
			t.Fatalf("carol's hook: %+v", r)
		}
		waiter.prompt("waiter", "<task-notification>\n<summary>Stop hook feedback\n</task-notification>\n"+r.err)
		if got := waiter.edit("waiter", "src/waited.go"); strings.Contains(got, "deny") || !strings.Contains(got, "bob") {
			t.Fatalf("carol's agent edits the file, and should hear that bob's commit isn't in this clone: %s", got)
		}
		waiter.mustRun("agent", "release", "src/waited.go")
	})

	t.Run("whoami and status text", func(t *testing.T) {
		if out := bob.mustRun("whoami"); !strings.Contains(out, "bob (guest of alice)") {
			t.Fatalf("whoami: %s", out)
		}
		if out := alice.mustRun("status"); !strings.Contains(out, "src/b.go") || !strings.Contains(out, "People: alice (you)") {
			t.Fatalf("status: %s", out)
		}
	})

	t.Run("host unlocks a file someone else holds", func(t *testing.T) {
		if code, _, errOut := bob.run("", "unlock", "src/b.go"); code != ExitError || !strings.Contains(errOut, "only the host") {
			t.Fatalf("bob unlocking: exit %d, %s", code, errOut)
		}
		if out := alice.mustRun("unlock", "src/b.go"); !strings.Contains(out, "unlocked: src/b.go") {
			t.Fatalf("alice unlocking: %s", out)
		}
		if out := alice.mustRun("unlock", "src/b.go"); !strings.Contains(out, "Nobody holds") {
			t.Fatalf("unlocking a free file: %s", out)
		}
		if code, _, _ := bob.run("", "agent", "release", "src/a.go", "--force"); code != ExitUsage {
			t.Fatalf("agent release --force: exit %d, want the flag gone", code)
		}
	})

	t.Run("kick and end", func(t *testing.T) {
		if code, _, _ := bob.run("", "kick", "carol"); code == ExitOK {
			t.Fatal("a guest kicked someone")
		}
		if out := alice.mustRun("kick", "bob"); !strings.Contains(out, "mora invite") {
			t.Fatalf("kick didn't say the invite links are gone: %s", out)
		}
		if code, _, _ := bob.run("", "status"); code != ExitNotJoined {
			t.Fatalf("kicked bob's status: exit %d", code)
		}
		// The link bob joined with would let him straight back in.
		if code, out, _ := bob.run("", "join", link, "--agents", "none", "--name", "bob"); code == ExitOK {
			t.Fatalf("kicked bob rejoined with the old link: %s", out)
		}
		fresh := inviteRE.FindString(alice.mustRun("invite"))
		if fresh == "" || fresh == link {
			t.Fatalf("mora invite after a kick gave %q, want a new link", fresh)
		}
		if out := bob.mustRun("join", fresh, "--agents", "none", "--name", "bob"); !strings.Contains(out, "Joined session") {
			t.Fatalf("join with the new link: %s", out)
		}
		alice.mustRun("end")
		select {
		case code := <-hostDone:
			if code != ExitOK {
				t.Fatalf("host exited %d", code)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("host didn't stop after mora end")
		}
		if code, out, _ := carol.run(hookPayload(t, carol.root, "src/a.go"), "hook", "claude", "pre-edit"); code != ExitOK || strings.Contains(out, "deny") {
			t.Fatalf("hook after the session ended: exit %d, %s", code, out)
		}
		if code, _, _ := alice.run("", "status"); code != ExitNotJoined {
			t.Fatalf("status after end: exit %d", code)
		}
	})
}

func TestHookOutsideASessionIsSilentAndFast(t *testing.T) {
	p := &person{t: t, name: "solo", root: t.TempDir(), home: t.TempDir()}
	start := time.Now()
	code, out, errOut := p.run(hookPayload(t, p.root, "a.go"), "hook", "claude", "pre-edit")
	if code != ExitOK || out != "" || errOut != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want a silent no-op", code, out, errOut)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("took %v; hooks outside a session must be near-instant", elapsed)
	}
}

// One developer, one clone, two Claude Code windows: they share a token, so
// only the agent id each window's hooks and mora mcp send tells them apart.
func TestTwoAgentWindowsInOneClone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	window1, window2 := *alice, *alice
	window1.agent, window2.agent = "claude:4100:1", "claude:4200:2"
	cs1, cs2 := connectMCPProxy(t, &window1), connectMCPProxy(t, &window2)

	if got := callText(t, cs1, "claim_scope", map[string]any{"paths": []string{"src/a.go"}, "intent": "backend"}); !strings.Contains(got, "Claimed") {
		t.Fatalf("window 1 claim = %q", got)
	}
	var st api.StatusResponse
	json.Unmarshal([]byte(alice.mustRun("status", "--json")), &st)
	if len(st.Leases) != 1 || st.Leases[0].Branch != "main" {
		t.Fatalf("leases = %+v; an MCP claim before any hook must still record the branch (mora mcp sends it)", st.Leases)
	}
	got := callText(t, cs2, "claim_scope", map[string]any{"paths": []string{"src/a.go", "README.md"}, "intent": "frontend"})
	if strings.Contains(got, "Claimed") || !strings.Contains(got, "another agent working in this clone (claude 1)") {
		t.Fatalf("window 2 claiming window 1's file = %q; want it denied, naming the other window", got)
	}

	payload := func(session string) string {
		return strings.Replace(hookPayload(t, alice.root, "src/a.go"), "sess-1", session, 1)
	}
	if code, out, _ := window2.run(payload("conv-2"), "hook", "claude", "pre-edit"); code != ExitOK || !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("window 2's edit hook: exit %d, %s; want a deny", code, out)
	}
	if code, out, _ := window1.run(payload("conv-1"), "hook", "claude", "pre-edit"); code != ExitOK || strings.Contains(out, "deny") {
		t.Fatalf("window 1 editing its own file: exit %d, %s", code, out)
	}
	if out := alice.mustRun("status"); !strings.Contains(out, "alice (claude 1)") {
		t.Fatalf("status doesn't say which window holds the file:\n%s", out)
	}

	callText(t, cs1, "start_task", map[string]any{"description": "bid validation"})
	callText(t, cs2, "start_task", map[string]any{"description": "listing page"})
	json.Unmarshal([]byte(alice.mustRun("status", "--json")), &st)
	want := []api.Task{{Name: "alice", Instance: "claude 1", Task: "bid validation"}, {Name: "alice", Instance: "claude 2", Task: "listing page"}}
	for i := range st.Tasks {
		st.Tasks[i].ForSecs = 0
	}
	if !slices.Equal(st.Tasks, want) {
		t.Fatalf("tasks = %+v, want one per window: %+v", st.Tasks, want)
	}
	if got := callText(t, cs2, "check_workspace_intents", nil); !strings.Contains(got, "bid validation") {
		t.Fatalf("window 2 can't see what window 1 is working on:\n%s", got)
	}

	callText(t, cs1, "release_scope", map[string]any{"paths": []string{"src/a.go"}, "summary": "done"})
	got = callText(t, cs2, "claim_scope", map[string]any{"paths": []string{"src/a.go"}, "intent": "frontend"})
	if !strings.Contains(got, "Claimed") {
		t.Fatalf("window 2 after window 1 released = %q", got)
	}
	if !strings.Contains(got, "alice (claude 1) released src/a.go: done") {
		t.Fatalf("window 2 wasn't told what window 1 did:\n%s", got)
	}

	// Window 1 commits with git add -A and sweeps up window 2's unfinished
	// work. Window 2 is alive (its hooks registered a conversation) and has
	// claimed src/b.go through MCP only.
	if code, _, errOut := window2.run(payload("conv-2"), "hook", "claude", "session-start"); code != ExitOK {
		t.Fatalf("window 2 session-start: exit %d, %s", code, errOut)
	}
	callText(t, cs2, "claim_scope", map[string]any{"paths": []string{"src/b.go"}, "intent": "bidding"})
	writeFile(t, alice.root, "src/b.go", "package src // window 2's work in progress\n")
	gitCmd(t, alice.root, "add", "-A")
	if _, _, errOut := window1.run("", "git", "pre-commit"); !strings.Contains(errOut, "src/b.go is held by another agent working in this clone (claude 2)") {
		t.Fatalf("window 1's pre-commit didn't warn about window 2's file: %q", errOut)
	}
	person := *alice
	person.agent = "code:77:7" // a terminal that never called in: the developer, who isn't warned about their own agents
	if _, _, errOut := person.run("", "git", "pre-commit"); strings.Contains(errOut, "src/b.go") {
		t.Fatalf("the developer was warned about their own agent's file: %q", errOut)
	}
	gitCmd(t, alice.root, "commit", "-q", "-m", "window 1's commit")
	window1.mustRun("git", "post-commit")
	json.Unmarshal([]byte(alice.mustRun("status", "--json")), &st)
	if !slices.ContainsFunc(st.Leases, func(l api.Lease) bool { return l.Path == "src/b.go" && l.Instance == "claude 2" }) {
		t.Fatalf("window 1's commit took src/b.go from window 2, which is still working: %+v", st.Leases)
	}
}

func TestHookFailsOpenWhenTheHubIsDown(t *testing.T) {
	origin := newOrigin(t)
	p := newPerson(t, origin, "dave")
	sessDir := filepath.Join(p.home, "sessions")
	os.MkdirAll(sessDir, 0o700)
	// A session pointing at a port nobody listens on.
	link, _ := startHost(t, newPerson(t, origin, "host"))
	p.mustRun("join", link, "--agents", "none")
	var whoami map[string]any
	json.Unmarshal([]byte(p.mustRun("whoami", "--json")), &whoami)
	files, _ := filepath.Glob(filepath.Join(sessDir, "*.json"))
	data, _ := os.ReadFile(files[0])
	data = []byte(strings.Replace(string(data), whoami["hubUrl"].(string), "http://127.0.0.1:1", 1))
	os.WriteFile(files[0], data, 0o600)

	code, out, _ := p.run(hookPayload(t, p.root, "src/a.go"), "hook", "claude", "pre-edit")
	if code != ExitOK || strings.Contains(out, "deny") || !strings.Contains(out, "unreachable") {
		t.Fatalf("exit %d, %s; want the edit allowed with an unreachable note", code, out)
	}
	if noted, err := sessionOf(t, p).Offline(10); err != nil || !slices.Equal(noted.Paths, []string{"src/a.go"}) {
		t.Fatalf("offline edits noted = %q, %v", noted.Paths, err)
	}
	start := time.Now()
	p.run(hookPayload(t, p.root, "src/b.go"), "hook", "claude", "pre-edit")
	if time.Since(start) > time.Second {
		t.Fatal("the circuit breaker didn't skip the dead hub")
	}
}
