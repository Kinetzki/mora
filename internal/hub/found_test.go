package hub

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
	moraclient "mora/internal/client"
	"mora/internal/state"
)

// shell reports what changed while a command of the window's shell ran for that
// long, the way mora hook does.
func (c *client) shell(session string, ran time.Duration, paths ...string) string {
	c.th.t.Helper()
	real := moraclient.New(c.th.srv.URL, c.token, 5*time.Second)
	real.Agent, real.Ran = c.agent, ran
	var resp api.HookResponse
	req := api.HookRequest{Session: session, Agent: "claude", Branch: "main", Paths: paths}
	if err := real.Do(context.Background(), http.MethodPost, "/v1/hook/shell-diff", req, &resp); err != nil {
		c.th.t.Fatalf("%s's shell: %v", c.name, err)
	}
	return resp.Context
}

func (c *client) board(session string) string {
	c.th.t.Helper()
	return c.hook("session-start", api.HookRequest{Session: session, Agent: "claude", Branch: "main", Source: "compact"}).Context
}

func TestNobodyIsToldThatOtherSessionsWorkIsTheirs(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")

	// A restarted session finds the work of both, and can't tell whose is whose.
	th.alice.hook("post-edit", api.HookRequest{Agent: "rehydrate", Branch: "main", Paths: []string{"api.ts", "app.tsx"}})
	two.change("a2", "mine.ts")
	for _, c := range []*client{one, two} {
		_, left, found := strings.Cut(c.board(map[*client]string{one: "a1", two: "a2"}[c]), "\n\nUncommitted changes in this clone that no session is working on.")
		if !found {
			t.Fatal("the files found changed aren't listed")
		}
		wantText(t, "the list", left, "You can take these files", "- api.ts, app.tsx (no session has said it made these changes)")
	}
	wantNoText(t, "window 1's board", one.board("a1"), "Files you hold")
	wantText(t, "window 2's board", two.board("a2"), "Files you hold:\n- on main, \"(edited without declared intent)\": mine.ts\n")

	text, _ := callText(t, mcpOf(t, two), "release_scope", map[string]any{"all": true, "summary": "new login page"})
	wantText(t, "releasing everything", text, "Released: mine.ts.")
	if got := th.files(); got != "api.ts left, app.tsx left" {
		t.Fatalf("the board = %q; one session released what others made", got)
	}
	text, _ = callText(t, mcpOf(t, one), "claim_scope", map[string]any{"paths": []string{"api.ts"}, "intent": "go on with the API"})
	wantText(t, "claiming one", text, "Claimed: api.ts.", "api.ts has uncommitted changes that no session has claimed: read it before you change it")
}

func TestAShellCommandIsAskedAboutWhatOthersMayHaveChanged(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	const question = "mora: these files changed while your command ran, and mora can't tell which of your user's sessions changed them: gen.ts. If your command did, call claim_scope for them. If not, leave them alone."

	if got := one.shell("a1", time.Minute, "gen.ts"); got != question {
		t.Fatalf("the first time: %q", got)
	}
	if got := one.shell("a1", time.Minute, "gen.ts"); got != "" {
		t.Fatalf("asked again: %q", got)
	}
	if got := two.shell("a2", time.Minute, "gen.ts"); got != question {
		t.Fatalf("the other window: %q", got)
	}

	two.endTurn("a2", api.SourceFinished, "gen.ts")
	th.tick(2 * time.Minute)
	if got := one.shell("a1", time.Minute, "other.ts"); got != "" {
		t.Fatalf("alone at work: %q", got)
	}
	wantText(t, "the board", one.board("a1"), "Files you hold:\n- on main, \"(edited without declared intent)\": other.ts\n")
	if got := one.shell("a1", 3*time.Minute, "third.ts"); !strings.Contains(got, "can't tell") {
		t.Fatalf("a command that began while the other window was at work: %q", got)
	}
}

func TestAnOlderMoraDoesNotSayHowLongACommandRan(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	two.endTurn("a2", api.SourceFinished)
	th.tick(10 * time.Minute)
	shell := func() string {
		return one.hook("shell-diff", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main", Paths: []string{"gen.ts"}}).Context
	}
	if got := shell(); !strings.Contains(got, "can't tell") {
		t.Fatalf("ten minutes after the other window stopped: %q", got)
	}
	th.tick(10 * time.Minute)
	shell()
	wantText(t, "twenty minutes after", one.board("a1"), "Files you hold:\n- on main, \"(edited without declared intent)\": gen.ts\n")
}

func TestAConflictFoundAfterACommandDoesNotAccuseTheAgent(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	bob.claim("db.ts")
	one, _ := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	wantText(t, "with another window at work", one.shell("a1", time.Minute, "db.ts"), "mora CONFLICT: files that a teammate holds were changed in this clone. If you changed them, revert that", "- db.ts is held by bob on main")
}

func TestAClaimFromATerminalIsNotTheAgents(t *testing.T) {
	th := newTestHub(t)
	one := windowOf(th.alice, "claude:1:1", "a1")
	th.alice.claim("by-hand.ts")
	brief := one.board("a1")
	wantText(t, "the board", brief, "Claimed in your user's name, from a terminal or by a session mora can't name. Leave them alone unless you claimed them:\n- on main, \"alice's task\": by-hand.ts\n")
	wantNoText(t, "the board", brief, "Files you hold")

	// A session mora can't name sees everything of its user's as before: any of it may be its own.
	text, _ := callText(t, mcpOf(t, th.alice), "check_workspace_intents", map[string]any{})
	wantText(t, "a nameless session's board", text, "Files you hold:\n- on main, \"alice's task\": by-hand.ts\n")
}

func TestReadOnlyWarningNeedsCertainty(t *testing.T) {
	th := newTestHub(t)
	reviewer, coder := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	reviewer.setRole(api.RoleRequest{Role: "reviewer", ReadOnly: true})
	if got := reviewer.shell("a1", time.Second, "src/new.ts"); got != "" {
		t.Fatalf("while another window works: %q", got)
	}
	coder.endTurn("a2", api.SourceFinished)
	th.tick(state.DefaultConfig().Grace)
	wantText(t, "alone", reviewer.shell("a1", time.Second, "src/new.ts"), "no other session holds them: src/new.ts. If your command did that, tell your user")
	var held []string
	for _, l := range th.alice.status().Leases {
		held = append(held, l.Path+" by "+l.Instance)
	}
	if !slices.Equal(held, []string{"src/new.ts by "}) {
		t.Fatalf("leases = %q, want it protected under nobody's name", held)
	}
}
