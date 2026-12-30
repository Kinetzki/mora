package adapters

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"mora/internal/api"
)

// Cursor is the Cursor editor's agent. Its hooks receive conversation_id and
// workspace_roots; preToolUse answers with permission and user_message, which
// is what the agent is told on a deny. Text for the agent goes in
// additional_context, which Cursor reads from sessionStart,
// beforeSubmitPrompt, preToolUse, postToolUse and postToolUseFailure only.
type Cursor struct{}

func (Cursor) Name() string { return "cursor" }

type cursorPayload struct {
	ConversationID string         `json:"conversation_id"`
	Cwd            string         `json:"cwd"`
	WorkspaceRoots []string       `json:"workspace_roots"`
	ToolUseID      string         `json:"tool_use_id"`
	GenerationID   string         `json:"generation_id"`
	ToolInput      map[string]any `json:"tool_input"`
	FilePath       string         `json:"file_path"` // afterFileEdit, which clones wired by an older mora still use
}

func (Cursor) Parse(e Event, payload []byte) (Input, error) {
	var p cursorPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return Input{}, fmt.Errorf("cursor hook payload: %w", err)
	}
	in := Input{Session: p.ConversationID, Cwd: p.Cwd, ToolUseID: p.ToolUseID}
	if in.Cwd == "" && len(p.WorkspaceRoots) > 0 {
		in.Cwd = p.WorkspaceRoots[0]
	}
	if in.ToolUseID == "" {
		in.ToolUseID = p.GenerationID // pairs before/after shell hooks of one generation
	}
	switch e {
	case PreEdit, PostEdit:
		in.Paths = pathsFromToolInput(p.ToolInput)
		if p.FilePath != "" && len(in.Paths) == 0 {
			in.Paths = []string{p.FilePath}
		}
	case Stop:
		in.Source = api.SourceFinished // nothing but its user is known to start another turn
	}
	return in, nil
}

func (Cursor) Render(e Event, out Output) ([]byte, int) {
	resp := map[string]any{}
	switch e {
	case PreEdit, PreShell:
		if out.Deny {
			return mustJSON(map[string]any{"permission": "deny", "user_message": out.Reason, "agent_message": out.Reason}), 0
		}
		resp["permission"] = "allow" // unlike in Claude Code this skips no approval: Cursor acts only on deny and ask
	case Prompt:
		resp["continue"] = true
	}
	if out.Context != "" {
		resp["additional_context"] = clipContext(out.Context)
	}
	return mustJSON(resp), 0
}

// contextLimit is the longest text an agent takes from a hook, in UTF-16 units.
// Cursor drops a longer one whole. Claude Code shows its first 2,000 characters
// and puts the rest in a file that it doesn't tell the agent to read.
const contextLimit = 10_000

func clipContext(s string) string {
	const note = "\n\n(mora cut this short: call check_workspace_intents for the rest)"
	if len(s) <= contextLimit { // bytes are never fewer than UTF-16 units
		return s
	}
	left := contextLimit - len(note)
	total, cut := 0, 0
	for i, r := range s {
		if total <= left {
			cut = i
		}
		total += utf16.RuneLen(r)
	}
	if total <= contextLimit {
		return s
	}
	return s[:cut] + note
}

// cursorEvents maps mora events to Cursor hook names and tool matchers. Edits
// and commands are reported through the generic tool hooks, because Cursor
// ignores what afterFileEdit and afterShellExecution print, and gives
// beforeShellExecution no tool_use_id to pair it with what follows.
var cursorEvents = []struct {
	event   Event
	name    string
	matcher string
	timeout int
}{
	{SessionStart, "sessionStart", "", 10},
	{Prompt, "beforeSubmitPrompt", "", 5},
	{PreEdit, "preToolUse", "Write|Delete", 5},
	{PostEdit, "postToolUse", "Write|Delete", 5},
	{PreShell, "preToolUse", "Shell", 5},
	{PostShell, "postToolUse", "Shell", 10},
	{PostShellFailed, "postToolUseFailure", "Shell", 10},
	{Stop, "stop", "", 10},
	{SessionEnd, "sessionEnd", "", 3},
}

func (c Cursor) hookConfig(env Env) (string, map[string][]any) {
	hooks := map[string][]any{}
	for _, ce := range cursorEvents {
		entry := map[string]any{"command": hookCommand(c.Name(), ce.event), "timeout": ce.timeout}
		if ce.matcher != "" {
			entry["matcher"] = ce.matcher
		}
		hooks[ce.name] = append(hooks[ce.name], entry)
	}
	return filepath.Join(env.RepoRoot, ".cursor", "hooks.json"), hooks
}

func (c Cursor) Install(env Env) ([]Change, error) {
	path, hooks := c.hookConfig(env)
	changes, err := writeCursorHooks(path, hooks, c.Name())
	if err != nil {
		return nil, err
	}
	server := map[string]any{
		"url":     strings.TrimSuffix(env.HubURL, "/") + "/mcp",
		"headers": map[string]any{"Authorization": "Bearer " + env.Token},
	}
	change, err := setJSONKey(cursorMCPPath(env), []string{"mcpServers", mcpServerName}, server)
	if err != nil {
		return nil, err
	}
	legacy, err := removeLegacyCursorMCP(cursorMCPPath(env))
	if err != nil {
		return nil, err
	}
	rules, err := writeRules(c.rulesPath(env), cursorRules())
	if err != nil {
		return nil, err
	}
	return append(append(changes, change, rules), legacy...), nil
}

func (c Cursor) Uninstall(env Env) ([]Change, error) {
	path, _ := c.hookConfig(env)
	changes, err := writeCursorHooks(path, nil, c.Name())
	if err != nil {
		return nil, err
	}
	change, err := setJSONKey(cursorMCPPath(env), []string{"mcpServers", mcpServerName}, nil)
	if err != nil {
		return nil, err
	}
	legacy, err := removeLegacyCursorMCP(cursorMCPPath(env))
	if err != nil {
		return nil, err
	}
	rules, err := removeRules(c.rulesPath(env))
	if err != nil {
		return nil, err
	}
	return append(append(changes, change, rules), legacy...), nil
}

func cursorMCPPath(env Env) string { return filepath.Join(env.UserHome, ".cursor", "mcp.json") }

// removeLegacyCursorMCP drops the server vibe, mora's former name, added to
// Cursor's mcp.json, recognised by what it wrote: a hub on the LAN, addressed
// as http://<IP>:<port>/mcp, with a bearer header. This file is the user's
// for every project, so anything else named vibe stays (another product uses
// the name), and nothing is reported when none is there.
func removeLegacyCursorMCP(path string) ([]Change, error) {
	root, _, err := readJSONObject(path)
	if err != nil {
		return nil, err
	}
	servers, _ := root["mcpServers"].(map[string]any)
	server, _ := servers[legacyName].(map[string]any)
	raw, _ := server["url"].(string)
	headers, _ := server["headers"].(map[string]any)
	auth, _ := headers["Authorization"].(string)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Path != "/mcp" || u.Port() == "" || net.ParseIP(u.Hostname()) == nil ||
		!strings.HasPrefix(auth, "Bearer ") {
		return nil, nil
	}
	change, err := setJSONKey(path, []string{"mcpServers", legacyName}, nil)
	if err != nil {
		return nil, err
	}
	change.Action = "removed MCP server " + legacyName + ", mora's former name"
	return []Change{change}, nil
}
