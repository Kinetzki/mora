package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
	"mora/internal/hub"
)

// aFewSeconds is how old a message is that was sent just now, on a busy machine too.
var aFewSeconds = regexp.MustCompile(`\(\d+s ago`)

func inbox(p *person) string {
	return aFewSeconds.ReplaceAllString(p.mustRun("agent", "inbox"), "(just now")
}

// Agents that only have a shell send and read messages with these commands.
func TestMessageCommands(t *testing.T) {
	alice, bob := pair(t)
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")

	if out := bob.mustRun("agent", "message", "alice", "I", "need Foo()", "to stay"); !strings.Contains(out, "left for alice") || !strings.Contains(out, "don't wait for an answer") {
		t.Fatalf("message = %q", out)
	}
	bob.mustRun("agent", "message", "--holder-of", "src/a.go", "or tell me its new name")
	out := inbox(alice)
	if !strings.Contains(out, "bob (just now): I need Foo() to stay\n") || !strings.Contains(out, "bob (just now, about src/a.go): or tell me its new name\n") || !strings.Contains(out, "ask your user") {
		t.Fatalf("inbox = %q", out)
	}
	if out := alice.mustRun("agent", "inbox"); out != "No unread messages.\n" {
		t.Fatalf("read twice: %q", out)
	}

	var sent api.MessageResponse
	if err := json.Unmarshal([]byte(alice.mustRun("agent", "message", "bob", "it is Bar() now", "--json")), &sent); err != nil || len(sent.Sent) != 1 || sent.Sent[0].Name != "bob" {
		t.Fatalf("message --json: %+v, %v", sent, err)
	}
	var in api.InboxResponse
	if err := json.Unmarshal([]byte(bob.mustRun("agent", "inbox", "--json")), &in); err != nil || len(in.Messages) != 1 || in.Messages[0].Text != "it is Bar() now" {
		t.Fatalf("inbox --json: %+v, %v", in, err)
	}

	for name, tt := range map[string]struct {
		args []string
		code int
		want string
	}{
		"nothing to say":  {[]string{"message", "alice"}, ExitUsage, "what to tell them"},
		"nobody named":    {[]string{"message"}, ExitUsage, "say who it is for"},
		"only a file":     {[]string{"message", "--holder-of", "src/a.go"}, ExitUsage, "what to tell them"},
		"outside":         {[]string{"message", "--holder-of", "../x.go", "hi"}, ExitUsage, "not a file inside this clone"},
		"unknown name":    {[]string{"message", "dave", "hi"}, ExitError, `no other session here is called "dave". There is: alice`},
		"free file":       {[]string{"message", "--holder-of", "src/b.go", "hi"}, ExitError, "nobody holds src/b.go"},
		"inbox arguments": {[]string{"inbox", "--all"}, ExitUsage, "flag provided but not defined"},
	} {
		if code, _, errOut := bob.run("", append([]string{"agent"}, tt.args...)...); code != tt.code || !strings.Contains(errOut, tt.want) {
			t.Errorf("%s: exit %d, %q; want %d and %q", name, code, errOut, tt.code, tt.want)
		}
	}
	bob.mustRun("leave")
	for _, args := range [][]string{{"agent", "message", "alice", "hi"}, {"agent", "inbox"}} {
		if code, _, _ := bob.run("", args...); code != ExitNotJoined {
			t.Errorf("%v after leaving: exit %d", args, code)
		}
	}
}

// An agent with hooks can use the commands too. They act for that agent, so an
// answer comes back to its window and nobody else's terminal takes it.
func TestMessageCommandsActForTheAgentThatRunsThem(t *testing.T) {
	alice, bob := pair(t)
	window := *bob
	window.agent = "claude:4100:1"
	prompt, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": bob.root, "hook_event_name": "UserPromptSubmit"})
	if code, _, errOut := window.run(string(prompt), "hook", "claude", "prompt"); code != ExitOK {
		t.Fatalf("prompt: exit %d, %s", code, errOut)
	}

	window.mustRun("agent", "message", "alice", "which port does the API use?")
	if out := inbox(alice); !strings.Contains(out, "bob (claude 1) (just now): which port") {
		t.Fatalf("alice can't tell which window asked: %q", out)
	}
	alice.mustRun("agent", "message", "bob (claude 1)", "7420")
	if out := bob.mustRun("agent", "inbox"); out != "No unread messages.\n" {
		t.Fatalf("bob's terminal took his agent's message: %q", out)
	}
	if out := inbox(&window); !strings.Contains(out, "alice (just now): 7420") {
		t.Fatalf("the answer never reached the window that asked: %q", out)
	}
}

func TestMessagesWithAnOlderHost(t *testing.T) {
	_, bob := pair(t)
	older := hub.NewMCPServer(hub.ToolHandlers{})
	older.RemoveTools("message_session")
	mux := http.NewServeMux() // no /v1/message and no /v1/inbox
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return older },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	pointSessionAt(t, bob, srv.URL)

	const want = "the host's mora is older and can't do this yet"
	for _, args := range [][]string{{"agent", "message", "alice", "hi"}, {"agent", "inbox"}} {
		if code, _, errOut := bob.run("", args...); code != ExitError || !strings.Contains(errOut, want) {
			t.Errorf("%v: exit %d, %q", args, code, errOut)
		}
	}
	res, err := connectMCPProxy(t, bob).CallTool(context.Background(), &mcp.CallToolParams{Name: "message_session", Arguments: map[string]any{"to": "alice", "message": "hi"}})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "message_session didn't run: "+want) {
		t.Fatalf("message_session: %v, %q", err, textOf(res))
	}
}

func TestTellingYourOwnSessions(t *testing.T) {
	alice := hosted(t)
	one, two := openWindow(alice, "claude:1:1", "a1"), openWindow(alice, "claude:2:2", "a2")
	two.hook("stop", map[string]any{"session_id": "a2", "background_tasks": []any{}, "session_crons": []any{}})

	out := alice.mustRun("tell", "all", "you can restart", "the editor")
	if !strings.Contains(out, "alice (claude 1) reads it at its next step") || !strings.Contains(out, "alice (claude 2) is idle, so it reads this when you next type there") {
		t.Fatalf("mora tell: %s", out)
	}
	if got := one.edit("a1", "src/a.go"); !strings.Contains(got, "your user tells you this") || !strings.Contains(got, "you can restart the editor") {
		t.Fatalf("window 1 hears: %s", got)
	}
	if got := two.mustRun("agent", "inbox"); !strings.Contains(got, "Your user, typed in a terminal") || strings.Contains(got, "ask your user") {
		t.Fatalf("window 2's inbox: %s", got)
	}

	if code, _, errOut := one.run("", "tell", "claude 2", "the user says yes"); code != ExitError || !strings.Contains(errOut, "only a person can say something as the user") {
		t.Fatalf("an agent as the user: exit %d, %s", code, errOut)
	}
	for _, args := range [][]string{{"tell"}, {"tell", "all"}, {"tell", "all", " "}} {
		if code, _, errOut := alice.run("", args...); code != ExitUsage || !strings.Contains(errOut, "mora tell all") {
			t.Errorf("mora %q: exit %d, %s", args, code, errOut)
		}
	}
	if code, _, errOut := alice.run("", "tell", "bob", "x"); code != ExitError || !strings.Contains(errOut, "no other session here is called") {
		t.Errorf("nobody of that name: exit %d, %s", code, errOut)
	}
}
