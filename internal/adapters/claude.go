package adapters

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Claude is Claude Code. Its hook payload has session_id, cwd, tool_name,
// tool_input and tool_use_id; edits carry tool_input.file_path (notebooks:
// notebook_path). Verdicts go in hookSpecificOutput on stdout with exit 0.
type Claude struct{}

func (Claude) Name() string { return "claude" }

// claudePayload is the part of a Claude Code (and Codex) hook payload vibe reads.
type claudePayload struct {
	SessionID string         `json:"session_id"`
	Cwd       string         `json:"cwd"`
	ToolName  string         `json:"tool_name"`
	ToolUseID string         `json:"tool_use_id"`
	ToolInput map[string]any `json:"tool_input"`
}

func (Claude) Parse(e Event, payload []byte) (Input, error) {
	var p claudePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return Input{}, fmt.Errorf("claude hook payload: %w", err)
	}
	in := Input{Session: p.SessionID, Cwd: p.Cwd, ToolUseID: p.ToolUseID}
	if e == PreEdit || e == PostEdit {
		in.Paths = pathsFromToolInput(p.ToolInput)
	}
	return in, nil
}

// claudeEventNames maps vibe events to the hookEventName Claude Code expects.
var claudeEventNames = map[Event]string{
	SessionStart: "SessionStart",
	Prompt:       "UserPromptSubmit",
	PreEdit:      "PreToolUse",
	PostEdit:     "PostToolUse",
	PreShell:     "PreToolUse",
	PostShell:    "PostToolUse",
}

func (Claude) Render(e Event, out Output) ([]byte, int) { return renderHookSpecific(e, out) }

// renderHookSpecific is the output shape Claude Code and Codex share. An
// allowed edit never says "allow": that would skip the user's own permission
// prompts. It only adds context.
func renderHookSpecific(e Event, out Output) ([]byte, int) {
	name, ok := claudeEventNames[e]
	if !ok {
		return nil, 0
	}
	spec := map[string]any{"hookEventName": name}
	switch {
	case out.Deny && e == PreEdit:
		spec["permissionDecision"] = "deny"
		spec["permissionDecisionReason"] = out.Reason
	case out.Context != "":
		spec["additionalContext"] = out.Context
	default:
		return nil, 0
	}
	return mustJSON(map[string]any{"hookSpecificOutput": spec}), 0
}

const (
	claudeEditMatcher  = "Edit|Write|MultiEdit|NotebookEdit"
	claudeShellMatcher = "Bash"
	mcpServerName      = "vibe"
)

// How Claude Code reaches the hub (Env.ClaudeMCP).
const (
	// MCPProject adds a server to the clone's .mcp.json that runs vibe mcp,
	// which finds the clone's session on each call. The entry is the same for
	// everyone and holds no secrets, so it is safe to commit.
	MCPProject = "project"
	// MCPLocal registers the hub's URL and token with
	// claude mcp add --scope local, kept in ~/.claude.json.
	MCPLocal = "local"
)

func (c Claude) Install(env Env) ([]Change, error) {
	mode := ClaudeMCPMode(env) // before the hooks are written: it looks at them
	if mode != MCPProject && mode != MCPLocal {
		return nil, fmt.Errorf("unknown Claude Code MCP mode %q; use %s or %s", mode, MCPProject, MCPLocal)
	}
	changes, err := writeHooks(claudeSettings(env), claudeStyleHooks(c.Name(), claudeEditMatcher, claudeShellMatcher, true), c.Name())
	if err != nil {
		return nil, err
	}
	if mode == MCPLocal {
		// A local registration takes precedence over .mcp.json, which may be
		// the team's, so that file stays; only this developer's approval goes.
		unapproved, err := approveProjectMCP(claudeSettings(env), false)
		if err != nil {
			return nil, err
		}
		return append(append(changes, unapproved), installClaudeMCP(env)...), nil
	}
	project, err := installProjectMCP(env)
	return append(changes, project...), err
}

func (c Claude) Uninstall(env Env) ([]Change, error) {
	changes, err := writeHooks(claudeSettings(env), nil, c.Name())
	if err != nil {
		return nil, err
	}
	approval, err := approveProjectMCP(claudeSettings(env), false)
	if err != nil {
		return nil, err
	}
	project, err := removeProjectMCP(projectMCPPath(env))
	if err != nil {
		return nil, err
	}
	changes = append(changes, approval, project)
	if env.RunClaude != nil {
		if _, err := env.RunClaude("mcp", "remove", "--scope", "local", mcpServerName); err == nil {
			changes = append(changes, Change{Path: "claude mcp (local scope)", Action: "removed MCP server " + mcpServerName})
		}
	}
	return changes, nil
}

func claudeSettings(env Env) string {
	return filepath.Join(env.RepoRoot, ".claude", "settings.local.json")
}

func projectMCPPath(env Env) string { return filepath.Join(env.RepoRoot, ".mcp.json") }

// ClaudeMCPMode is env.ClaudeMCP, or for "" what the clone already uses. The
// developer's own settings.local.json tells: project mode approves the vibe
// server there, and hooks wired without that approval mean a local
// registration. A clone wired for the first time gets project mode.
func ClaudeMCPMode(env Env) string {
	if env.ClaudeMCP != "" {
		return env.ClaudeMCP
	}
	data, err := os.ReadFile(claudeSettings(env))
	if err != nil {
		return MCPProject
	}
	var settings struct {
		Approved []string `json:"enabledMcpjsonServers"`
	}
	_ = json.Unmarshal(data, &settings) // a broken file fails the install itself, with a clear message
	if !slices.Contains(settings.Approved, mcpServerName) && strings.Contains(string(data), commandPrefix("claude")) {
		return MCPLocal
	}
	return MCPProject
}

// isVibeMCP reports whether a .mcp.json server entry is the one vibe writes.
func isVibeMCP(v any) bool {
	m, _ := v.(map[string]any)
	args, _ := m["args"].([]any)
	return m["command"] == "vibe" && len(args) == 1 && args[0] == "mcp"
}

// installProjectMCP points Claude Code at vibe mcp through .mcp.json and
// approves that server in the clone's own settings, so no approval prompt
// waits on it. A local registration takes precedence over .mcp.json, so an
// older one is removed.
func installProjectMCP(env Env) ([]Change, error) {
	server := map[string]any{"type": "stdio", "command": "vibe", "args": []any{"mcp"}}
	added, err := setJSONKey(projectMCPPath(env), []string{"mcpServers", mcpServerName}, server)
	if err != nil {
		return nil, err
	}
	if added.Action == "updated" {
		added.Action = "added MCP server " + mcpServerName + " (runs vibe mcp; no secrets, safe to commit)"
	}
	approved, err := approveProjectMCP(claudeSettings(env), true)
	if err != nil {
		return nil, err
	}
	changes := []Change{added, approved}
	if env.RunClaude != nil {
		if _, err := env.RunClaude("mcp", "remove", "--scope", "local", mcpServerName); err == nil {
			changes = append(changes, Change{Path: "claude mcp (local scope)", Action: "removed the older registration of " + mcpServerName})
		}
	}
	return changes, nil
}

// approveProjectMCP adds vibe to, or removes it from, enabledMcpjsonServers
// in the clone's .claude/settings.local.json, which is this developer's alone.
func approveProjectMCP(settings string, approve bool) (Change, error) {
	root, existed, err := readJSONObject(settings)
	if err != nil {
		return Change{}, err
	}
	list, _ := root["enabledMcpjsonServers"].([]any)
	list = slices.DeleteFunc(slices.Clone(list), func(v any) bool { return v == mcpServerName })
	if approve {
		list = append(list, mcpServerName)
	}
	if len(list) == 0 {
		delete(root, "enabledMcpjsonServers")
	} else {
		root["enabledMcpjsonServers"] = list
	}
	change, err := writeJSONObject(settings, root, existed)
	if err == nil && change.Action == "updated" {
		change.Action = map[bool]string{true: "approved", false: "withdrew approval of"}[approve] +
			" MCP server " + mcpServerName + " from .mcp.json"
	}
	return change, err
}

// removeProjectMCP takes vibe's entry out of .mcp.json, and the file with it
// when nothing else is left. Someone else's "vibe" server is left alone.
func removeProjectMCP(path string) (Change, error) {
	root, existed, err := readJSONObject(path)
	if err != nil {
		return Change{}, err
	}
	servers, _ := root["mcpServers"].(map[string]any)
	if !isVibeMCP(servers[mcpServerName]) {
		return Change{Path: path, Action: "nothing to remove"}, nil
	}
	delete(servers, mcpServerName)
	if len(servers) == 0 {
		delete(root, "mcpServers")
	}
	if len(root) == 0 {
		if err := os.Remove(path); err != nil {
			return Change{}, err
		}
		return Change{Path: path, Action: "removed"}, nil
	}
	return writeJSONObject(path, root, existed)
}

// installClaudeMCP registers the hub with the claude CLI at local scope, which
// lives in ~/.claude.json and is never committed. Without the CLI it returns
// the command for the user to run.
func installClaudeMCP(env Env) []Change {
	args := []string{"mcp", "add", "--transport", "http", "--scope", "local", mcpServerName,
		strings.TrimSuffix(env.HubURL, "/") + "/mcp", "--header", "Authorization: Bearer " + env.Token}
	if env.RunClaude == nil {
		return []Change{{Path: "claude mcp", Action: "claude CLI not found; run: claude " + strings.Join(redact(args), " ")}}
	}
	_, _ = env.RunClaude("mcp", "remove", "--scope", "local", mcpServerName) // replace an older registration if there is one
	if out, err := env.RunClaude(args...); err != nil {
		return []Change{{Path: "claude mcp", Action: fmt.Sprintf("failed (%v %s); run: claude %s", err, strings.TrimSpace(out), strings.Join(redact(args), " "))}}
	}
	return []Change{{Path: "claude mcp (local scope)", Action: "added MCP server " + mcpServerName}}
}

// redact hides the bearer token in commands shown to the user.
func redact(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if strings.HasPrefix(a, "Authorization: Bearer ") {
			a = `"Authorization: Bearer <token from vibe whoami --token>"`
		}
		out[i] = a
	}
	return out
}

// claudeStyleHooks builds the hooks section Claude Code and Codex share.
// withShell adds the shell before/after hooks that catch formatter and codegen edits.
func claudeStyleHooks(agent, editMatcher, shellMatcher string, withShell bool) map[string][]any {
	entry := func(e Event, matcher string, timeout int) any {
		group := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hookCommand(agent, e), "timeout": timeout}}}
		if matcher != "" {
			group["matcher"] = matcher
		}
		return group
	}
	hooks := map[string][]any{
		"SessionStart":     {entry(SessionStart, "", 10)},
		"UserPromptSubmit": {entry(Prompt, "", 5)},
		"PreToolUse":       {entry(PreEdit, editMatcher, 5)},
		"PostToolUse":      {entry(PostEdit, editMatcher, 5)},
		"Stop":             {entry(Stop, "", 10)},
		"SessionEnd":       {entry(SessionEnd, "", 3)},
	}
	if withShell {
		hooks["PreToolUse"] = append(hooks["PreToolUse"], entry(PreShell, shellMatcher, 5))
		hooks["PostToolUse"] = append(hooks["PostToolUse"], entry(PostShell, shellMatcher, 10))
	}
	return hooks
}
