// Spec: docs/design/session-roles.tests.md
package hub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"mora/internal/api"
)

func (c *client) setRole(req api.RoleRequest) api.RoleResponse {
	c.th.t.Helper()
	var resp api.RoleResponse
	if s := c.do(http.MethodPost, "/v1/role", req, &resp); s != http.StatusOK {
		c.th.t.Fatalf("%s's role %+v: status %d", c.name, req, s)
	}
	return resp
}

// refusal posts a request that is meant to fail and returns what the hub says.
func (c *client) refusal(path string, body any) (int, api.ErrorDetail) {
	c.th.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		c.th.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, c.th.srv.URL+path, bytes.NewReader(b))
	if err != nil {
		c.th.t.Fatal(err)
	}
	req.Header.Set(api.VersionHeader, api.Version)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.agent != "" {
		req.Header.Set(api.AgentHeader, c.agent)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.th.t.Fatal(err)
	}
	defer resp.Body.Close()
	var e api.ErrorBody
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		c.th.t.Fatal(err)
	}
	return resp.StatusCode, e.Error
}

// roles lists every role on the board as "alice (claude 2): test runner".
func (c *client) roles() []string {
	c.th.t.Helper()
	var out []string
	for _, r := range c.status().Roles {
		out = append(out, r.Name+" ("+r.Instance+"): "+r.Role)
	}
	return out
}

func wantText(t *testing.T, what, got string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Errorf("%s lacks %q:\n%s", what, part, got)
		}
	}
}

func wantNoText(t *testing.T, what, got string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(got, part) {
			t.Errorf("%s says %q:\n%s", what, part, got)
		}
	}
}

func TestRoles(t *testing.T) {
	t.Run("T-ROLEAPI-01: the others see a role, and whether its session waits for work", func(t *testing.T) {
		th := newTestHub(t)
		coder := windowOf(th.alice, "claude:1:1", "a1")
		tester := windowOf(th.alice, "claude:2:2", "a2")
		bob := windowOf(th.join("bob", "/home/bob/repo"), "codex:3:3", "b1")
		tester.setRole(api.RoleRequest{Role: "test runner", About: `runs "go test"`, Watch: true})
		wantNoText(t, "the session's own prompt", tester.hook("prompt", api.HookRequest{Session: "a2", Agent: "claude"}).Context, "test runner")

		for name, look := range map[string]struct {
			c       *client
			session string
			who     string
		}{
			"another window of the clone": {coder, "a1", "another agent working in this clone (claude 2)"},
			"a teammate":                  {bob, "b1", "alice (claude 2)"},
		} {
			t.Run(name, func(t *testing.T) {
				hook := func(event string) string {
					return look.c.hook(event, api.HookRequest{Session: look.session, Agent: "claude", Source: "compact"}).Context
				}
				wantText(t, "the next prompt", hook("prompt"), `alice (claude 2) is the "test runner" now: runs "go test"`)
				line := `- ` + look.who + ` is the "test runner"`
				wantText(t, "the briefing", hook("session-start"), line+`, watching for finished work: "runs 'go test'"`)
				wantNoText(t, "the briefing", hook("session-start"), "This session is the", "waiting for work")

				tester.listen(0)
				defer th.tick(th.h.cfg.State.ListenFor)
				wantText(t, "the briefing", hook("session-start"), line+", waiting for work, watching")
				check, _ := callText(t, mcpOf(t, look.c), "check_workspace_intents", nil)
				wantText(t, "check_workspace_intents", check, line+", waiting for work, watching")
				got := look.c.status().Roles
				if len(got) == 0 {
					t.Fatal("the board has no role")
				}
				want := api.Role{Name: "alice", Instance: "claude 2", Agent: "claude", Role: "test runner", About: `runs "go test"`, Watch: true, Listening: true, ForSecs: got[0].ForSecs}
				if len(got) != 1 || got[0] != want {
					t.Errorf("board = %+v, want %+v", got, want)
				}
			})
		}
	})

	t.Run("T-ROLEAPI-02: the reply says how work reaches this agent", func(t *testing.T) {
		th := newTestHub(t)
		for name, tt := range map[string]struct {
			agent, process string
			starts         bool
		}{
			"Claude Code":                {"claude", "claude:1:1", true},
			"Claude Code, run as node":   {"claude", "node:2:2", true},
			"Claude Code without hooks":  {"", "claude:3:3", true},
			"Codex":                      {"codex", "codex:4:4", false},
			"Cursor":                     {"cursor", "cursor:5:5", false},
			"an agent mora doesn't know": {"", "aider:6:6", false},
		} {
			t.Run(name, func(t *testing.T) {
				w := *th.alice
				w.agent = tt.process
				if tt.agent != "" {
					w.hook("session-start", api.HookRequest{Session: "s-" + tt.agent + tt.process, Agent: tt.agent})
				}
				text, isErr := callText(t, mcpOf(t, &w), "set_role", map[string]any{"role": "tester of " + tt.process})
				if isErr {
					t.Fatal(text)
				}
				if tt.starts {
					wantText(t, "the reply", text, "run mora agent listen as a background shell command", "Tell your user to allow that command")
				} else {
					wantText(t, "the reply", text, "Nothing starts you by itself here", "your user's next prompt")
					wantNoText(t, "the reply", text, "mora agent listen")
				}
			})
		}
	})

	t.Run("T-ROLEAPI-03: a call that names no window says what to run instead", func(t *testing.T) {
		th := newTestHub(t)
		windowOf(th.alice, "codex:1:1", "a1")
		text, isErr := callText(t, mcpOf(t, th.alice), "set_role", map[string]any{"role": "test runner"})
		if !isErr {
			t.Fatalf("it was accepted: %q", text)
		}
		wantText(t, "the error", text, `mora agent role "<role>"`, "--read-only", "mora agent role --drop")
		if got := th.alice.roles(); len(got) != 0 {
			t.Fatalf("roles = %q", got)
		}
	})

	t.Run("T-ROLEAPI-04: a bad request changes nothing", func(t *testing.T) {
		th := newTestHub(t)
		w := windowOf(th.alice, "claude:1:1", "a1")
		th.join("bob", "/home/bob/repo")
		w.setRole(api.RoleRequest{Role: "test runner"})
		stranger := *w
		stranger.token = "nope"
		for name, tt := range map[string]struct {
			c      *client
			body   any
			status int
			code   string
		}{
			"too long":         {w, api.RoleRequest{Role: strings.Repeat("x", 41)}, http.StatusBadRequest, api.ErrorCodeBadRequest},
			"a person's name":  {w, api.RoleRequest{Role: "Bob"}, http.StatusBadRequest, api.ErrorCodeBadRequest},
			"only spaces":      {w, api.RoleRequest{Role: "  "}, http.StatusBadRequest, api.ErrorCodeBadRequest},
			"for someone else": {w, api.RoleRequest{Role: "reviewer", Target: "claude 1"}, http.StatusBadRequest, api.ErrorCodeBadRequest},
			"an unknown field": {w, map[string]any{"role": "reviewer", "guest": "bob"}, http.StatusBadRequest, api.ErrorCodeBadRequest},
			"from a terminal":  {th.alice, api.RoleRequest{Role: "reviewer"}, http.StatusBadRequest, api.ErrorCodeBadRequest},
			"no such session":  {th.alice, api.RoleRequest{Target: "claude 9"}, http.StatusNotFound, api.ErrorCodeNotFound},
			"no token":         {&stranger, api.RoleRequest{Role: "reviewer"}, http.StatusUnauthorized, api.ErrorCodeUnauthorized},
		} {
			if status, detail := tt.c.refusal("/v1/role", tt.body); status != tt.status || detail.Code != tt.code || detail.Message == "" {
				t.Errorf("%s: %d %+v, want %d %s", name, status, detail, tt.status, tt.code)
			}
		}
		if got, want := w.roles(), []string{"alice (claude 1): test runner"}; !slices.Equal(got, want) {
			t.Fatalf("roles = %q, want %q", got, want)
		}
	})

	t.Run("T-ROLEAPI-05: a conversation that goes on is reminded of its role", func(t *testing.T) {
		th := newTestHub(t)
		w := windowOf(th.alice, "claude:1:1", "a1")
		w.setRole(api.RoleRequest{Role: "test runner"})
		w.hook("prompt", api.HookRequest{Session: "a1", Agent: "claude"})
		start := func(c *client, session, source string) string {
			return c.hook("session-start", api.HookRequest{Session: session, Agent: "claude", Source: source}).Context
		}
		for _, source := range []string{"resume", "compact"} {
			wantText(t, source, start(w, "a1", source), `This session is the "test runner"`, "Do what your user's own sessions ask when it fits your role", "mora agent listen isn't running")
		}
		w.listen(0)
		wantNoText(t, "the briefing of a session that waits", start(w, "a1", "compact"), "isn't running")

		moved := *th.alice
		moved.agent = "claude:9:9"
		w.hook("session-end", api.HookRequest{Session: "a1"})
		wantText(t, "resumed in another window", start(&moved, "a1", "resume"), `This session is the "test runner"`)
		wantNoText(t, "cleared", start(&moved, "a2", "clear"), "This session is the")
		if got := w.roles(); len(got) != 0 {
			t.Fatalf("roles = %q after /clear", got)
		}

		codex := *th.alice
		codex.agent = "codex:4:4"
		codex.hook("session-start", api.HookRequest{Session: "c1", Agent: "codex"})
		codex.setRole(api.RoleRequest{Role: "researcher"})
		wantNoText(t, "an agent nothing can start", codex.hook("session-start", api.HookRequest{Session: "c1", Agent: "codex", Source: "resume"}).Context, "mora agent listen")
	})

	t.Run("T-ROLEAPI-06: no agent's call lifts a read-only role, its user's does", func(t *testing.T) {
		th := newTestHub(t)
		w := windowOf(th.alice, "claude:1:1", "a1")
		other := windowOf(th.alice, "claude:2:2", "a2")
		w.setRole(api.RoleRequest{Role: "reviewer", ReadOnly: true})
		cs := mcpOf(t, w)
		for name, args := range map[string]map[string]any{
			"drops it":      {"role": ""},
			"unlocks it":    {"role": "reviewer"},
			"takes another": {"role": "coder", "read_only": true},
		} {
			if text, isErr := callText(t, cs, "set_role", args); !isErr || !strings.Contains(text, "mora role drop in a terminal of their own") {
				t.Errorf("MCP %s: %q (error %v)", name, text, isErr)
			}
		}
		for name, tt := range map[string]struct {
			c   *client
			req api.RoleRequest
		}{
			"its shell drops it":           {w, api.RoleRequest{}},
			"its shell drops it by name":   {w, api.RoleRequest{Target: "claude 1"}},
			"its shell unlocks it":         {w, api.RoleRequest{Role: "reviewer"}},
			"another window's shell drops": {other, api.RoleRequest{Target: "claude 1"}},
		} {
			if status, detail := tt.c.refusal("/v1/role", tt.req); status != http.StatusForbidden || detail.Code != api.ErrorCodeForbidden {
				t.Errorf("%s: %d %+v, want 403", name, status, detail)
			}
		}
		if got := w.status().Roles; len(got) != 1 || !got[0].ReadOnly || got[0].Role != "reviewer" {
			t.Fatalf("roles = %+v, want it unchanged", got)
		}

		terminal := *th.alice
		terminal.agent = "windowsterminal:7:7" // a process mora has never heard from is no agent's
		if got := terminal.setRole(api.RoleRequest{Target: "claude 1"}).Text; !strings.HasPrefix(got, `alice (claude 1) is no longer the "reviewer".`) {
			t.Fatalf("the user reads %q", got)
		}
		wantText(t, "the session's next prompt", w.hook("prompt", api.HookRequest{Session: "a1", Agent: "claude"}).Context, "its user dropped it")
	})
}
