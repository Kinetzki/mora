package adapters

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		adapter Adapter
		event   Event
		payload string
		want    Input
	}{
		{
			name: "claude edit", adapter: Claude{}, event: PreEdit,
			payload: `{"session_id":"abc-123","cwd":"/repo","hook_event_name":"PreToolUse","tool_name":"Edit","tool_use_id":"tu1","tool_input":{"file_path":"/repo/src/a.go","old_string":"x","new_string":"y"}}`,
			want:    Input{Session: "abc-123", Cwd: "/repo", ToolUseID: "tu1", Paths: []string{"/repo/src/a.go"}},
		},
		{
			name: "claude notebook", adapter: Claude{}, event: PostEdit,
			payload: `{"session_id":"s","cwd":"/repo","tool_name":"NotebookEdit","tool_input":{"notebook_path":"nb.ipynb"}}`,
			want:    Input{Session: "s", Cwd: "/repo", Paths: []string{"nb.ipynb"}},
		},
		{
			name: "claude shell has no paths", adapter: Claude{}, event: PreShell,
			payload: `{"session_id":"s","cwd":"/repo","tool_name":"Bash","tool_use_id":"tu9","tool_input":{"command":"gofmt -w ."}}`,
			want:    Input{Session: "s", Cwd: "/repo", ToolUseID: "tu9"},
		},
		{
			// agent_type alone is no subagent: claude --agent sets it in the main conversation.
			name: "claude session start says why it started", adapter: Claude{}, event: SessionStart,
			payload: `{"session_id":"s","cwd":"/repo","source":"resume","model":"x","agent_type":"y"}`,
			want:    Input{Session: "s", Cwd: "/repo", Source: "resume"},
		},
		{
			name: "claude edit from a subagent", adapter: Claude{}, event: PreEdit,
			payload: `{"session_id":"s","cwd":"/repo","tool_name":"Edit","agent_id":"a1b2","agent_type":"general-purpose","tool_input":{"file_path":"a.go"}}`,
			want:    Input{Session: "s", Cwd: "/repo", Paths: []string{"a.go"}, Subagent: true},
		},
		{
			// Captured from Claude Code 2.1.354: a command that exits 3 fires
			// PostToolUseFailure alone.
			name: "claude failed command", adapter: Claude{}, event: PostShellFailed,
			payload: `{"session_id":"s","transcript_path":"/t/s.jsonl","cwd":"/repo","permission_mode":"default","hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"sh fail.sh","description":"Run it"},"tool_use_id":"toolu_01","error":"Exit code 3\nmade.txt written","is_interrupt":false,"duration_ms":412}`,
			want:    Input{Session: "s", Cwd: "/repo", ToolUseID: "toolu_01"},
		},
		{
			// Captured from Claude Code 2.1.358: a background command ended while
			// the session was idle.
			name: "claude started by a background command", adapter: Claude{}, event: Prompt,
			payload: `{"session_id":"s","transcript_path":"/t/s.jsonl","cwd":"/repo","prompt_id":"p1","permission_mode":"default","hook_event_name":"UserPromptSubmit","prompt":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>"}`,
			want:    Input{Session: "s", Cwd: "/repo", Source: "wake"},
		},
		{
			name: "claude started by another session's message", adapter: Claude{}, event: Prompt,
			payload: `{"session_id":"s","cwd":"/repo","hook_event_name":"UserPromptSubmit","prompt":"Another Claude session sent a message:\n<cross-session-message from=\"x\">are you done?</cross-session-message>"}`,
			want:    Input{Session: "s", Cwd: "/repo", Source: "wake"},
		},
		{
			name: "claude typed prompt", adapter: Claude{}, event: Prompt,
			payload: `{"session_id":"s","cwd":"/repo","hook_event_name":"UserPromptSubmit","prompt":"what is a <task-notification>?"}`,
			want:    Input{Session: "s", Cwd: "/repo"},
		},
		{
			// Captured from Claude Code 2.1.358, like the next one.
			name: "claude finished its turn", adapter: Claude{}, event: Stop,
			payload: `{"session_id":"s","transcript_path":"/t/s.jsonl","cwd":"/repo","prompt_id":"p1","permission_mode":"default","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"done.","background_tasks":[],"session_crons":[]}`,
			want:    Input{Session: "s", Cwd: "/repo", Source: "finished"},
		},
		{
			name: "claude waits for its own command", adapter: Claude{}, event: Stop,
			payload: `{"session_id":"s","cwd":"/repo","hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"started.","background_tasks":[{"id":"b1","type":"shell","status":"running","description":"Sleep for 6 seconds in background","command":"sleep 6"}],"session_crons":[]}`,
			want:    Input{Session: "s", Cwd: "/repo"},
		},
		{
			name: "claude with a role waits for its next job", adapter: Claude{}, event: Stop,
			payload: `{"session_id":"s","cwd":"/repo","background_tasks":[{"id":"b1","type":"shell","status":"running","command":"mora agent listen"}]}`,
			want:    Input{Session: "s", Cwd: "/repo", Source: "finished"},
		},
		{
			name: "claude with a role waits for a subagent too", adapter: Claude{}, event: Stop,
			payload: `{"session_id":"s","cwd":"/repo","background_tasks":[{"id":"a1","type":"subagent","status":"running","agent_type":"Explore"},{"id":"b1","type":"shell","status":"running","command":"mora agent listen"}]}`,
			want:    Input{Session: "s", Cwd: "/repo"},
		},
		{
			name: "claude doesn't say what still runs", adapter: Claude{}, event: Stop,
			payload: `{"session_id":"s","cwd":"/repo","hook_event_name":"Stop"}`,
			want:    Input{Session: "s", Cwd: "/repo", Source: "finished"},
		},
		{
			name: "codex finished its turn", adapter: Codex{}, event: Stop,
			payload: `{"session_id":"thr_1","cwd":"/repo","hook_event_name":"Stop"}`,
			want:    Input{Session: "thr_1", Cwd: "/repo", Source: "finished"},
		},
		{
			name: "cursor finished its turn", adapter: Cursor{}, event: Stop,
			payload: `{"conversation_id":"conv-1","generation_id":"gen-1","hook_event_name":"stop","workspace_roots":["/repo"],"status":"completed"}`,
			want:    Input{Session: "conv-1", Cwd: "/repo", ToolUseID: "gen-1", Source: "finished"},
		},
		{
			name: "codex is never taken for a subagent", adapter: Codex{}, event: PreEdit,
			payload: `{"session_id":"thr_1","cwd":"/repo","tool_name":"Write","agent_id":"main","tool_input":{"file_path":"a.go"}}`,
			want:    Input{Session: "thr_1", Cwd: "/repo", Paths: []string{"a.go"}},
		},
		{
			name: "codex apply_patch", adapter: Codex{}, event: PreEdit,
			payload: `{"session_id":"thr_1","cwd":"/repo","tool_name":"apply_patch","tool_use_id":"c1","tool_input":{"command":"*** Begin Patch\n*** Update File: src/a.go\n*** Move to: src/b.go\n@@\n-x\n+y\n*** Add File: docs/new.md\n+hi\n*** Delete File: old.txt\n*** End Patch\n"}}`,
			want:    Input{Session: "thr_1", Cwd: "/repo", ToolUseID: "c1", Paths: []string{"src/a.go", "src/b.go", "docs/new.md", "old.txt"}},
		},
		{
			name: "codex patch as argv", adapter: Codex{}, event: PostEdit,
			payload: `{"session_id":"thr_1","cwd":"/repo","tool_name":"apply_patch","tool_input":{"command":["apply_patch","*** Begin Patch\r\n*** Add File: x.go\r\n+package x\r\n*** End Patch"]}}`,
			want:    Input{Session: "thr_1", Cwd: "/repo", Paths: []string{"x.go"}},
		},
		{
			name: "cursor write", adapter: Cursor{}, event: PreEdit,
			payload: `{"conversation_id":"conv-1","generation_id":"gen-1","hook_event_name":"preToolUse","workspace_roots":["/repo"],"tool_name":"Write","tool_input":{"target_file":"src/a.go"}}`,
			want:    Input{Session: "conv-1", Cwd: "/repo", ToolUseID: "gen-1", Paths: []string{"src/a.go"}},
		},
		{
			name: "cursor shell", adapter: Cursor{}, event: PreShell,
			payload: `{"conversation_id":"conv-1","generation_id":"gen-1","hook_event_name":"preToolUse","workspace_roots":["/repo"],"tool_name":"Shell","tool_use_id":"call-7","tool_input":{"command":"make gen","cwd":"/repo"}}`,
			want:    Input{Session: "conv-1", Cwd: "/repo", ToolUseID: "call-7"},
		},
		{
			name: "cursor after file edit", adapter: Cursor{}, event: PostEdit,
			payload: `{"conversation_id":"conv-1","workspace_roots":["/repo"],"file_path":"/repo/src/a.go","edits":[{"old_string":"a","new_string":"b"}]}`,
			want:    Input{Session: "conv-1", Cwd: "/repo", Paths: []string{"/repo/src/a.go"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.adapter.Parse(tt.event, []byte(tt.payload))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Parse = %+v, want %+v", got, tt.want)
			}
		})
	}
	for _, a := range All() {
		if _, err := a.Parse(PreEdit, []byte("not json")); err == nil {
			t.Errorf("%s accepted invalid JSON", a.Name())
		}
	}
}

func decodeOutput(t *testing.T, out []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("output %q is not JSON: %v", out, err)
	}
	return m
}

func TestRenderClaudeAndCodex(t *testing.T) {
	for _, a := range []Adapter{Claude{}, Codex{}} {
		t.Run(a.Name(), func(t *testing.T) {
			out, code := a.Render(PreEdit, Output{Deny: true, Reason: "held by alice"})
			spec := decodeOutput(t, out)["hookSpecificOutput"].(map[string]any)
			if code != 0 || spec["hookEventName"] != "PreToolUse" || spec["permissionDecision"] != "deny" || spec["permissionDecisionReason"] != "held by alice" {
				t.Fatalf("deny = %s (exit %d)", out, code)
			}

			out, _ = a.Render(PreEdit, Output{Context: "heads up"})
			spec = decodeOutput(t, out)["hookSpecificOutput"].(map[string]any)
			if _, decided := spec["permissionDecision"]; decided || spec["additionalContext"] != "heads up" {
				t.Fatalf("allow with context = %s; an allowed edit must not set permissionDecision", out)
			}

			if out, code := a.Render(PreEdit, Output{}); len(out) != 0 || code != 0 {
				t.Fatalf("plain allow = %q (exit %d), want no output", out, code)
			}
			for e, want := range map[Event]string{SessionStart: "SessionStart", Prompt: "UserPromptSubmit", PostEdit: "PostToolUse", PostShell: "PostToolUse", PostShellFailed: "PostToolUseFailure"} {
				out, _ := a.Render(e, Output{Context: "x"})
				if got := decodeOutput(t, out)["hookSpecificOutput"].(map[string]any)["hookEventName"]; got != want {
					t.Errorf("%s hookEventName = %v, want %s", e, got, want)
				}
			}
			if out, _ := a.Render(Stop, Output{Context: "x"}); len(out) != 0 {
				t.Errorf("stop printed %q", out)
			}
		})
	}
}

func TestRenderCursor(t *testing.T) {
	c := Cursor{}
	if m := decodeOutput(t, first(c.Render(PreEdit, Output{Deny: true, Reason: "held"}))); m["permission"] != "deny" || m["agent_message"] != "held" || m["user_message"] != "held" {
		t.Fatalf("deny = %v", m)
	}
	if m := decodeOutput(t, first(c.Render(PreEdit, Output{}))); m["permission"] != "allow" {
		t.Fatalf("allow = %v", m)
	}
	if m := decodeOutput(t, first(c.Render(SessionStart, Output{Context: "brief"}))); m["additional_context"] != "brief" {
		t.Fatalf("session start = %v", m)
	}
	if m := decodeOutput(t, first(c.Render(Prompt, Output{Context: "news"}))); m["continue"] != true || m["additional_context"] != "news" {
		t.Fatalf("prompt = %v", m)
	}
	if m := decodeOutput(t, first(c.Render(PreEdit, Output{Context: "pull first"}))); m["permission"] != "allow" || m["additional_context"] != "pull first" {
		t.Fatalf("allow with a warning = %v", m)
	}
	for _, e := range []Event{PostEdit, PostShell, PostShellFailed} {
		if m := decodeOutput(t, first(c.Render(e, Output{Context: "CONFLICT"}))); m["additional_context"] != "CONFLICT" {
			t.Fatalf("%s = %v; the agent never hears of the conflict", e, m)
		}
	}
	for _, e := range []Event{PostEdit, PostShell, Stop, SessionEnd} {
		decodeOutput(t, first(c.Render(e, Output{})))
	}
}

// Cursor drops a text over 10,000 UTF-16 units whole, and Claude Code shows the
// agent only its beginning.
func TestContextFitsTheAgentsLimit(t *testing.T) {
	agents := map[string]func(text string) string{
		"cursor": func(text string) string {
			return decodeOutput(t, first(Cursor{}.Render(SessionStart, Output{Context: text})))["additional_context"].(string)
		},
		"claude": func(text string) string {
			return decodeOutput(t, first(Claude{}.Render(SessionStart, Output{Context: text})))["hookSpecificOutput"].(map[string]any)["additionalContext"].(string)
		},
	}
	for agent, reads := range agents {
		for name, text := range map[string]string{
			"ascii":           strings.Repeat("x", 30_000),
			"surrogate pairs": strings.Repeat("\xf0\x9f\x98\x80", 9_000),
		} {
			got := reads(text)
			if n := len(utf16.Encode([]rune(got))); n > 10_000 || n < 9_900 || !strings.Contains(got, "check_workspace_intents") {
				t.Errorf("%s, %s: %d units, ending %q", agent, name, n, got[len(got)-80:])
			}
		}
		fits := strings.Repeat("\xc3\xa9", 10_000) // 20,000 bytes, 10,000 units
		if got := reads(fits); got != fits {
			t.Errorf("%s: cut a text that fits", agent)
		}
	}
}

func TestHooksCurrent(t *testing.T) {
	for _, a := range All() {
		env := testEnv(t)
		if HooksCurrent(a, env) {
			t.Errorf("%s: an unwired clone counts as current", a.Name())
		}
		if _, err := a.Install(env); err != nil {
			t.Fatal(err)
		}
		if !HooksCurrent(a, env) {
			t.Errorf("%s: not current right after installing", a.Name())
		}
		path := HookFile(a, env)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		older := strings.Replace(string(data), hookCommand(a.Name(), PostShell), hookCommand(a.Name(), Stop), 1)
		if err := os.WriteFile(path, []byte(older), 0o600); err != nil {
			t.Fatal(err)
		}
		if HooksCurrent(a, env) {
			t.Errorf("%s: a config without the post-shell hook counts as current", a.Name())
		}
	}
}

func TestRulesCurrent(t *testing.T) {
	for _, a := range All() {
		env := testEnv(t)
		if RulesCurrent(a, env) {
			t.Errorf("%s: a clone without rules counts as current", a.Name())
		}
		if _, err := a.Install(env); err != nil {
			t.Fatal(err)
		}
		if !RulesCurrent(a, env) {
			t.Errorf("%s: not current right after installing", a.Name())
		}
		path := a.rulesPath(env)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, path, strings.ReplaceAll(string(data), "\n", "\r\n"))
		if !RulesCurrent(a, env) {
			t.Errorf("%s: rules that git checked out with CRLF count as another version's", a.Name())
		}
		mustWrite(t, path, strings.Replace(string(data), "Claim before you change.", "Claim sometime.", 1))
		if RulesCurrent(a, env) {
			t.Errorf("%s: another version's rules count as current", a.Name())
		}
	}
}

func first(b []byte, _ int) []byte { return b }

func TestParseEventAndGet(t *testing.T) {
	if _, err := ParseEvent("pre-edit"); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseEvent("explode"); err == nil {
		t.Fatal("accepted an unknown event")
	}
	if a, err := Get("Claude"); err != nil || a.Name() != "claude" {
		t.Fatalf("Get = %v, %v", a, err)
	}
	if _, err := Get("vim"); err == nil {
		t.Fatal("accepted an unknown agent")
	}
}

func testEnv(t *testing.T) Env {
	return Env{RepoRoot: t.TempDir(), UserHome: t.TempDir(), HubURL: "http://192.168.1.20:7420/", Token: "tok123"}
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return decodeOutput(t, data)
}

func TestClaudeInstallKeepsForeignHooks(t *testing.T) {
	env := testEnv(t)
	settings := filepath.Join(env.RepoRoot, ".claude", "settings.local.json")
	foreign := `{"permissions":{"allow":["Bash(go test:*)"]},"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"./lint.sh"}]}]}}`
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(foreign), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	env.RunClaude = func(args ...string) (string, error) { calls = append(calls, args); return "", nil }
	env.ClaudeMCP = MCPLocal

	changes, err := Claude{}.Install(env)
	if err != nil {
		t.Fatal(err)
	}
	env.ClaudeMCP = "" // a reinstall keeps the clone's mode and must not duplicate entries
	if _, err := (Claude{}).Install(env); err != nil {
		t.Fatal(err)
	}

	root := readJSON(t, settings)
	if root["permissions"] == nil {
		t.Fatal("install dropped the user's permissions")
	}
	pre := root["hooks"].(map[string]any)["PreToolUse"].([]any)
	if len(pre) != 3 { // the user's lint hook + mora's pre-edit + pre-shell
		t.Fatalf("PreToolUse has %d groups, want 3: %v", len(pre), pre)
	}
	raw, _ := os.ReadFile(settings)
	if !strings.Contains(string(raw), `"mora hook claude pre-edit"`) || !strings.Contains(string(raw), "./lint.sh") {
		t.Fatalf("settings = %s", raw)
	}
	if strings.Contains(string(raw), "tok123") {
		t.Fatal("the token leaked into the repo's settings file")
	}
	if _, err := os.Stat(settings + ".mora-bak"); err != nil {
		t.Fatal("no backup of the original settings")
	}
	addCall := calls[len(calls)-1]
	if !slices.Contains(addCall, "Authorization: Bearer tok123") || !slices.Contains(addCall, "http://192.168.1.20:7420/mcp") || !slices.Contains(addCall, "local") {
		t.Fatalf("claude mcp add args = %v", addCall)
	}
	if len(changes) == 0 {
		t.Fatal("install reported no changes")
	}

	if _, err := (Claude{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(settings)
	if strings.Contains(string(raw), "mora hook") || !strings.Contains(string(raw), "./lint.sh") {
		t.Fatalf("after uninstall = %s", raw)
	}
}

func TestClaudeInstallWithoutCLIPrintsCommand(t *testing.T) {
	env := testEnv(t)
	env.ClaudeMCP = MCPLocal
	changes, err := Claude{}.Install(env)
	if err != nil {
		t.Fatal(err)
	}
	last := changes[len(changes)-1].Action
	if !strings.Contains(last, "claude mcp add") || strings.Contains(last, "tok123") {
		t.Fatalf("fallback = %q, want the command with the token redacted", last)
	}
}

func TestClaudeInstallProjectMCP(t *testing.T) {
	env := testEnv(t)
	mcpPath := filepath.Join(env.RepoRoot, ".mcp.json")
	settings := filepath.Join(env.RepoRoot, ".claude", "settings.local.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{"db":{"command":"db-server"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	env.RunClaude = func(args ...string) (string, error) { calls = append(calls, args); return "", nil }

	for range 2 { // a new clone gets project mode, and a reinstall keeps it
		if _, err := (Claude{}).Install(env); err != nil {
			t.Fatal(err)
		}
	}
	servers := readJSON(t, mcpPath)["mcpServers"].(map[string]any)
	if servers["db"] == nil || !isProjectMCP(servers["mora"], "mora") {
		t.Fatalf(".mcp.json servers = %v, want the team's db server and mora's", servers)
	}
	if raw, _ := os.ReadFile(mcpPath); strings.Contains(string(raw), "tok123") || strings.Contains(string(raw), "7420") {
		t.Fatalf(".mcp.json holds the hub address or token, so it can't be committed: %s", raw)
	}
	if got := readJSON(t, settings)["enabledMcpjsonServers"]; !reflect.DeepEqual(got, []any{"mora"}) {
		t.Fatalf("enabledMcpjsonServers = %v, want mora approved once", got)
	}
	for _, c := range calls {
		if slices.Contains(c, "add") {
			t.Fatalf("project mode ran claude %v", c)
		}
	}
	if len(calls) == 0 || !slices.Contains(calls[0], "remove") {
		t.Fatalf("calls = %v; an older local registration would shadow .mcp.json, so it must go", calls)
	}

	// Switching to local keeps the (possibly shared) .mcp.json but withdraws
	// this developer's approval, and later reinstalls stay local.
	env.ClaudeMCP = MCPLocal
	if _, err := (Claude{}).Install(env); err != nil {
		t.Fatal(err)
	}
	env.ClaudeMCP = ""
	if ClaudeMCPMode(env) != MCPLocal {
		t.Fatal("a clone switched to local mode reverted to project mode")
	}
	if !isProjectMCP(readJSON(t, mcpPath)["mcpServers"].(map[string]any)["mora"], "mora") {
		t.Fatal("local mode removed the .mcp.json entry teammates may share")
	}
	if !slices.Contains(calls[len(calls)-1], "add") {
		t.Fatalf("local mode didn't register the hub: %v", calls[len(calls)-1])
	}

	if _, err := (Claude{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}
	if servers := readJSON(t, mcpPath)["mcpServers"].(map[string]any); servers["mora"] != nil || servers["db"] == nil {
		t.Fatalf("after uninstall, .mcp.json servers = %v", servers)
	}
}

func TestClaudeUninstallRemovesAnMCPFileItCreated(t *testing.T) {
	env := testEnv(t)
	if _, err := (Claude{}).Install(env); err != nil {
		t.Fatal(err)
	}
	if _, err := (Claude{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(env.RepoRoot, ".mcp.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".mcp.json left behind: %v", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(env.RepoRoot, ".claude", "settings.local.json")); strings.Contains(string(raw), "enabledMcpjsonServers") {
		t.Fatalf("approval left behind: %s", raw)
	}
}

func TestClaudeRejectsAnUnknownMCPMode(t *testing.T) {
	env := testEnv(t)
	env.ClaudeMCP = "global"
	if _, err := (Claude{}).Install(env); err == nil {
		t.Fatal("accepted an unknown mode")
	}
}

func TestCodexInstall(t *testing.T) {
	env := testEnv(t)
	config := filepath.Join(env.UserHome, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	original := "model = \"gpt-5\"\n\n[mcp_servers.other]\ncommand = \"x\"\n"
	if err := os.WriteFile(config, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := (Codex{}).Install(env); err != nil {
		t.Fatal(err)
	}
	env.Token = "tok456"
	if _, err := (Codex{}).Install(env); err != nil {
		t.Fatal(err)
	}

	text, _ := os.ReadFile(config)
	if strings.Count(string(text), "[mcp_servers.mora]") != 1 || !strings.Contains(string(text), `"Bearer tok456"`) || strings.Contains(string(text), "tok123") {
		t.Fatalf("config.toml = %s", text)
	}
	if !strings.HasPrefix(string(text), original) {
		t.Fatal("install changed the user's own settings")
	}
	hooks := readJSON(t, filepath.Join(env.RepoRoot, ".codex", "hooks.json"))["hooks"].(map[string]any)
	if pre := hooks["PreToolUse"].([]any)[0].(map[string]any); pre["matcher"] != codexEditMatcher {
		t.Fatalf("codex pre-edit matcher = %v", pre["matcher"])
	}

	if _, err := (Codex{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}
	text, _ = os.ReadFile(config)
	if strings.Contains(string(text), "mora") || !strings.Contains(string(text), "[mcp_servers.other]") {
		t.Fatalf("after uninstall config.toml = %s", text)
	}
}

func TestCodexRefusesAForeignMoraServer(t *testing.T) {
	env := testEnv(t)
	config := filepath.Join(env.UserHome, ".codex", "config.toml")
	os.MkdirAll(filepath.Dir(config), 0o755)
	os.WriteFile(config, []byte("[mcp_servers.mora]\nurl = \"http://elsewhere\"\n"), 0o644)

	if _, err := (Codex{}).Install(env); err == nil {
		t.Fatal("overwrote a [mcp_servers.mora] table mora didn't write")
	}
}

func TestCodexHomeOverride(t *testing.T) {
	env := testEnv(t)
	env.CodexHome = filepath.Join(t.TempDir(), "codex-home")
	if _, err := (Codex{}).Install(env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(env.CodexHome, "config.toml")); err != nil {
		t.Fatal("CODEX_HOME was ignored")
	}
}

func TestCursorInstall(t *testing.T) {
	env := testEnv(t)
	mcpPath := filepath.Join(env.UserHome, ".cursor", "mcp.json")
	os.MkdirAll(filepath.Dir(mcpPath), 0o755)
	os.WriteFile(mcpPath, []byte(`{"mcpServers":{"github":{"command":"gh-mcp"}}}`), 0o644)

	if _, err := (Cursor{}).Install(env); err != nil {
		t.Fatal(err)
	}

	servers := readJSON(t, mcpPath)["mcpServers"].(map[string]any)
	mora := servers["mora"].(map[string]any)
	if servers["github"] == nil || mora["url"] != "http://192.168.1.20:7420/mcp" || mora["headers"].(map[string]any)["Authorization"] != "Bearer tok123" {
		t.Fatalf("mcp.json servers = %v", servers)
	}
	hooks := readJSON(t, filepath.Join(env.RepoRoot, ".cursor", "hooks.json"))
	entries := 0
	for name, list := range hooks["hooks"].(map[string]any) {
		if name == "afterFileEdit" || name == "beforeShellExecution" || name == "afterShellExecution" {
			t.Errorf("wired %s, whose output Cursor doesn't pass to the agent", name)
		}
		entries += len(list.([]any))
	}
	if hooks["version"] != float64(1) || entries != len(cursorEvents) {
		t.Fatalf("hooks.json = %v", hooks)
	}

	if _, err := (Cursor{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}
	servers = readJSON(t, mcpPath)["mcpServers"].(map[string]any)
	if servers["mora"] != nil || servers["github"] == nil {
		t.Fatalf("after uninstall servers = %v", servers)
	}
	if _, err := os.Stat(filepath.Join(env.RepoRoot, ".cursor", "hooks.json")); err == nil {
		raw, _ := os.ReadFile(filepath.Join(env.RepoRoot, ".cursor", "hooks.json"))
		if strings.Contains(string(raw), "mora hook") {
			t.Fatalf("hooks.json still has mora entries: %s", raw)
		}
	}
}

func TestInstallRefusesInvalidJSON(t *testing.T) {
	env := testEnv(t)
	settings := filepath.Join(env.RepoRoot, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(settings), 0o755)
	os.WriteFile(settings, []byte(`{"broken": `), 0o644)

	if _, err := (Claude{}).Install(env); err == nil {
		t.Fatal("overwrote a settings file it couldn't parse")
	}
	if raw, _ := os.ReadFile(settings); string(raw) != `{"broken": ` {
		t.Fatal("the unparseable file was modified")
	}
}

func TestGitHooks(t *testing.T) {
	dir := t.TempDir()
	original := "#!/bin/sh\necho mine\n"
	if err := os.WriteFile(filepath.Join(dir, "pre-commit"), []byte(original), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := InstallGitHooks(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallGitHooks(dir); err != nil { // idempotent
		t.Fatal(err)
	}

	for _, name := range GitHooks {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !strings.Contains(string(data), "mora git "+name) {
			t.Fatalf("%s = %q, %v", name, data, err)
		}
	}
	if aside, _ := os.ReadFile(filepath.Join(dir, "pre-commit.pre-mora")); string(aside) != original {
		t.Fatal("the user's pre-commit hook was not kept")
	}

	if _, err := UninstallGitHooks(dir); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "pre-commit")); string(data) != original {
		t.Fatalf("pre-commit after uninstall = %q, want the original back", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "post-commit")); err == nil {
		t.Fatal("post-commit still installed")
	}
}

// git runs pre-push with no input at all when everything is pushed already.
func TestBothPrePushHooksReadWhatGitSent(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to run git hooks with")
	}
	hooks, bin := t.TempDir(), t.TempDir()
	const repeats = "#!/bin/sh\necho \"$(basename \"$0\") $1: <$(cat; printf '>')\"\n"
	hook := filepath.Join(hooks, "pre-push")
	for _, path := range []string{hook, filepath.Join(bin, "mora")} {
		if err := os.WriteFile(path, []byte(repeats), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := InstallGitHooks(hooks); err != nil {
		t.Fatal(err)
	}

	const ref = "refs/heads/main 1111111 refs/heads/main 2222222\n"
	for _, input := range []string{"", ref, ref + ref} {
		cmd := exec.Command(shell, filepath.ToSlash(hook), "origin", "url")
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+filepath.Dir(shell)) // the mora here, not an installed one
		out, err := cmd.CombinedOutput()
		if want := "pre-push.pre-mora origin: <" + input + ">\nmora git: <" + input + ">\n"; err != nil || string(out) != want {
			t.Errorf("%q: %v, %q, want %q", input, err, out, want)
		}
	}
}

func TestHookCommandsNeverChange(t *testing.T) {
	// Codex re-asks for trust when a hook's command changes, so these strings
	// are a compatibility contract.
	if got := hookCommand("codex", PreEdit); got != "mora hook codex pre-edit" {
		t.Fatalf("hook command = %q", got)
	}
}

// writeFiles creates each file (path relative to root) with its content.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// What vibe, mora's former name, wrote is replaced, not kept beside mora's.
func TestClaudeInstallReplacesWhatVibeWrote(t *testing.T) {
	env := testEnv(t)
	writeFiles(t, env.RepoRoot, map[string]string{
		".claude/settings.local.json": `{"enabledMcpjsonServers":["db","vibe"],"hooks":{"PreToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"vibe hook claude pre-edit"}]}]}}`,
		".mcp.json":                   `{"mcpServers":{"db":{"command":"db-server"},"vibe":{"type":"stdio","command":"vibe","args":["mcp"]}}}`,
	})
	var calls [][]string
	env.RunClaude = func(args ...string) (string, error) { calls = append(calls, args); return "", nil }

	if _, err := (Claude{}).Install(env); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(env.RepoRoot, ".claude", "settings.local.json")
	if raw, _ := os.ReadFile(settings); strings.Contains(string(raw), "vibe") || !strings.Contains(string(raw), "mora hook claude pre-edit") {
		t.Fatalf("settings = %s; want vibe's hooks and approval replaced by mora's", raw)
	}
	if got := readJSON(t, settings)["enabledMcpjsonServers"]; !reflect.DeepEqual(got, []any{"db", "mora"}) {
		t.Fatalf("enabledMcpjsonServers = %v", got)
	}
	servers := readJSON(t, filepath.Join(env.RepoRoot, ".mcp.json"))["mcpServers"].(map[string]any)
	if servers["vibe"] != nil || servers["db"] == nil || !isProjectMCP(servers["mora"], "mora") {
		t.Fatalf(".mcp.json servers = %v", servers)
	}
	if !slices.ContainsFunc(calls, func(c []string) bool { return slices.Equal(c, []string{"mcp", "remove", "--scope", "local", "vibe"}) }) {
		t.Fatalf("calls = %v; vibe's local registration must go too", calls)
	}
}

func TestClaudeKeepsTheModeVibeChose(t *testing.T) {
	env := testEnv(t)
	writeFiles(t, env.RepoRoot, map[string]string{
		".claude/settings.local.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"vibe hook claude stop"}]}]}}`,
	})
	if ClaudeMCPMode(env) != MCPLocal {
		t.Fatal("a clone vibe wired in local mode would switch to project mode")
	}
}

func TestCodexInstallReplacesVibesSection(t *testing.T) {
	env := testEnv(t)
	writeFiles(t, env.UserHome, map[string]string{
		".codex/config.toml": "model = \"gpt-5\"\n\n# >>> vibe-team (managed by vibe; remove with: vibe uninstall codex)\n" +
			"[mcp_servers.vibe]\nurl = \"http://192.168.1.20:7420/mcp\"\n# <<< vibe-team\n",
	})
	writeFiles(t, env.RepoRoot, map[string]string{
		".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"vibe hook codex stop"}]}]}}`,
	})

	if _, err := (Codex{}).Install(env); err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(filepath.Join(env.UserHome, ".codex", "config.toml"))
	if strings.Contains(string(text), "vibe") || strings.Count(string(text), "[mcp_servers.mora]") != 1 || !strings.HasPrefix(string(text), "model = \"gpt-5\"\n") {
		t.Fatalf("config.toml = %s", text)
	}
	if raw, _ := os.ReadFile(filepath.Join(env.RepoRoot, ".codex", "hooks.json")); strings.Contains(string(raw), "vibe hook") {
		t.Fatalf("hooks.json kept vibe's hooks: %s", raw)
	}
}

func TestCursorInstallReplacesVibesServer(t *testing.T) {
	env := testEnv(t)
	mcpPath := filepath.Join(env.UserHome, ".cursor", "mcp.json")
	writeFiles(t, env.UserHome, map[string]string{
		".cursor/mcp.json": `{"mcpServers":{"vibe":{"url":"http://192.168.1.20:7420/mcp","headers":{"Authorization":"Bearer old"}}}}`,
	})
	if _, err := (Cursor{}).Install(env); err != nil {
		t.Fatal(err)
	}
	if servers := readJSON(t, mcpPath)["mcpServers"].(map[string]any); servers["vibe"] != nil || servers["mora"] == nil {
		t.Fatalf("mcp.json servers = %v", servers)
	}

	// A server named vibe that vibe didn't write stays.
	writeFiles(t, env.UserHome, map[string]string{".cursor/mcp.json": `{"mcpServers":{"vibe":{"command":"vibe-server"}}}`})
	if _, err := (Cursor{}).Install(env); err != nil {
		t.Fatal(err)
	}
	if readJSON(t, mcpPath)["mcpServers"].(map[string]any)["vibe"] == nil {
		t.Fatal("removed someone else's vibe server")
	}
}

func TestGitHooksReplaceVibes(t *testing.T) {
	const mine = "#!/bin/sh\necho mine\n"
	const vibes = "#!/bin/sh\n# vibe-team: managed hook (vibe uninstall git removes it)\nvibe git pre-commit \"$@\" || true\n"

	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"pre-commit": vibes, "pre-commit.pre-vibe": mine})
	if _, err := InstallGitHooks(dir); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "pre-commit")); strings.Contains(string(data), "vibe") || !strings.Contains(string(data), "mora git pre-commit") {
		t.Fatalf("pre-commit = %q, want mora's hook in place of vibe's", data)
	}
	if aside, _ := os.ReadFile(filepath.Join(dir, "pre-commit.pre-mora")); string(aside) != mine {
		t.Fatal("the hook vibe set aside no longer runs")
	}

	// Uninstalling where only vibe's hook is left restores the original too.
	dir = t.TempDir()
	writeFiles(t, dir, map[string]string{"pre-commit": vibes, "pre-commit.pre-vibe": mine})
	if _, err := UninstallGitHooks(dir); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "pre-commit")); string(data) != mine {
		t.Fatalf("pre-commit after uninstall = %q, want the original back", data)
	}
}
