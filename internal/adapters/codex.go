package adapters

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"mora/internal/api"
)

// Codex is the Codex CLI. Its hook payload matches Claude Code's shape; file
// edits arrive as tool_name "apply_patch" with the patch text in
// tool_input.command (verify). Hooks need the user's trust via /hooks.
type Codex struct{}

func (Codex) Name() string { return "codex" }

func (Codex) Parse(e Event, payload []byte) (Input, error) {
	var p claudePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return Input{}, fmt.Errorf("codex hook payload: %w", err)
	}
	// Subagent stays false: what Codex sends from a subagent isn't documented,
	// and a field it sent for every call would block every edit.
	in := Input{Session: p.SessionID, Cwd: p.Cwd, ToolUseID: p.ToolUseID, Source: p.Source}
	switch e {
	case PreEdit, PostEdit:
		if patch := patchText(p.ToolInput); patch != "" {
			in.Paths = patchPaths(patch)
		} else {
			in.Paths = pathsFromToolInput(p.ToolInput)
		}
	case Stop:
		in.Source = api.SourceFinished // nothing but its user is known to start another turn
	}
	return in, nil
}

func (Codex) Render(e Event, out Output) ([]byte, int) { return renderHookSpecific(e, out) }

// patchText finds the apply_patch body, which may be a string or an argv list.
func patchText(input map[string]any) string {
	for _, key := range []string{"command", "input", "patch"} {
		switch v := input[key].(type) {
		case string:
			if strings.Contains(v, "*** Begin Patch") {
				return v
			}
		case []any:
			for _, part := range v {
				if s, ok := part.(string); ok && strings.Contains(s, "*** Begin Patch") {
					return s
				}
			}
		}
	}
	return ""
}

// patchPaths lists every file an apply_patch envelope adds, updates, deletes
// or moves to.
func patchPaths(patch string) []string {
	var out []string
	for line := range strings.Lines(patch) {
		line = strings.TrimRight(line, "\r\n")
		for _, prefix := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
			if p, ok := strings.CutPrefix(line, prefix); ok {
				if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

const (
	codexEditMatcher  = "apply_patch|Edit|Write"
	codexShellMatcher = "Bash"
	tomlBegin         = "# >>> mora (managed by mora; remove with: mora uninstall codex)"
	tomlEnd           = "# <<< mora"
)

// codexMCP is mora's section of Codex's config.toml. Its second pair of
// markers is what vibe, mora's former name, wrote; they must match exactly.
var codexMCP = managedBlock{
	sections: [][2]string{
		{tomlBegin, tomlEnd},
		{"# >>> vibe-team (managed by vibe; remove with: vibe uninstall codex)", "# <<< vibe-team"},
	},
	what: "MCP server " + mcpServerName,
}

func (c Codex) configPath(env Env) string { return filepath.Join(c.codexHome(env), "config.toml") }

func (c Codex) codexHome(env Env) string {
	if env.CodexHome != "" {
		return env.CodexHome
	}
	return filepath.Join(env.UserHome, ".codex")
}

func (c Codex) hookConfig(env Env) (string, map[string][]any) {
	return filepath.Join(env.RepoRoot, ".codex", "hooks.json"), claudeStyleHooks(c.Name(), codexEditMatcher, codexShellMatcher)
}

func (c Codex) Install(env Env) ([]Change, error) {
	path, hooks := c.hookConfig(env)
	changes, err := writeHooks(path, hooks, c.Name())
	if err != nil {
		return nil, err
	}
	block := fmt.Sprintf("[mcp_servers.%s]\nurl = %q\nhttp_headers = { \"Authorization\" = %q }\n",
		mcpServerName, strings.TrimSuffix(env.HubURL, "/")+"/mcp", "Bearer "+env.Token)
	change, err := codexMCP.write(c.configPath(env), block, func(outside string) error {
		if strings.Contains(outside, "[mcp_servers."+mcpServerName+"]") {
			return fmt.Errorf("already defines [mcp_servers.%s] outside mora's section; remove it and run mora install codex again", mcpServerName)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	rules, err := agentsRules.write(codexRulesPath(env), ruleText, nil)
	if err != nil {
		return nil, err
	}
	if rules.Action != "unchanged" {
		rules.Action += " (no secrets, safe to commit)"
	}
	changes = append(changes, change, rules, Change{Path: "codex", Action: "in Codex, run /hooks and trust the mora hooks, or they won't run"})
	return changes, nil
}

func (c Codex) Uninstall(env Env) ([]Change, error) {
	path, _ := c.hookConfig(env)
	changes, err := writeHooks(path, nil, c.Name())
	if err != nil {
		return nil, err
	}
	change, err := codexMCP.write(c.configPath(env), "", nil)
	if err != nil {
		return nil, err
	}
	rules, err := agentsRules.write(codexRulesPath(env), "", nil)
	if err != nil {
		return nil, err
	}
	return append(changes, change, rules), nil
}
