package adapters

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mora/internal/api"
)

// Claude is Claude Code. Its hook payload has session_id, cwd, tool_name,
// tool_input and tool_use_id; edits carry tool_input.file_path (notebooks:
// notebook_path). Verdicts go in hookSpecificOutput on stdout with exit 0.
type Claude struct{}

func (Claude) Name() string { return "claude" }

// claudePayload is the part of a Claude Code (and Codex) hook payload mora reads.
type claudePayload struct {
	SessionID string         `json:"session_id"`
	Cwd       string         `json:"cwd"`
	ToolName  string         `json:"tool_name"`
	ToolUseID string         `json:"tool_use_id"`
	ToolInput map[string]any `json:"tool_input"`
	Source    string         `json:"source"`
	Prompt    string         `json:"prompt"`
	// AgentID is there only when the hook fires inside a subagent (or an
	// in-process teammate). agent_type is no such sign: claude --agent sets
	// it in the main conversation too.
	AgentID string `json:"agent_id"`
	// BackgroundTasks is what the agent started that still runs when its turn
	// ends, such as a shell command or a subagent. Its end starts a new turn.
	BackgroundTasks []struct {
		Command string `json:"command"` // of a shell command or a monitor
	} `json:"background_tasks"`
}

// notTyped are the beginnings of the prompts that start a turn without the user:
// a background command ended (seen in a payload of 2.1.358), or another session
// or a subagent sent a message (seen in session logs only).
var notTyped = []string{"<task-notification>", "Another Claude session sent a message:", "<cross-session-message", "<agent-message"}

func (Claude) Parse(e Event, payload []byte) (Input, error) {
	var p claudePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return Input{}, fmt.Errorf("claude hook payload: %w", err)
	}
	in := Input{Session: p.SessionID, Cwd: p.Cwd, ToolUseID: p.ToolUseID, Source: p.Source, Subagent: p.AgentID != ""}
	switch e {
	case PreEdit, PostEdit:
		in.Paths = pathsFromToolInput(p.ToolInput)
	case Prompt:
		if slices.ContainsFunc(notTyped, func(start string) bool { return strings.HasPrefix(p.Prompt, start) }) {
			in.Source = api.SourceWake
		}
	case Stop:
		in.Source = api.SourceFinished
		for _, task := range p.BackgroundTasks {
			if strings.TrimSpace(task.Command) != api.ListenCommand { // that one only waits for the next job
				in.Source = ""
			}
		}
	}
	return in, nil
}

// claudeEventNames maps mora events to the hookEventName Claude Code expects.
var claudeEventNames = map[Event]string{
	SessionStart: "SessionStart",
	Prompt:       "UserPromptSubmit",
	PreEdit:      "PreToolUse",
	PostEdit:     "PostToolUse",
	PreShell:     "PreToolUse",
	PostShell:    "PostToolUse",

	PostShellFailed: "PostToolUseFailure",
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
		spec["additionalContext"] = clipContext(out.Context)
	default:
		return nil, 0
	}
	return mustJSON(map[string]any{"hookSpecificOutput": spec}), 0
}

const (
	claudeEditMatcher = "Edit|Write|MultiEdit|NotebookEdit"
	// On Windows Claude Code also has a PowerShell tool, and a formatter or
	// Set-Content run through it edits files just as Bash does.
	claudeShellMatcher = "Bash|PowerShell"
	mcpServerName      = "mora"
)

// How Claude Code reaches the hub (Env.ClaudeMCP).
const (
	// MCPProject adds a server to the clone's .mcp.json that runs mora mcp,
	// which finds the clone's session on each call. The entry is the same for
	// everyone and holds no secrets, so it is safe to commit.
	MCPProject = "project"
	// MCPLocal registers the hub's URL and token with
	// claude mcp add --scope local, kept in ~/.claude.json.
	MCPLocal = "local"
)

// Whether idle Claude Code sessions are started again (Env.ClaudeWake).
const (
	WakeOn  = "on"
	WakeOff = "off"
)

// wakeTimeout is how many seconds an idle session waits for its files. Claude
// Code ends any hook after its timeout, 10 minutes unless it says otherwise.
const wakeTimeout = 24 * 60 * 60

func (c Claude) Install(env Env) ([]Change, error) {
	mode := ClaudeMCPMode(env) // before the hooks are written: it looks at them
	if mode != MCPProject && mode != MCPLocal {
		return nil, fmt.Errorf("unknown Claude Code MCP mode %q; use %s or %s", mode, MCPProject, MCPLocal)
	}
	if !slices.Contains([]string{"", WakeOn, WakeOff}, env.ClaudeWake) {
		return nil, fmt.Errorf("unknown Claude Code wake mode %q; use %s or %s", env.ClaudeWake, WakeOn, WakeOff)
	}
	legacy, err := removeLegacyClaude(env) // also before the hooks: it looks for vibe's
	if err != nil {
		return nil, err
	}
	path, hooks := c.hookConfig(env)
	changes, err := writeHooks(path, hooks, c.Name())
	if err != nil {
		return nil, err
	}
	rules, err := writeRules(c.rulesPath(env), claudeRules())
	if err != nil {
		return nil, err
	}
	changes = append(append(legacy, changes...), rules)
	if mode == MCPLocal {
		// A local registration takes precedence over .mcp.json, which may be
		// the team's, so that file stays; only this developer's approval goes.
		unapproved, err := approveProjectMCP(claudeSettings(env), mcpServerName, false)
		if err != nil {
			return nil, err
		}
		return append(append(changes, unapproved), installClaudeMCP(env)...), nil
	}
	project, err := installProjectMCP(env)
	return append(changes, project...), err
}

func (c Claude) Uninstall(env Env) ([]Change, error) {
	legacy, err := removeLegacyClaude(env)
	if err != nil {
		return nil, err
	}
	changes, err := writeHooks(claudeSettings(env), nil, c.Name())
	if err != nil {
		return nil, err
	}
	approval, err := approveProjectMCP(claudeSettings(env), mcpServerName, false)
	if err != nil {
		return nil, err
	}
	project, err := removeProjectMCP(projectMCPPath(env), mcpServerName)
	if err != nil {
		return nil, err
	}
	rules, err := removeRules(c.rulesPath(env))
	if err != nil {
		return nil, err
	}
	changes = append(append(legacy, changes...), approval, project, rules)
	if env.RunClaude != nil {
		if _, err := env.RunClaude("mcp", "remove", "--scope", "local", mcpServerName); err == nil {
			changes = append(changes, Change{Path: "claude mcp (local scope)", Action: "removed MCP server " + mcpServerName})
		}
	}
	return changes, nil
}

func (c Claude) hookConfig(env Env) (string, map[string][]any) {
	hooks := claudeStyleHooks(c.Name(), claudeEditMatcher, claudeShellMatcher)
	// A command that exits non-zero fires this instead of PostToolUse. Codex
	// runs PostToolUse either way.
	hooks["PostToolUseFailure"] = []any{claudeStyleHook(c.Name(), PostShellFailed, claudeShellMatcher, 10)}
	if ClaudeWakes(env) {
		// With asyncRewake the hook runs on after the turn, and its exit code 2
		// starts the next one, in an idle session too.
		hooks["Stop"] = append(hooks["Stop"], map[string]any{"hooks": []any{map[string]any{
			"type": "command", "command": hookCommand(c.Name(), Wake), "asyncRewake": true, "timeout": wakeTimeout}}})
	}
	return claudeSettings(env), hooks
}

// ClaudeWakes reports whether Claude Code sessions in the clone are started again
// once files they were denied are free: env.ClaudeWake, or for "" what the
// clone's hooks already do.
func ClaudeWakes(env Env) bool {
	if env.ClaudeWake != "" {
		return env.ClaudeWake == WakeOn
	}
	data, err := os.ReadFile(claudeSettings(env))
	return err == nil && strings.Contains(string(data), hookCommand("claude", Wake))
}

func claudeSettings(env Env) string {
	return filepath.Join(cmp.Or(env.ClaudeRoot, env.RepoRoot), ".claude", "settings.local.json")
}

func projectMCPPath(env Env) string { return filepath.Join(env.RepoRoot, ".mcp.json") }

// ClaudeMCPMode is env.ClaudeMCP, or for "" what the clone already uses. The
// developer's own settings.local.json tells: project mode approves the mora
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
	approved := slices.Contains(settings.Approved, mcpServerName) || slices.Contains(settings.Approved, legacyName)
	wired := strings.Contains(string(data), commandPrefix("claude")) || strings.Contains(string(data), legacyCommandPrefix("claude"))
	if !approved && wired {
		return MCPLocal
	}
	return MCPProject
}

// isProjectMCP reports whether a .mcp.json server entry is the one mora
// writes, or for name "vibe" the one it wrote before the rename: the server's
// own name, run as "<name> mcp".
func isProjectMCP(v any, name string) bool {
	m, _ := v.(map[string]any)
	args, _ := m["args"].([]any)
	return m["command"] == name && len(args) == 1 && args[0] == "mcp"
}

// removeLegacyClaude takes out what vibe, mora's former name, set up in a
// clone it wired: its .mcp.json server, that server's approval and its local
// registration. writeHooks replaces vibe's hooks. A clone vibe never wired
// is left alone, so a fresh install doesn't pay for this.
func removeLegacyClaude(env Env) ([]Change, error) {
	data, err := os.ReadFile(claudeSettings(env))
	if err != nil || !strings.Contains(string(data), legacyCommandPrefix("claude")) {
		return nil, nil // an unreadable file fails writeHooks, with a clear message
	}
	project, err := removeProjectMCP(projectMCPPath(env), legacyName)
	if err != nil {
		return nil, err
	}
	approval, err := approveProjectMCP(claudeSettings(env), legacyName, false)
	if err != nil {
		return nil, err
	}
	changes := []Change{project, approval}
	if env.RunClaude != nil {
		if _, err := env.RunClaude("mcp", "remove", "--scope", "local", legacyName); err == nil {
			changes = append(changes, Change{Path: "claude mcp (local scope)", Action: "removed MCP server " + legacyName + ", mora's former name"})
		}
	}
	return changes, nil
}

// installProjectMCP points Claude Code at mora mcp through .mcp.json and
// approves that server in the clone's own settings, so no approval prompt
// waits on it. A local registration takes precedence over .mcp.json, so an
// older one is removed.
func installProjectMCP(env Env) ([]Change, error) {
	server := map[string]any{"type": "stdio", "command": "mora", "args": []any{"mcp"}}
	added, err := setJSONKey(projectMCPPath(env), []string{"mcpServers", mcpServerName}, server)
	if err != nil {
		return nil, err
	}
	if added.Action == "updated" {
		added.Action = "added MCP server " + mcpServerName + " (runs mora mcp; no secrets, safe to commit)"
	}
	approved, err := approveProjectMCP(claudeSettings(env), mcpServerName, true)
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

// approveProjectMCP adds the server name to, or removes it from,
// enabledMcpjsonServers in the clone's .claude/settings.local.json, which is
// this developer's alone.
func approveProjectMCP(settings, name string, approve bool) (Change, error) {
	root, existed, err := readJSONObject(settings)
	if err != nil {
		return Change{}, err
	}
	list, _ := root["enabledMcpjsonServers"].([]any)
	list = slices.DeleteFunc(slices.Clone(list), func(v any) bool { return v == name })
	if approve {
		list = append(list, name)
	}
	if len(list) == 0 {
		delete(root, "enabledMcpjsonServers")
	} else {
		root["enabledMcpjsonServers"] = list
	}
	change, err := writeJSONObject(settings, root, existed)
	if err == nil && change.Action == "updated" {
		change.Action = map[bool]string{true: "approved", false: "withdrew approval of"}[approve] +
			" MCP server " + name + " from .mcp.json"
	}
	return change, err
}

// removeProjectMCP takes mora's (or vibe's) entry out of .mcp.json, and the
// file with it when nothing else is left. Someone else's server of that
// name is left alone.
func removeProjectMCP(path, name string) (Change, error) {
	root, existed, err := readJSONObject(path)
	if err != nil {
		return Change{}, err
	}
	servers, _ := root["mcpServers"].(map[string]any)
	if !isProjectMCP(servers[name], name) {
		return Change{Path: path, Action: "nothing to remove"}, nil
	}
	delete(servers, name)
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
			a = `"Authorization: Bearer <token from mora whoami --token>"`
		}
		out[i] = a
	}
	return out
}

// claudeStyleHook is one hook group in the shape Claude Code and Codex share.
func claudeStyleHook(agent string, e Event, matcher string, timeout int) any {
	group := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hookCommand(agent, e), "timeout": timeout}}}
	if matcher != "" {
		group["matcher"] = matcher
	}
	return group
}

// claudeStyleHooks builds the hooks section Claude Code and Codex share. The
// shell hooks catch formatter and codegen edits.
func claudeStyleHooks(agent, editMatcher, shellMatcher string) map[string][]any {
	entry := func(e Event, matcher string, timeout int) any { return claudeStyleHook(agent, e, matcher, timeout) }
	return map[string][]any{
		"SessionStart":     {entry(SessionStart, "", 10)},
		"UserPromptSubmit": {entry(Prompt, "", 5)},
		"PreToolUse":       {entry(PreEdit, editMatcher, 5), entry(PreShell, shellMatcher, 5)},
		"PostToolUse":      {entry(PostEdit, editMatcher, 5), entry(PostShell, shellMatcher, 10)},
		"Stop":             {entry(Stop, "", 10)},
		"SessionEnd":       {entry(SessionEnd, "", 3)},
	}
}
