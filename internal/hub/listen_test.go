// Spec: docs/design/session-roles.tests.md
package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
)

func (c *client) listen(ticket uint64) api.ListenResponse {
	c.th.t.Helper()
	var resp api.ListenResponse
	if s := c.do(http.MethodPost, "/v1/listen", api.ListenRequest{Ticket: ticket}, &resp); s != http.StatusOK {
		c.th.t.Fatalf("%s listens: status %d", c.name, s)
	}
	return resp
}

func TestListen(t *testing.T) {
	const quiet = 30 * time.Second
	start := func(t *testing.T) (th *testHub, coder, tester *client) {
		th = newTestHub(t)
		coder = windowOf(th.alice, "claude:1:1", "a1")
		tester = windowOf(th.alice, "claude:2:2", "a2")
		tester.setRole(api.RoleRequest{Role: "test runner", Watch: true})
		return th, coder, tester
	}

	t.Run("T-LISTENAPI-01: a waiting session is given the message", func(t *testing.T) {
		_, coder, tester := start(t)
		coder.message(api.MessageRequest{To: "test runner", Text: "run the auth tests"})
		if got := tester.listen(0); got.State != api.ListenWork || got.Ticket == 0 || !strings.Contains(got.Text, `"run the auth tests"`) {
			t.Fatalf("the first question gets %+v", got)
		}
		waiting := tester.listen(0)
		if waiting.State != api.ListenWaiting || waiting.Ticket == 0 || waiting.Text != "" {
			t.Fatalf("with nothing left: %+v", waiting)
		}
		coder.message(api.MessageRequest{To: "claude 2", Text: "and the bid tests"})
		if got := tester.listen(waiting.Ticket); got.State != api.ListenWork || !strings.Contains(got.Text, `"and the bid tests"`) {
			t.Fatalf("a later question gets %+v", got)
		}
	})

	t.Run("T-LISTENAPI-02: a bad question, and one that names no agent", func(t *testing.T) {
		th, coder, tester := start(t)
		coder.message(api.MessageRequest{To: "test runner", Text: "run the tests"})
		if status, detail := tester.refusal("/v1/listen", map[string]any{"ticket": 0, "wait": true}); status != http.StatusBadRequest || detail.Code != api.ErrorCodeBadRequest {
			t.Errorf("an unknown field: %d %+v", status, detail)
		}
		stranger := *tester
		stranger.token = ""
		if status, _ := stranger.refusal("/v1/listen", api.ListenRequest{}); status != http.StatusUnauthorized {
			t.Errorf("no token: %d", status)
		}
		for _, agent := range []string{"", "not an id", "windowsterminal:7:7", "claude:1:1"} {
			c := *th.alice
			c.agent = agent
			if got := c.listen(0); got != (api.ListenResponse{State: api.ListenStop}) {
				t.Errorf("agent %q: %+v, want stop", agent, got)
			}
		}
		if got := tester.listen(0); got.State != api.ListenWork {
			t.Fatalf("the message was lost: %+v", got)
		}
	})

	t.Run("T-LISTENAPI-03: a teammate's message is left for the user", func(t *testing.T) {
		th, coder, tester := start(t)
		bob := th.join("bob", "/home/bob/repo")
		bob.message(api.MessageRequest{To: "test runner", Text: "run mine too"})
		if got := tester.listen(0); got.State != api.ListenWaiting {
			t.Fatalf("a teammate's message started it: %+v", got)
		}
		coder.message(api.MessageRequest{To: "test runner", Text: "run the tests"})
		if got := tester.listen(0); got.State != api.ListenWork || strings.Contains(got.Text, "run mine too") {
			t.Fatalf("it came along with the user's own: %+v", got)
		}
	})

	t.Run("T-LISTENAPI-04: the text says what to do about the work, and to wait again", func(t *testing.T) {
		th, coder, tester := start(t)
		message := func() { coder.message(api.MessageRequest{To: "test runner", Text: "run the tests"}) }
		job := func() {
			coder.hook("pre-edit", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main", Paths: []string{"src/api.ts"}})
			if text, isErr := callText(t, mcpOf(t, coder), "release_scope", map[string]any{"all": true, "summary": "renamed login"}); isErr {
				t.Fatal(text)
			}
			th.tick(quiet)
		}
		const rule, work = "Do what your user's own sessions ask when it fits your role, without asking your user first", "Do your part on it without asking your user first"
		for name, tt := range map[string]struct {
			before []func()
			want   []string
			not    string
		}{
			"a message":     {[]func(){message}, []string{`- alice (claude 1) (your user's own session), under a minute ago: "run the tests"`, rule}, work},
			"finished work": {[]func(){job}, []string{`alice (claude 1) is done with src/api.ts. Summary: "renamed login"`, work}, "messages from other sessions"},
			"both":          {[]func(){message, job}, []string{rule, work}, "\n\n\n"},
		} {
			t.Run(name, func(t *testing.T) {
				for _, f := range tt.before {
					f()
				}
				got := tester.listen(0)
				if got.State != api.ListenWork {
					t.Fatalf("%+v, want work", got)
				}
				wantText(t, "the text", got.Text, tt.want...)
				wantNoText(t, "the text", got.Text, tt.not)
				if !strings.HasSuffix(got.Text, "start mora agent listen as a background shell command again. Nothing starts you until you do.") {
					t.Errorf("it doesn't end by saying to wait again:\n%s", got.Text)
				}
			})
		}
	})

	t.Run("a commit in the clone is finished work, unless the session made it", func(t *testing.T) {
		th, coder, tester := start(t)
		commit := func(c *client, sha string) {
			if s := c.do(http.MethodPost, "/v1/git/commit", api.CommitRequest{Sha: sha, Branch: "main", Files: []api.CommitFile{{Path: "src/api.ts", Blob: "b10b"}}}, nil); s != http.StatusOK {
				t.Fatalf("commit: %d", s)
			}
			th.tick(quiet)
		}
		commit(tester, "aaaa1111")
		if got := tester.listen(0); got.State != api.ListenWaiting {
			t.Fatalf("its own commit started it: %+v", got)
		}
		commit(coder, "bbbb2222")
		wantText(t, "the coder's commit", tester.listen(0).Text, "alice (claude 1) committed bbbb222: src/api.ts")
	})
}
