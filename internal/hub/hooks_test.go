package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
)

func TestOnePathTheHubCannotKeyDoesNotUncoverTheOthers(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	th.alice.claim("src/auth.ts")
	odd := "src/a\xe2\x80\xaeb.ts" // a right-to-left override: could pass for another file

	resp := bob.hook("pre-edit", api.HookRequest{Session: "s1", Agent: "codex", Branch: "main", Paths: []string{odd, "src/auth.ts"}})
	if !resp.Deny {
		t.Fatalf("pre-edit = %+v; alice's file must stay blocked whatever else the patch names", resp)
	}
	resp = bob.hook("post-edit", api.HookRequest{Session: "s1", Agent: "codex", Branch: "main", Paths: []string{odd, "src/db.ts"}})
	if len(resp.Paths) != 1 || resp.Paths[0].Path != "src/db.ts" || !strings.Contains(resp.Context, "can't coordinate") {
		t.Fatalf("post-edit = %+v; want src/db.ts claimed and the odd path called out", resp)
	}
	if strings.Contains(resp.Context, "\xe2\x80\xae") {
		t.Fatalf("context repeats the invisible character: %q", resp.Context)
	}
}

func TestCompactingDoesNotLoseUnreadNotices(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	th.alice.claim("src/auth.ts")
	bob.hook("session-start", api.HookRequest{Session: "s1", Agent: "claude", Source: "startup"})
	th.alice.do(http.MethodPost, "/v1/release", api.ReleaseRequest{Paths: []string{"src/auth.ts"}, Summary: "login now returns a pair"}, nil)

	if got := bob.hook("session-start", api.HookRequest{Session: "s1", Agent: "claude", Source: "compact"}).Context; !strings.Contains(got, "login now returns a pair") {
		t.Fatalf("briefing after compacting lost what alice did meanwhile:\n%s", got)
	}
	if got := bob.hook("session-start", api.HookRequest{Session: "s2", Agent: "claude", Source: "startup"}).Context; strings.Contains(got, "login now returns a pair") {
		t.Fatalf("a new conversation got notices from before it began:\n%s", got)
	}
}

func TestTheHoldersAgentIsAskedForItsFile(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	th.alice.hook("pre-edit", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main", Paths: []string{"src/api.ts"}})
	ask := func() {
		th.tick(20 * time.Minute) // the last wait has lapsed
		th.alice.hook("pre-edit", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main", Paths: []string{"src/api.ts"}})
		bob.do(http.MethodPost, "/v1/claim", api.ClaimRequest{Paths: []string{"src/api.ts"}, Intent: "pagination", Branch: "main"}, nil)
	}
	const want = `bob needs src/api.ts for: "pagination"`

	for _, event := range []string{"prompt", "session-start", "pre-edit", "post-edit"} {
		ask()
		req := api.HookRequest{Session: "a1", Agent: "claude", Branch: "main"}
		if strings.HasSuffix(event, "-edit") {
			req.Paths = []string{"src/api.ts"}
		}
		if got := th.alice.hook(event, req).Context; !strings.Contains(got, want) || !strings.Contains(got, "Release each one as soon as you are done") {
			t.Errorf("%s: alice's agent hears %q", event, got)
		}
		if got := th.alice.hook("prompt", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main"}).Context; strings.Contains(got, want) {
			t.Errorf("after %s it was asked again: %q", event, got)
		}
	}

	// Neither of these replies reaches the main conversation, so the request
	// has to be left for one that does.
	ask()
	th.alice.hook("shell-diff", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main", Paths: []string{"src/api.ts"}})
	th.alice.hook("post-edit", api.HookRequest{Agent: "rehydrate", Branch: "main", Paths: []string{"src/api.ts"}})
	th.alice.hook("stop", api.HookRequest{Session: "a1"})
	if got := th.alice.hook("prompt", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main"}).Context; !strings.Contains(got, want) {
		t.Fatalf("the request was used up by a reply nobody reads: %q", got)
	}
}

func TestSharedFilesInWhatAgentsRead(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	edit := api.HookRequest{Session: "s1", Agent: "claude", Branch: "main", Paths: []string{"go.sum"}}
	for _, c := range []*client{th.alice, bob} {
		if resp := c.hook("pre-edit", edit); resp.Deny {
			t.Fatalf("%s was denied go.sum: %s", c.name, resp.Reason)
		}
		c.hook("post-edit", edit)
	}
	var check api.CheckFilesResponse
	if bob.do(http.MethodPost, "/v1/git/pre-commit", api.CheckFilesRequest{Paths: []string{"go.sum"}}, &check); len(check.Warnings) != 0 {
		t.Fatalf("committing go.sum warns: %v", check.Warnings)
	}

	cs, err := connectMCP(t, th, bob.token)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := callText(t, cs, "claim_scope", map[string]any{"paths": []string{"go.sum", "src/db.ts"}, "intent": "add a driver"})
	if !strings.Contains(text, "Claimed: src/db.ts.") || !strings.Contains(text, "Shared files need no claim, so nobody holds them and you can edit them: go.sum.") {
		t.Fatalf("claim = %q", text)
	}
	text, _ = callText(t, cs, "claim_scope", map[string]any{"paths": []string{"go.sum"}, "intent": "add a driver"})
	if strings.Contains(text, "Claimed") {
		t.Fatalf("claiming only a shared file = %q", text)
	}
}

func TestWaitCommandIsSafeToPaste(t *testing.T) {
	tests := map[string]string{
		"src/api.ts":                  "src/api.ts",
		"app/(shop)/[id]/page.tsx":    "'app/(shop)/[id]/page.tsx'",
		"docs/my notes.md":            "'docs/my notes.md'",
		"$(reboot).md":                "'$(reboot).md'",
		"it's.md":                     "<files>",
		"it\xe2\x80\x99s $(x).md":     "<files>",
		"--timeout=0":                 "<files>",
		"caf\xc3\xa9/\xe6\x97\xa5.md": "caf\xc3\xa9/\xe6\x97\xa5.md",
	}
	for path, want := range tests {
		got := waitCommand([]api.PathResult{{Path: "free.go", Outcome: "skipped"}, {Path: path, Outcome: "denied"}})
		if got != "mora agent wait "+want {
			t.Errorf("waitCommand(%q) = %q, want %q", path, got, want)
		}
	}
}
