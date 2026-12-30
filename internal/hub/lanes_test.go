package hub

import (
	"net/http"
	"strings"
	"testing"

	"mora/internal/api"
)

func TestLaneEndpoints(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	bob := th.join("bob", "/home/bob/repo")
	ask := func(c *client, req api.LaneRequest) api.LaneResponse {
		t.Helper()
		var resp api.LaneResponse
		if s := c.do(http.MethodPost, "/v1/lane", req, &resp); s != http.StatusOK {
			t.Fatalf("%+v: status %d", req, s)
		}
		return resp
	}
	first := ask(one, api.LaneRequest{Lane: "rust", What: "cargo test"})
	if first.State != api.LaneYours || first.Now.Instance != "claude 1" {
		t.Fatalf("the first: %+v", first)
	}
	second := ask(two, api.LaneRequest{Lane: "rust", What: "cargo clippy"})
	if second.State != api.LaneWaiting || second.Ahead != 1 || second.Now.What != "cargo test" {
		t.Fatalf("the second: %+v", second)
	}
	terminal := *th.alice // a program the hub has never heard of
	terminal.agent = "code:9:9"
	if got := ask(&terminal, api.LaneRequest{Lane: "gpu", Hold: true}); got.Now.Instance != "" {
		t.Fatalf("from the user's own terminal: %+v", got)
	}

	ask(two, api.LaneRequest{Lane: "ui", What: "npm test"})
	ask(one, api.LaneRequest{Lane: "ui", What: "npm test", Within: []string{"rust"}})
	for name, tt := range map[string]struct {
		c      *client
		path   string
		body   any
		status int
		code   string
	}{
		"two that would wait for each other": {two, "/v1/lane", api.LaneRequest{Lane: "rust", Within: []string{"ui"}}, http.StatusConflict, api.ErrorCodeConflict},
		"a bad name":                         {one, "/v1/lane", api.LaneRequest{Lane: "a;b"}, http.StatusBadRequest, api.ErrorCodeBadRequest},
		"a turn it doesn't have":             {two, "/v1/lane/leave", api.LaneLeaveRequest{Lane: "gpu"}, http.StatusNotFound, api.ErrorCodeNotFound},
		"someone else's lane":                {bob, "/v1/lane/leave", api.LaneLeaveRequest{Lane: "rust", Ticket: first.Ticket}, http.StatusNotFound, api.ErrorCodeNotFound},
		"an unknown field":                   {one, "/v1/lane", map[string]any{"lane": "rust", "priority": 1}, http.StatusBadRequest, api.ErrorCodeBadRequest},
	} {
		if status, detail := tt.c.refusal(tt.path, tt.body); status != tt.status || detail.Code != tt.code {
			t.Errorf("%s: %d %+v, want %d %s", name, status, detail, tt.status, tt.code)
		}
	}

	run := &api.LaneRun{Exit: 1, TookSecs: 125, Head: "6692a0f", Uncommitted: 2, Changed: []string{"src/a.rs"}}
	if s := one.do(http.MethodPost, "/v1/lane/leave", api.LaneLeaveRequest{Lane: "rust", Ticket: first.Ticket, Run: run}, nil); s != http.StatusOK {
		t.Fatalf("leaving: %d", s)
	}
	if got := ask(two, api.LaneRequest{Lane: "rust", Ticket: second.Ticket}); got.State != api.LaneYours {
		t.Fatalf("the second, once the first left: %+v", got)
	}

	if got := bob.status().Lanes; len(got) != 0 {
		t.Fatalf("bob sees alice's lanes: %+v", got)
	}
	brief := one.board("a1")
	wantText(t, "the board", brief,
		"Run the command as mora turn <lane> -- <command>, in the background if others may be ahead",
		`- gpu: your user has it for something, under a minute so far`,
		`- rust: claude 2 runs "cargo clippy", under a minute so far. Last run, under a minute ago by claude 1: "cargo test", failed with exit code 1 after 2m, on 6692a0f with 2 uncommitted files. Changed while it ran, so it may have seen an older version: src/a.rs`,
		`- ui: claude 2 runs "npm test", under a minute so far; 1 waiting`)
	if got := bob.hook("session-start", api.HookRequest{Session: "b1", Agent: "claude", Branch: "main"}).Context; strings.Contains(got, "rust:") || !strings.Contains(got, "mora turn <lane>") {
		t.Fatalf("bob's briefing: %s", got)
	}
}
