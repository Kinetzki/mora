package adapters

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
)

// Cursor is the Cursor editor's agent. Its hooks receive conversation_id and
// workspace_roots; preToolUse answers with permission and agent_message.
// The field naming the file in a Write tool call is undocumented (verify),
// so several candidate fields are read.
type Cursor struct{}

func (Cursor) Name() string { return "cursor" }

type cursorPayload struct {
	ConversationID string         `json:"conversation_id"`
	Cwd            string         `json:"cwd"`
	WorkspaceRoots []string       `json:"workspace_roots"`
	ToolUseID      string         `json:"tool_use_id"`
	GenerationID   string         `json:"generation_id"`
	ToolInput      map[string]any `json:"tool_input"`
	FilePath       string         `json:"file_path"` // afterFileEdit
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
	if e == PreEdit || e == PostEdit {
		in.Paths = pathsFromToolInput(p.ToolInput)
		if p.FilePath != "" && len(in.Paths) == 0 {
			in.Paths = []string{p.FilePath}
		}
	}
	return in, nil
}

func (Cursor) Render(e Event, out Output) ([]byte, int) {
	switch e {
	case PreEdit:
		if out.Deny {
			return mustJSON(map[string]any{"permission": "deny", "user_message": out.Reason, "agent_message": out.Reason}), 0
		}
		return mustJSON(map[string]any{"permission": "allow"}), 0
	case PreShell:
		return mustJSON(map[string]any{"permission": "allow"}), 0
	case SessionStart:
		if out.Context != "" {
			return mustJSON(map[string]any{"additional_context": out.Context}), 0
		}
	case Prompt:
		return mustJSON(map[string]any{"continue": true}), 0
	}
	return []byte("{}"), 0
}

// cursorEvents maps mora events to Cursor hook names and tool matchers.
var cursorEvents = []struct {
	event   Event
	name    string
	matcher string
	timeout int
}{
	{SessionStart, "sessionStart", "", 10},
	{Prompt, "beforeSubmitPrompt", "", 5},
	{PreEdit, "preToolUse", "Write|Delete", 5},
	{PostEdit, "afterFileEdit", "", 5},
	{PreShell, "beforeShellExecution", "", 5},
	{PostShell, "afterShellExecution", "", 10},
	{Stop, "stop", "", 10},
	{SessionEnd, "sessionEnd", "", 3},
}

func (c Cursor) Install(env Env) ([]Change, error) {
	hooks := map[string][]any{}
	for _, ce := range cursorEvents {
		entry := map[string]any{"command": hookCommand(c.Name(), ce.event), "timeout": ce.timeout}
		if ce.matcher != "" {
			entry["matcher"] = ce.matcher
		}
		hooks[ce.name] = append(hooks[ce.name], entry)
	}
	changes, err := writeCursorHooks(filepath.Join(env.RepoRoot, ".cursor", "hooks.json"), hooks, c.Name())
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
	rules, err := writeRules(cursorRulesPath(env), cursorRules())
	if err != nil {
		return nil, err
	}
	return append(append(changes, change, rules), legacy...), nil
}

func (c Cursor) Uninstall(env Env) ([]Change, error) {
	changes, err := writeCursorHooks(filepath.Join(env.RepoRoot, ".cursor", "hooks.json"), nil, c.Name())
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
	rules, err := removeRules(cursorRulesPath(env))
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
