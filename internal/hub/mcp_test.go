package hub

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
)

// bearerTransport adds the guest's token the way agents' MCP configs do, and
// the running agent's id and work tree the way mora mcp does.
type bearerTransport struct {
	token, agent, tree string
	wakes              bool
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	if b.agent != "" {
		r.Header.Set(api.AgentHeader, b.agent)
	}
	if b.tree != "" {
		r.Header.Set(api.TreeHeader, b.tree)
	}
	if b.wakes {
		r.Header.Set(api.WakesHeader, "1")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func connectMCP(t *testing.T, th *testHub, token string) (*mcp.ClientSession, error) {
	t.Helper()
	return connectMCPAs(t, th, bearerTransport{token: token})
}

func connectMCPAs(t *testing.T, th *testHub, who bearerTransport) (*mcp.ClientSession, error) {
	t.Helper()
	transport := &mcp.StreamableClientTransport{
		Endpoint:   th.srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: who},
		MaxRetries: -1,
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil).Connect(context.Background(), transport, nil)
	if err == nil {
		t.Cleanup(func() { cs.Close() })
	}
	return cs, err
}

func callText(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestMCPTools(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	alice, err := connectMCP(t, th, th.alice.token)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	bobMCP, err := connectMCP(t, th, bob.token)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	tools, err := alice.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"broadcast_plan", "check_workspace_intents", "claim_scope", "message_session", "release_scope", "set_role", "start_task"}; !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}

	text, isErr := callText(t, alice, "claim_scope", map[string]any{"paths": []string{"src/auth.ts"}, "intent": "OAuth refactor"})
	if isErr || !strings.Contains(text, "Claimed: src/auth.ts") {
		t.Fatalf("alice's claim = %q (error %v)", text, isErr)
	}

	text, _ = callText(t, bobMCP, "claim_scope", map[string]any{"paths": []string{"src/auth.ts", "src/db.ts"}, "intent": "add sessions"})
	for _, want := range []string{"nothing was claimed", "held by alice", `"OAuth refactor"`, "Not claimed because another file was blocked: src/db.ts"} {
		if !strings.Contains(text, want) {
			t.Errorf("bob's denied claim lacks %q:\n%s", want, text)
		}
	}

	text, _ = callText(t, bobMCP, "check_workspace_intents", map[string]any{})
	if !strings.Contains(text, `- alice on an unknown branch, "OAuth refactor": src/auth.ts`) {
		t.Fatalf("check_workspace_intents = %q, want alice's lease", text)
	}

	text, _ = callText(t, bobMCP, "broadcast_plan", map[string]any{"paths": []string{"src/auth.ts"}, "summary": "later"})
	if !strings.Contains(text, "Overlaps") {
		t.Fatalf("broadcast_plan = %q, want an overlap", text)
	}

	text, _ = callText(t, alice, "release_scope", map[string]any{"paths": []string{"src/auth.ts"}, "summary": "OAuth done; login() now takes a provider"})
	if !strings.Contains(text, "Released: src/auth.ts") {
		t.Fatalf("release = %q", text)
	}

	text, _ = callText(t, bobMCP, "claim_scope", map[string]any{"paths": []string{"src/auth.ts"}, "intent": "add sessions"})
	for _, want := range []string{"Claimed: src/auth.ts", "login() now takes a provider", "updates from teammates"} {
		if !strings.Contains(text, want) {
			t.Errorf("bob's second claim lacks %q:\n%s", want, text)
		}
	}

	_, isErr = callText(t, bobMCP, "claim_scope", map[string]any{"paths": []string{"../../etc/passwd"}, "intent": "x"})
	if !isErr {
		t.Fatal("an invalid path should be a tool error")
	}
}

func TestMCPReleaseNudgesToCommitAndPush(t *testing.T) {
	th := newTestHub(t)
	cs, err := connectMCP(t, th, th.alice.token)
	if err != nil {
		t.Fatal(err)
	}
	th.alice.hook("post-edit", api.HookRequest{Session: "s1", Branch: "main", Paths: []string{"src/auth.ts"}})
	callText(t, cs, "claim_scope", map[string]any{"paths": []string{"src/clean.ts"}, "intent": "look around"})

	text, _ := callText(t, cs, "release_scope", map[string]any{"paths": []string{"src/auth.ts", "src/clean.ts"}, "summary": "OAuth done"})

	if !strings.Contains(text, "Teammates can't get your changes to src/auth.ts until you commit and push them") {
		t.Fatalf("release text = %q, want a commit-and-push nudge for the edited file", text)
	}
	if strings.Contains(text, "src/clean.ts until") {
		t.Fatalf("release text = %q; a file with no changes needs no nudge", text)
	}
}

func TestMCPRequiresToken(t *testing.T) {
	th := newTestHub(t)
	if _, err := connectMCP(t, th, "not-a-token"); err == nil {
		t.Fatal("connected to MCP with a bad token")
	}
}

func TestMCPInputValidation(t *testing.T) {
	th := newTestHub(t)
	cs, err := connectMCP(t, th, th.alice.token)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "claim_scope", Arguments: map[string]any{"paths": "not-a-list"}})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatal("schema-invalid arguments were accepted")
	}
}
