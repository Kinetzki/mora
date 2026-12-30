// Spec: docs/design/session-roles.tests.md
package hub

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
)

func TestReadOnly(t *testing.T) {
	start := func(t *testing.T) (th *testHub, reviewer, coder *client) {
		th = newTestHub(t)
		reviewer = windowOf(th.alice, "claude:1:1", "a1")
		coder = windowOf(th.alice, "claude:2:2", "a2")
		reviewer.setRole(api.RoleRequest{Role: "reviewer", ReadOnly: true})
		return th, reviewer, coder
	}
	edit := func(c *client, session string, paths ...string) api.HookResponse {
		return c.hook("pre-edit", api.HookRequest{Session: session, Agent: "claude", Branch: "main", Paths: paths})
	}
	held := func(c *client) []string {
		var out []string
		for _, l := range c.status().Leases {
			out = append(out, l.Path+" by "+l.Instance)
		}
		return out
	}

	t.Run("T-READONLYGATE-01: its edits are denied, and claim nothing", func(t *testing.T) {
		th, reviewer, coder := start(t)
		edit(coder, "a2", "src/held.ts")
		edit(reviewer, "a1") // nothing mora would lease
		before := held(th.alice)
		for name, paths := range map[string][]string{
			"a free file":    {"src/free.ts"},
			"a held file":    {"src/held.ts"},
			"a shared file":  {"go.sum"},
			"several files":  {"src/free.ts", "src/other.ts"},
			"an odd one too": {"src/free.ts", "../outside.ts"},
		} {
			got := edit(reviewer, "a1", paths...)
			if !got.Deny {
				t.Errorf("%s: allowed", name)
			}
			wantText(t, name, got.Reason, `your role, the "reviewer", is read-only`, "Report the change instead", `mora role drop "claude 1"`)
		}
		if after := held(th.alice); !slices.Equal(after, before) {
			t.Fatalf("leases = %q, want %q as before", after, before)
		}
		if text := edit(coder, "a2", "src/held.ts"); text.Deny || strings.Contains(text.Context, "waiting for files you hold") {
			t.Fatalf("the holder is asked for a file the reviewer can't edit anyway: %+v", text)
		}
		for _, agent := range []string{"codex", "cursor"} {
			w := *th.alice
			w.agent = agent + ":5:5"
			w.hook("session-start", api.HookRequest{Session: agent, Agent: agent})
			w.setRole(api.RoleRequest{Role: agent + " reviewer", ReadOnly: true})
			if got := edit(&w, agent, "src/free.ts"); !got.Deny {
				t.Errorf("%s: allowed", agent)
			}
		}
	})

	t.Run("T-READONLYGATE-01: a message it was left comes with the denial", func(t *testing.T) {
		_, reviewer, coder := start(t)
		coder.message(api.MessageRequest{To: "reviewer", Text: "look at the auth change"})
		wantText(t, "the denial", edit(reviewer, "a1", "src/free.ts").Reason, `"look at the auth change"`)
	})

	t.Run("T-READONLYGATE-02: its claims are refused, checks are answered", func(t *testing.T) {
		th, reviewer, _ := start(t)
		if text, isErr := callText(t, mcpOf(t, reviewer), "claim_scope", map[string]any{"paths": []string{"src/free.ts"}, "intent": "x"}); !isErr || !strings.HasPrefix(text, `nothing was claimed: your role, the "reviewer", is read-only`) {
			t.Errorf("claim_scope: %q (error %v)", text, isErr)
		}
		claim := api.ClaimRequest{Paths: []string{"src/free.ts"}, Intent: "x", Branch: "main"}
		if status, detail := reviewer.refusal("/v1/claim", claim); status != http.StatusForbidden || !strings.Contains(detail.Message, "is read-only") {
			t.Errorf("mora agent claim: %d %+v", status, detail)
		}
		claim.DryRun = true
		var resp api.ClaimResponse
		if s := reviewer.do(http.MethodPost, "/v1/claim", claim, &resp); s != http.StatusOK || !resp.Granted {
			t.Errorf("mora agent check: %d %+v", s, resp)
		}
		if got := held(th.alice); len(got) != 0 {
			t.Fatalf("leases = %q", got)
		}
		if got := th.alice.claim("src/free.ts"); !got.Granted { // its user, from a terminal
			t.Fatalf("the user's own claim: %+v", got)
		}
	})

	t.Run("T-READONLYGATE-03: files its shell changed are pointed out", func(t *testing.T) {
		th, reviewer, coder := start(t)
		bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:3:3", "b1")
		edit(coder, "a2", "src/coder.ts")
		edit(bob, "b1", "src/bob.ts")
		coder.endTurn("a2", api.SourceFinished, "src/coder.ts")
		th.tick(time.Minute)
		shell := func(c *client, session string, paths ...string) string {
			return c.shell(session, time.Second, paths...)
		}
		got := shell(reviewer, "a1", "src/new.ts", "go.sum", "src/coder.ts", "src/bob.ts")
		wantText(t, "the reply", got, `your role, the "reviewer", is read-only`, "no other session holds them: src/new.ts, go.sum. If your command did that, tell your user", "mora CONFLICT")
		if want := "src/new.ts by "; !slices.Contains(held(th.alice), want) {
			t.Errorf("leases = %q, want %q: teammates stay off it", held(th.alice), want)
		}
		wantNoText(t, "when only another window's file changed", shell(reviewer, "a1", "src/coder.ts"), "read-only")
		reviewer.endTurn("a1", api.SourceFinished)
		th.tick(time.Minute)
		if got := shell(coder, "a2", "src/mine.ts"); got != "" {
			t.Errorf("a session without a role: %q", got)
		}
	})

	t.Run("T-READONLYGATE-04: another window edits as ever", func(t *testing.T) {
		_, _, coder := start(t)
		if got := edit(coder, "a2", "src/free.ts"); got.Deny || strings.Contains(got.Context, "read-only") {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("T-READONLYGATE-06: a file mora can't lease is not its business", func(t *testing.T) {
		_, reviewer, _ := start(t)
		if got := edit(reviewer, "a1", "C:/elsewhere/notes.md"); got.Deny {
			t.Fatalf("outside the clone: %+v", got)
		}
	})
}
