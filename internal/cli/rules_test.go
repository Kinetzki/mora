package cli

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// Sessions follow these texts to the letter, and nothing else would notice a
// name in them that no longer exists.
func TestWhatAgentsAreToldToUseExists(t *testing.T) {
	alice, _ := pair(t)
	alice.mustRun("install", "claude")
	cs := connectMCPProxy(t, alice)
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	exists := map[string]bool{}
	for _, tool := range list.Tools {
		exists[tool.Name] = true
	}
	for _, c := range commands() {
		exists["mora "+c.name] = true
	}
	for _, c := range agentCommands() {
		exists["mora agent "+c.name] = true
	}

	tool := regexp.MustCompile(`\b[a-z]+_[a-z_]+\b`)
	command := regexp.MustCompile("(?m)(?:[`\"]|: |\\d\\. |^ +)(mora (?:agent )?[a-z]+)")
	for name, text := range map[string]struct {
		text string
		must []string
	}{
		"the rule file": {readFile(t, alice.root, ".claude/rules/mora.md"),
			[]string{"start_task", "claim_scope", "release_scope", "check_workspace_intents", "message_session", "mora turn", "mora agent wait", "mora instructions", "mora init"}},
		"the MCP server's instructions": {cs.InitializeResult().Instructions,
			[]string{"start_task", "claim_scope", "release_scope", "check_workspace_intents", "message_session", "mora turn", "mora agent wait"}},
		"mora instructions": {alice.mustRun("instructions"),
			[]string{"mora agent task", "mora agent claim", "mora agent release", "mora agent message", "mora agent inbox", "mora agent wait", "mora turn", "mora status"}},
	} {
		named := map[string]bool{}
		for _, m := range tool.FindAllString(text.text, -1) {
			named[m] = true
		}
		for _, m := range command.FindAllStringSubmatch(text.text, -1) {
			named[m[1]] = true
		}
		for n := range named {
			if !exists[n] {
				t.Errorf("%s names %q, which doesn't exist", name, n)
			}
		}
		for _, n := range text.must {
			if !named[n] {
				t.Errorf("%s doesn't mention %s", name, n)
			}
		}
	}
}

func TestSessionsSeeWhatOthersWorkOn(t *testing.T) {
	alice, bob := pair(t)
	first, second := openWindow(alice, "claude:101:1", "chat-1"), openWindow(alice, "claude:102:2", "chat-2")
	callText(t, connectMCPProxy(t, first), "start_task", map[string]any{"description": "invite expiry"})
	first.edit("chat-1", "src/invite.go")

	if got := second.prompt("chat-2", "add the settings page"); !strings.Contains(got, "Call start_task") || !strings.Contains(got, `(claude 1): \"invite expiry\"`) {
		t.Fatalf("the second window's prompt adds %s", got)
	}
	got := callText(t, connectMCPProxy(t, second), "start_task", map[string]any{"description": "settings page"})
	if !strings.Contains(got, `(claude 1): "invite expiry"`) || !strings.Contains(got, "(claude 1) on main: src/invite.go") {
		t.Fatalf("start_task answers %s", got)
	}
	if got := bob.mustRun("agent", "task", "the API docs"); !strings.Contains(got, "Task recorded.\n\nWhat others are working on:\n- alice (claude 1): \"invite expiry\"\n- alice (claude 2): \"settings page\"\n") {
		t.Fatalf("mora agent task answers %s", got)
	}
	if got := openWindow(alice, "claude:103:3", "chat-3").hook("session-start", map[string]any{"session_id": "chat-3", "source": "compact"}); !strings.Contains(got, `(claude 2): \"settings page\"`) || !strings.Contains(got, `bob: \"the API docs\"`) {
		t.Fatalf("a third window starts with %s", got)
	}
}
