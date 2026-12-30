// Spec: docs/design/next-features.tests.md
package hub

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
)

func (c *client) wake(ticket uint64) api.WakeResponse {
	c.th.t.Helper()
	var resp api.WakeResponse
	if s := c.do(http.MethodPost, "/v1/wake", api.WakeRequest{Ticket: ticket}, &resp); s != http.StatusOK {
		c.th.t.Fatalf("%s waits: status %d", c.name, s)
	}
	return resp
}

func TestWakeAPI(t *testing.T) {
	// Alice's window has src/api.ts, and bob's was denied it before its turn ended.
	start := func(t *testing.T) (th *testHub, holder, denied *client) {
		th = newTestHub(t)
		holder = windowOf(th.alice, "claude:1:1", "a1")
		denied = windowOf(th.join("bob", "/home/bob/repo"), "claude:2:2", "b1")
		holder.change("a1", "src/api.ts")
		if text, _ := callText(t, mcpOf(t, denied), "claim_scope", map[string]any{"paths": []string{"src/api.ts", "src/db.ts"}, "intent": "pagination"}); !strings.Contains(text, "nothing was claimed") {
			t.Fatalf("bob's claim: %s", text)
		}
		denied.endTurn("b1", api.SourceFinished)
		return th, holder, denied
	}
	release := func(c *client) {
		c.do(http.MethodPost, "/v1/release", api.ReleaseRequest{Paths: []string{"src/api.ts"}, Summary: "done"}, nil)
	}

	t.Run("T-WAKEAPI-01: the command is told that the file is free, and what it was wanted for", func(t *testing.T) {
		th, holder, denied := start(t)
		first := denied.wake(0)
		if first.State != api.WakeWaiting || first.Ticket == 0 || first.Text != "" {
			t.Fatalf("a new command: %+v", first)
		}
		th.pass(12 * time.Minute)
		if got := denied.wake(first.Ticket); got.State != api.WakeWaiting || got.Ticket != first.Ticket {
			t.Fatalf("alice still has it: %+v", got)
		}
		release(holder)
		got := denied.wake(first.Ticket)
		if got.State != api.WakeReady || !slices.Equal(got.Files, []string{"src/api.ts"}) {
			t.Fatalf("alice released it: %+v", got)
		}
		wantText(t, "the text", got.Text, `- src/api.ts, denied to you 12m ago when you wanted: "pagination"`+"\n", "Call claim_scope for them, read them again", "change nothing and end your turn")
		if text, _ := callText(t, mcpOf(t, denied), "claim_scope", map[string]any{"paths": []string{"src/api.ts"}, "intent": "pagination"}); !strings.Contains(text, "Claimed: src/api.ts") {
			t.Fatalf("bob's agent does what the text says: %s", text)
		}

		holder.change("a1", "src/other.ts")
		denied.change("b1", "src/other.ts") // a denied edit names no reason
		again := denied.wake(0)
		holder.do(http.MethodPost, "/v1/release", api.ReleaseRequest{Paths: []string{"src/other.ts"}, Summary: "done"}, nil)
		wantText(t, "the text", denied.wake(again.Ticket).Text, "- src/other.ts, denied to you under a minute ago\n")
	})

	t.Run("T-WAKEAPI-02: what its agent does next ends the command", func(t *testing.T) {
		for name, tt := range map[string]struct {
			event, session, source string
			now, later             string // what this command is told, and that of the next turn
		}{
			"its user prompts it":             {"prompt", "b1", "", api.WakeNone, api.WakeWaiting},
			"its window closes":               {"session-end", "b1", "", api.WakeNone, api.WakeWaiting},
			"another conversation starts":     {"session-start", "b2", "clear", api.WakeNone, api.WakeNone},
			"it is compacted":                 {"session-start", "b1", "compact", api.WakeWaiting, api.WakeWaiting},
			"its last turn's hook comes late": {"stop", "b1", api.SourceFinished, api.WakeWaiting, api.WakeWaiting},
		} {
			t.Run(name, func(t *testing.T) {
				_, _, denied := start(t)
				ticket := denied.wake(0).Ticket
				denied.hook(tt.event, api.HookRequest{Session: tt.session, Agent: "claude", Branch: "main", Source: tt.source})
				if got := denied.wake(ticket).State; got != tt.now {
					t.Errorf("this command is told %q, want %q", got, tt.now)
				}
				if got := denied.wake(0).State; got != tt.later {
					t.Errorf("the next turn's is told %q, want %q", got, tt.later)
				}
			})
		}
		th, _, denied := start(t)
		ticket := denied.wake(0).Ticket
		bob := *denied
		bob.agent = ""
		windowOf(&bob, "claude:3:3", "b2").typed("b2")
		th.alice.typed("a9")
		if got := denied.wake(ticket).State; got != api.WakeWaiting {
			t.Errorf("other windows are at work, and it is told %q", got)
		}
	})

	t.Run("T-WAKEAPI-03: a bad question, and one that names no agent", func(t *testing.T) {
		_, holder, denied := start(t)
		ticket := denied.wake(0).Ticket
		if status, detail := denied.refusal("/v1/wake", map[string]any{"ticket": ticket, "session": "b1"}); status != http.StatusBadRequest || detail.Code != api.ErrorCodeBadRequest {
			t.Errorf("an unknown field: %d %+v", status, detail)
		}
		stranger := *denied
		stranger.token = ""
		if status, _ := stranger.refusal("/v1/wake", api.WakeRequest{}); status != http.StatusUnauthorized {
			t.Errorf("no token: %d", status)
		}
		release(holder)
		for _, agent := range []string{"", "not an id", "windowsterminal:7:7", "claude:1:1"} {
			c := *denied
			c.agent = agent
			if got := c.wake(ticket); got.State != api.WakeNone || got.Text != "" || got.Files != nil {
				t.Errorf("agent %q: %+v, want none", agent, got)
			}
		}
		if got := denied.wake(ticket); got.State != api.WakeReady {
			t.Fatalf("somebody else's question took its answer: %+v", got)
		}
	})
}

func TestADenialSaysHowTheAgentHearsThatTheFileIsFree(t *testing.T) {
	th := newTestHub(t)
	windowOf(th.alice, "claude:1:1", "a1").change("a1", "src/api.ts")
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:2:2", "b1")
	const command, starts = "mora agent wait src/api.ts", "end your turn: mora starts this session again when they are free"
	for _, wakes := range []bool{false, true} {
		cs, err := connectMCPAs(t, th, bearerTransport{token: bob.token, agent: bob.agent, wakes: wakes})
		if err != nil {
			t.Fatal(err)
		}
		claim, _ := callText(t, cs, "claim_scope", map[string]any{"paths": []string{"src/api.ts"}, "intent": "pagination"})
		c := *bob
		c.wakes = wakes
		want, not := command, starts
		if wakes {
			want, not = starts, command
		}
		for what, got := range map[string]string{"claim_scope": claim, "a denied edit": c.change("b1", "src/api.ts").Reason} {
			wantText(t, what, got, want, "Do not edit these files", "src/api.ts is held by alice (claude 1)")
			wantNoText(t, what, got, not)
		}
	}
}
