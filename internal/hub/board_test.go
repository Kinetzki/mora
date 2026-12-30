package hub

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"mora/internal/api"
	"mora/internal/state"
)

// An agent takes at most 10,000 characters from a hook. Of a longer text Claude
// Code shows it the beginning, which says nothing about the others.
func TestABusyBoardStillReachesASessionThatStarts(t *testing.T) {
	th := newTestHub(t)
	reader := windowOf(th.alice, "claude:9:9", "a9")
	long := strings.Repeat("and the reasons for it, at length, ", 8)
	var last string
	for w := range 4 {
		other := windowOf(th.alice, fmt.Sprintf("claude:%d:1", w+1), fmt.Sprintf("a%d", w+1))
		cs := mcpOf(t, other)
		callText(t, cs, "start_task", map[string]any{"description": fmt.Sprintf("Slice B%d, %s", w, long)})
		for part := range 10 { // each claim with words of its own, as agents do
			var files []string
			for i := range 5 {
				last = fmt.Sprintf("apps/desktop/src/features/part%d/window%d/File%d.tsx", part, w, i)
				files = append(files, last)
			}
			if text, isErr := callText(t, cs, "claim_scope", map[string]any{"paths": files, "intent": fmt.Sprintf("B%d.%d: %s", w, part, long)}); isErr {
				t.Fatal(text)
			}
		}
	}

	brief := reader.board("a9")
	if n := utf8.RuneCountInString(brief); n > 10_000 {
		t.Fatalf("the briefing has %d characters", n)
	}
	for w := range 4 {
		wantText(t, "the briefing", brief,
			fmt.Sprintf("- another agent working in this clone (claude %d): \"Slice B%d, ", w+2, w),
			fmt.Sprintf("- another agent working in this clone (claude %d) on main: 50 files in apps/desktop/src/features/part0/window%d (5), ", w+2, w))
	}
	text, _ := callText(t, mcpOf(t, reader), "check_workspace_intents", nil)
	if n := utf8.RuneCountInString(text); n > 10_000 {
		t.Fatalf("a look at the board has %d characters", n)
	}
	// Summed up on the board, a file is still off limits by name.
	denied := reader.change("a9", last)
	if !denied.Deny || !strings.Contains(denied.Reason, last+" is held by another agent working in this clone (claude 5)") {
		t.Fatalf("editing one of the files = %+v", denied)
	}
}

func TestStartTaskShowsWhoIsOnWhat(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:3:3", "b1")
	start := func(c *client, task string) string {
		t.Helper()
		text, isErr := callText(t, mcpOf(t, c), "start_task", map[string]any{"description": task})
		if isErr {
			t.Fatal(text)
		}
		return text
	}

	wantText(t, "the first to start", start(one, "invite expiry"), "No other session has said what it is working on, and none holds a file.")
	one.change("a1", "invite.go")
	one.change("a1", "invite_test.go")
	bob.change("b1", "docs/api.md")
	two.change("a2", "own.go")

	got := start(two, "settings page")
	wantText(t, "the second", got,
		"What others are working on:\n- another agent working in this clone (claude 1): \"invite expiry\"\n",
		"Files others hold right now (don't edit these; to wait for one, claim it, and the denial says how you hear that it is free):\n- bob (claude 1) on main, \"(edited without declared intent)\": docs/api.md\n- another agent working in this clone (claude 1) on main: invite.go, invite_test.go\n",
		"If one of them is already on your task, tell your user instead of doing it twice.")
	wantNoText(t, "the second", got, "settings page\"", "own.go")

	var resp api.TaskResponse
	if s := bob.do(http.MethodPost, "/v1/task", api.TaskRequest{Description: "the API docs"}, &resp); s != http.StatusOK {
		t.Fatalf("from a shell: status %d", s)
	}
	wantText(t, "from a shell", resp.Others, "- alice (claude 1): \"invite expiry\"\n- alice (claude 2): \"settings page\"\n", "- alice (claude 1) on main: invite.go, invite_test.go")
	wantNoText(t, "from a shell", resp.Others, "docs")
}

func TestAPromptSaysWhatOthersStarted(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	start := func(c *client, task string) {
		t.Helper()
		if text, isErr := callText(t, mcpOf(t, c), "start_task", map[string]any{"description": task}); isErr {
			t.Fatal(text)
		}
	}
	const others = "mora: what others are working on now:\n"

	got := two.typed("a2")
	wantText(t, "before anyone said anything", got, "mora: You haven't said what this session is working on. Call start_task")
	wantNoText(t, "before anyone said anything", got, others)

	start(two, "settings page")
	start(one, "invite expiry")
	for i := range 12 { // more news than one prompt shows
		one.change("a1", fmt.Sprintf("invite%d.go", i))
	}
	got = two.typed("a2")
	wantText(t, "after window 1 started", got,
		"mora: the others see this session working on \"settings page\". If your user asks for something else now, call start_task before you begin.",
		others+"- another agent working in this clone (claude 1): \"invite expiry\"\nIf your user asks for something one of them is already on, say so before you start.",
		"- and 2 more; call check_workspace_intents")
	wantNoText(t, "after window 1 started", got, "is working on: invite expiry")

	wantNoText(t, "with nothing new", two.typed("a2"), others)

	// A finished background command starts a turn too. Nobody asked for anything
	// then, but what the others do still counts.
	start(one, "bid validation")
	woken := two.hook("prompt", api.HookRequest{Session: "a2", Agent: "claude", Branch: "main", Source: api.SourceWake}).Context
	wantText(t, "woken by its own command", woken, others+"- another agent working in this clone (claude 1): \"bid validation\"")
	wantNoText(t, "woken by its own command", woken, "the others see this session")

	one.endTurn("a1", api.SourceFinished)
	th.tick(40 * time.Minute)
	wantText(t, "with window 1 at rest", two.board("a2"), "(claude 1): \"bid validation\" (its last turn ended 40m ago)")
}

// A conversation that was compacted gets the board again, so its news holds only
// what the board can't say.
func TestNewsLeavesOutWhatTheBoardShows(t *testing.T) {
	th := newTestHub(t)
	reader := windowOf(th.alice, "claude:1:1", "a1")
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:3:3", "b1")
	mine, bobs := mcpOf(t, reader), mcpOf(t, bob)
	callText(t, mine, "check_workspace_intents", nil) // opens its channel

	callText(t, bobs, "start_task", map[string]any{"description": "the API docs"})
	bob.change("b1", "docs/api.md")
	bob.change("b1", "docs/old.md")
	callText(t, bobs, "release_scope", map[string]any{"paths": []string{"docs/old.md"}, "summary": "merged into api.md"})

	look, _ := callText(t, mine, "check_workspace_intents", nil)
	for why, text := range map[string]string{"after a compaction": reader.board("a1"), "a look at the board": look} {
		_, news, found := strings.Cut(text, "mora updates from teammates and your other agents:\n")
		if want := "- 09:00 bob (claude 1) released docs/old.md: merged into api.md"; !found || strings.TrimSpace(news) != want {
			t.Errorf("%s, the news is %q, want only %q", why, news, want)
		}
		wantText(t, why, text, "- bob (claude 1): \"the API docs\"", "- bob (claude 1) on main: docs/api.md")
	}
}

// Cursor's MCP calls can't name their agent, so its task is the user's. Its
// prompts would else ask for one for ever.
func TestATaskFromANamelessConnectionIsNotAskedForAgain(t *testing.T) {
	th := newTestHub(t)
	cursor := windowOf(th.alice, "cursor:1:1", "c1")
	if text, isErr := callText(t, mcpOf(t, th.alice), "start_task", map[string]any{"description": "listing page"}); isErr {
		t.Fatal(text)
	}
	wantNoText(t, "its prompt", cursor.typed("c1"), "start_task")
	wantNoText(t, "its edit", cursor.change("c1", "listing.go").Context, "start_task")
}

func TestAnEditWithoutATaskAsksForOne(t *testing.T) {
	th := newTestHub(t)
	c := windowOf(th.alice, "claude:1:1", "a1")
	wantText(t, "an edit nobody announced", c.change("a1", "a.go").Context, "mora: You haven't said what this session is working on. Call start_task")
	callText(t, mcpOf(t, c), "start_task", map[string]any{"description": "invite expiry"})
	wantNoText(t, "with a task", c.change("a1", "b.go").Context, "start_task")
}

func TestClaudeCodeKeepsTheEverydayToolsInSight(t *testing.T) {
	th := newTestHub(t)
	tools, err := mcpOf(t, th.alice).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var upfront []string
	for _, tool := range tools.Tools {
		if tool.Meta["anthropic/alwaysLoad"] == true {
			upfront = append(upfront, tool.Name)
		}
	}
	if want := []string{"check_workspace_intents", "claim_scope", "message_session", "release_scope", "start_task"}; !slices.Equal(upfront, want) {
		t.Fatalf("loaded without a search: %v, want %v", upfront, want)
	}
}

func TestFilesText(t *testing.T) {
	files := []string{"go.mod", "src/a.go", "src/b.go", "docs/a.md", "src/deep/c.go"}
	for most, want := range map[int]string{
		5: "go.mod, src/a.go, src/b.go, docs/a.md, src/deep/c.go",
		4: "5 files in src (2), the repository root (1), docs (1), src/deep (1)",
		2: "5 files in src (2), the repository root (1) and 2 more",
	} {
		if got := filesText(files, most); got != want {
			t.Errorf("at most %d: %q, want %q", most, got, want)
		}
	}
}

func TestRecentChangesAreGrouped(t *testing.T) {
	th := newTestHub(t)
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:3:3", "b1")
	cs := mcpOf(t, bob)
	files := []string{"a.go", "b.go", "c.go"}
	callText(t, cs, "claim_scope", map[string]any{"paths": files, "intent": "new API"})
	callText(t, cs, "release_scope", map[string]any{"paths": files, "summary": "Load is Open now"})
	text, _ := callText(t, mcpOf(t, th.alice), "check_workspace_intents", nil)
	_, recent, _ := strings.Cut(text, "Recent changes:\n")
	if want := "- bob (uncommitted in their clone): \"Load is Open now\": "; !strings.HasPrefix(recent, want) || strings.Count(recent, "Load is Open now") != 1 {
		t.Fatalf("recent changes = %q, want one line that starts with %q", recent, want)
	}
	for _, f := range files {
		wantText(t, "recent changes", recent, f)
	}
	if got := state.DefaultConfig().MaxTextLen; got > 500 {
		t.Fatalf("a task or an intent may have %d characters now; check that a busy board still fits", got)
	}
}
