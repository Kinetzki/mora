// Spec: docs/design/session-roles.tests.md
package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
	"mora/internal/hub"
)

type hubCall struct{ path, agent, body string }

// scriptedHub is a clone in a session with a hub that gives one reply after the
// other, and repeats the last. A *client.Error is a refusal, one without a code
// a hub that doesn't know the route, and nil a hub that hangs up.
func scriptedHub(t *testing.T, replies ...any) (p *person, calls func() []hubCall) {
	t.Helper()
	var mu sync.Mutex
	var seen []hubCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reply := replies[min(len(seen), len(replies)-1)]
		seen = append(seen, hubCall{r.URL.Path, r.Header.Get(api.AgentHeader), string(body)})
		mu.Unlock()
		switch reply := reply.(type) {
		case nil:
			panic(http.ErrAbortHandler)
		case *client.Error:
			if reply.Code == "" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(reply.Status)
			json.NewEncoder(w).Encode(api.ErrorBody{Error: api.ErrorDetail{Code: reply.Code, Message: reply.Message}})
		default:
			json.NewEncoder(w).Encode(reply)
		}
	}))
	t.Cleanup(srv.Close)

	p = emptyRepo(t)
	repo, err := gitx.Open(p.root)
	if err != nil {
		t.Fatal(err)
	}
	sess := client.ForRoot(p.home, repo.Root)
	sess.HubURL, sess.Token, sess.Name = srv.URL, "token", p.name
	if err := sess.Save(); err != nil {
		t.Fatal(err)
	}
	return p, func() []hubCall {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func TestRoleCommands(t *testing.T) {
	refused := &client.Error{Status: http.StatusForbidden, Code: api.ErrorCodeForbidden, Message: "this role is read-only"}

	t.Run("T-ROLECOMMANDS-01: an agent takes on a role and gives it up", func(t *testing.T) {
		p, calls := scriptedHub(t, api.RoleResponse{Role: "test runner", Text: "what it means"})
		p.agent = "claude:1:1"
		var want []hubCall
		for _, tt := range []struct {
			args []string
			sent string
		}{
			{[]string{"test runner"}, `{"role":"test runner"}`},
			{[]string{"test", "runner", "--about", "runs go test"}, `{"role":"test runner","about":"runs go test"}`},
			{[]string{"--read-only", "reviewer", "--watch"}, `{"role":"reviewer","readOnly":true,"watch":true}`},
			{[]string{"--drop"}, `{}`},
		} {
			want = append(want, hubCall{"/v1/role", "claude:1:1", tt.sent})
			if out := p.mustRun(append([]string{"agent", "role"}, tt.args...)...); out != "what it means\n" {
				t.Errorf("%q prints %q", tt.args, out)
			}
		}
		if got := calls(); !slices.Equal(got, want) {
			t.Errorf("sent %q\nwant %q", got, want)
		}
		var resp api.RoleResponse
		if err := json.Unmarshal([]byte(p.mustRun("agent", "role", "test runner", "--json")), &resp); err != nil || resp.Role != "test runner" {
			t.Errorf("--json: %+v, %v", resp, err)
		}

		before := len(calls())
		for _, args := range [][]string{{}, {"  "}, {"--about", "x"}, {"--drop", "test runner"}, {"--drop", "--watch"}, {"--readonly", "x"}} {
			if code, _, errOut := p.run("", append([]string{"agent", "role"}, args...)...); code != ExitUsage || errOut == "" {
				t.Errorf("%q: exit %d, %q; want a usage mistake", args, code, errOut)
			}
		}
		if after := len(calls()); after != before {
			t.Errorf("%d usage mistakes reached the hub", after-before)
		}
		locked, _ := scriptedHub(t, refused)
		if code, out, errOut := locked.run("", "agent", "role", "--drop"); code != ExitError || out != "" || !strings.Contains(errOut, refused.Message) {
			t.Errorf("a refusal: exit %d, %q, %q", code, out, errOut)
		}
	})

	t.Run("T-ROLECOMMANDS-02: dropping a role says which process asks", func(t *testing.T) {
		p, calls := scriptedHub(t, api.RoleResponse{Text: "gone"}, api.RoleResponse{Text: "gone"}, refused)
		var want []hubCall
		for _, tt := range []struct {
			agent string
			args  []string
		}{
			{"windowsterminal:7:7", []string{"claude 2"}},
			{"", []string{"alice", "(claude", "2)"}},
		} {
			p.agent = tt.agent
			want = append(want, hubCall{"/v1/role", tt.agent, `{"target":"` + strings.Join(tt.args, " ") + `"}`})
			if out := p.mustRun(append([]string{"role", "drop"}, tt.args...)...); out != "gone\n" {
				t.Errorf("from %q: %q", tt.agent, out)
			}
		}
		p.agent = "claude:1:1"
		want = append(want, hubCall{"/v1/role", "claude:1:1", `{"target":"claude 2"}`})
		if code, out, errOut := p.run("", "role", "drop", "claude 2"); code != ExitError || out != "" || !strings.Contains(errOut, refused.Message) {
			t.Errorf("from an agent's shell: exit %d, %q, %q", code, out, errOut)
		}
		for _, args := range [][]string{{"drop"}, {"test runner"}, {"dorp", "claude 2"}} {
			if code, _, errOut := p.run("", append([]string{"role"}, args...)...); code != ExitUsage || !strings.Contains(errOut, `mora role drop "claude 2"`) {
				t.Errorf("mora role %q: exit %d, %q", args, code, errOut)
			}
		}
		if got := calls(); !slices.Equal(got, want) {
			t.Errorf("sent %q\nwant %q", got, want)
		}
	})

	t.Run("T-ROLECOMMANDS-03: an older host is named as the reason", func(t *testing.T) {
		older := hub.NewMCPServer(hub.ToolHandlers{})
		older.RemoveTools("set_role")
		mux := http.NewServeMux() // no /v1/role
		mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return older },
			&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		p, _ := scriptedHub(t, nil)
		pointSessionAt(t, p, srv.URL)

		for _, args := range [][]string{{"agent", "role", "test runner"}, {"agent", "role", "--drop"}, {"role", "drop", "claude 1"}} {
			if code, _, errOut := p.run("", args...); code != ExitError || !strings.Contains(errOut, errOlderHost.Error()) {
				t.Errorf("%q: exit %d, %q", args, code, errOut)
			}
		}
		res, err := connectMCPProxy(t, p).CallTool(context.Background(), &mcp.CallToolParams{Name: "set_role", Arguments: map[string]any{"role": "test runner"}})
		if err != nil || !res.IsError || !strings.Contains(textOf(res), "set_role didn't run: "+errOlderHost.Error()) {
			t.Fatalf("set_role: %v, %q", err, textOf(res))
		}
	})

	t.Run("T-ROLECOMMANDS-04: people see each role and what its session does", func(t *testing.T) {
		st := sampleStatus()
		st.Roles = []api.Role{
			{Name: "alice", Instance: "claude 2", Agent: "claude", Role: "test runner", About: "runs go test", Watch: true, Listening: true, ForSecs: 240},
			{Name: "alice", Instance: "claude 3", Role: "fixer", Watch: true, Paused: true, ForSecs: 3900},
			{Name: "bob", Instance: "codex 1", Agent: "codex", Role: "reviewer", ReadOnly: true, ForSecs: 5},
		}
		const rows = "" +
			"  alice (claude 2)  test runner  waiting for work, watching                                       4m     runs go test\n" +
			"  alice (claude 3)  fixer        not waiting for work, watching (paused: too many starts)       1h05m  \n" +
			"  bob (codex 1)     reviewer     not waiting for work, read-only                                  5s     \n"
		p, _ := scriptedHub(t, st)
		if out := p.mustRun("role"); !strings.Contains(squeeze(out), squeeze(rows)) {
			t.Errorf("mora role:\n%s", out)
		}
		if out := p.mustRun("status"); !strings.Contains(squeeze(out), "Roles:\n"+squeeze(rows)) {
			t.Errorf("mora status:\n%s", out)
		}
		var list struct{ Roles []api.Role }
		if err := json.Unmarshal([]byte(p.mustRun("role", "--json")), &list); err != nil || !slices.Equal(list.Roles, st.Roles) {
			t.Errorf("--json: %+v, %v", list, err)
		}

		none, _ := scriptedHub(t, sampleStatus())
		if out := none.mustRun("role"); !strings.HasPrefix(out, "No session has a role.") {
			t.Errorf("mora role with none:\n%s", out)
		}
		if out := none.mustRun("status"); strings.Contains(out, "Roles:") {
			t.Errorf("mora status with none:\n%s", out)
		}
	})
}

// squeeze makes runs of spaces one, so that a test doesn't fix a table's widths.
func squeeze(s string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		b.WriteString(strings.Join(strings.Fields(line), " ") + "\n")
	}
	return b.String()
}
