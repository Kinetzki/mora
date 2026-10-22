package adapters

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	in := Input{Session: p.SessionID, Cwd: p.Cwd, ToolUseID: p.ToolUseID}
	if e == PreEdit || e == PostEdit {
		if patch := patchText(p.ToolInput); patch != "" {
			in.Paths = patchPaths(patch)
		} else {
			in.Paths = pathsFromToolInput(p.ToolInput)
		}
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

// tomlSections are the markers of mora's section, then of the one vibe,
// mora's former name, wrote; those must match what vibe wrote exactly.
var tomlSections = [][2]string{
	{tomlBegin, tomlEnd},
	{"# >>> vibe-team (managed by vibe; remove with: vibe uninstall codex)", "# <<< vibe-team"},
}

// findSection locates mora's (or vibe's) marked section: text[start:end] is
// all of it, markers included.
func findSection(text string) (start, end int, found bool) {
	for _, markers := range tomlSections {
		begin := strings.Index(text, markers[0])
		if begin < 0 {
			continue
		}
		if n := strings.Index(text[begin:], markers[1]); n >= 0 {
			return begin, begin + n + len(markers[1]), true
		}
	}
	return 0, 0, false
}

func (c Codex) codexHome(env Env) string {
	if env.CodexHome != "" {
		return env.CodexHome
	}
	return filepath.Join(env.UserHome, ".codex")
}

func (c Codex) Install(env Env) ([]Change, error) {
	changes, err := writeHooks(filepath.Join(env.RepoRoot, ".codex", "hooks.json"), claudeStyleHooks(c.Name(), codexEditMatcher, codexShellMatcher, true), c.Name())
	if err != nil {
		return nil, err
	}
	block := fmt.Sprintf("[mcp_servers.%s]\nurl = %q\nhttp_headers = { \"Authorization\" = %q }\n",
		mcpServerName, strings.TrimSuffix(env.HubURL, "/")+"/mcp", "Bearer "+env.Token)
	change, err := writeManagedBlock(filepath.Join(c.codexHome(env), "config.toml"), block)
	if err != nil {
		return nil, err
	}
	changes = append(changes, change, Change{Path: "codex", Action: "in Codex, run /hooks and trust the mora hooks, or they won't run"})
	return changes, nil
}

func (c Codex) Uninstall(env Env) ([]Change, error) {
	changes, err := writeHooks(filepath.Join(env.RepoRoot, ".codex", "hooks.json"), nil, c.Name())
	if err != nil {
		return nil, err
	}
	change, err := writeManagedBlock(filepath.Join(c.codexHome(env), "config.toml"), "")
	if err != nil {
		return nil, err
	}
	return append(changes, change), nil
}

// writeManagedBlock replaces mora's marked section of a TOML file (or appends
// it), leaving everything else untouched. An empty block removes the section.
func writeManagedBlock(path, block string) (Change, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return Change{}, err
	}
	text := string(data)
	start, end, found := findSection(text)
	outside := text
	if found {
		outside = text[:start] + text[end:]
	}
	if block != "" && strings.Contains(outside, "[mcp_servers."+mcpServerName+"]") {
		return Change{}, fmt.Errorf("%s already defines [mcp_servers.%s] outside mora's section; remove it and run mora install codex again", path, mcpServerName)
	}
	var next string
	switch {
	case found && block == "":
		next = strings.TrimRight(text[:start], "\n") + "\n" + strings.TrimLeft(text[end:], "\n")
		if strings.TrimSpace(next) == "" {
			next = ""
		}
	case found:
		next = text[:start] + tomlBegin + "\n" + block + tomlEnd + text[end:]
	case block == "":
		return Change{Path: path, Action: "nothing to remove"}, nil
	default:
		sep := ""
		if text != "" && !strings.HasSuffix(text, "\n") {
			sep = "\n"
		}
		next = text + sep + "\n" + tomlBegin + "\n" + block + tomlEnd + "\n"
	}
	if next == text {
		return Change{Path: path, Action: "unchanged"}, nil
	}
	if err := writeFile(path, []byte(next), len(data) > 0); err != nil {
		return Change{}, err
	}
	if block == "" {
		return Change{Path: path, Action: "removed MCP server " + mcpServerName}, nil
	}
	return Change{Path: path, Action: "set MCP server " + mcpServerName}, nil
}
