// Package adapters connects mora to each coding agent: it parses the JSON an
// agent's hook sends, renders mora's verdict in the shape that agent expects,
// and installs or removes the agent's MCP and hook configuration.
//
// Field names marked "verify" in the agent files come from documentation that
// doesn't pin them down; Phase 0 of docs/flow.md captures real payloads.
package adapters

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Event is a mora hook event. Each agent's hook config maps its own events
// and tool matchers onto these.
type Event string

const (
	SessionStart Event = "session-start"
	Prompt       Event = "prompt"
	PreEdit      Event = "pre-edit"
	PostEdit     Event = "post-edit"
	PreShell     Event = "pre-shell"
	PostShell    Event = "post-shell"
	// PostShellFailed is PostShell for agents that report a command with a
	// non-zero exit as an event of its own. It may have changed files too.
	PostShellFailed Event = "post-shell-failed"
	Stop            Event = "stop"
	// Wake fires with Stop and goes on after the turn. It starts the next one
	// once files the agent was denied are free.
	Wake       Event = "wake"
	SessionEnd Event = "session-end"
)

// Events lists every event in the order hook configs declare them.
var Events = []Event{SessionStart, Prompt, PreEdit, PostEdit, PreShell, PostShell, PostShellFailed, Stop, Wake, SessionEnd}

// ParseEvent validates an event name from the command line.
func ParseEvent(s string) (Event, error) {
	if e := Event(s); slices.Contains(Events, e) {
		return e, nil
	}
	return "", fmt.Errorf("unknown hook event %q", s)
}

// Input is what mora needs from a hook payload.
type Input struct {
	Session   string   // agent conversation id
	Cwd       string   // where the agent runs; relative paths resolve against it
	ToolUseID string   // pairs a shell command's before and after hooks
	Paths     []string // files the tool call touches, as the agent wrote them
	// Subagent is set when the tool call comes from a subagent the agent
	// spawned, which shares its parent's process and so its identity at the hub.
	Subagent bool
	// Source says what a SessionStart began with (startup, resume, clear,
	// compact), that nobody typed a Prompt (api.SourceWake), or that a Stop
	// left nothing running (api.SourceFinished).
	Source string
}

// Output is mora's verdict for the agent.
type Output struct {
	Deny    bool
	Reason  string // why the edit is blocked, for the agent and the user
	Context string // extra text the agent should read
}

// Adapter is one coding agent.
type Adapter interface {
	Name() string
	Parse(e Event, payload []byte) (Input, error)
	// Render returns what the hook prints on stdout and its exit code. mora
	// hooks only ever exit 0 or 2, because agents treat other codes as "allow".
	Render(e Event, out Output) (stdout []byte, exitCode int)
	Install(env Env) ([]Change, error)
	Uninstall(env Env) ([]Change, error)
	// hookConfig is the agent's hook file in the clone and the entries mora
	// keeps in it, by the agent's own event names.
	hookConfig(env Env) (path string, hooks map[string][]any)
	// rulesPath is the file in the clone that the agent reads standing rules from.
	rulesPath(env Env) string
}

// HookFile is where the agent's hooks are configured in the clone.
func HookFile(a Adapter, env Env) string {
	path, _ := a.hookConfig(env)
	return path
}

// HooksCurrent reports whether that file holds every hook this version of
// mora installs, as it installs them. A clone wired by an older version
// doesn't: its hooks still run, but miss what later ones cover.
func HooksCurrent(a Adapter, env Env) bool {
	path, want := a.hookConfig(env)
	root, _, err := readJSONObject(path)
	if err != nil {
		return false
	}
	have, _ := root["hooks"].(map[string]any)
	for event, entries := range want {
		list, _ := have[event].([]any)
		for _, e := range entries {
			if !slices.ContainsFunc(list, func(h any) bool { return bytes.Equal(mustJSON(h), mustJSON(e)) }) {
				return false
			}
		}
	}
	return true
}

// Env is where an install writes.
type Env struct {
	RepoRoot string // the clone, or a work tree inside it
	// ClaudeRoot is where Claude Code keeps its local settings; "" is RepoRoot.
	ClaudeRoot string
	UserHome   string // the user's home directory, for user-level agent config
	CodexHome  string // $CODEX_HOME, else UserHome/.codex
	HubURL     string
	Token      string
	// ClaudeMCP is how Claude Code reaches the hub: MCPProject or MCPLocal.
	// "" keeps what the clone already uses; a new clone gets MCPProject.
	ClaudeMCP string
	// ClaudeWake says whether a Claude Code session is started again once files
	// it was denied are free: WakeOn or WakeOff. "" keeps what the clone already
	// does; a new clone gets WakeOff, since that is for its user to choose.
	ClaudeWake string
	// RunClaude runs the claude CLI with args in the repo root; nil means
	// "not installed". Tests replace it.
	RunClaude func(args ...string) (string, error)
}

// Change is one thing an install did, for the user to see.
type Change struct {
	Path   string
	Action string
}

func (c Change) String() string { return c.Action + ": " + c.Path }

// All returns every supported agent.
func All() []Adapter { return []Adapter{Claude{}, Codex{}, Cursor{}} }

// Get returns the adapter for an agent name.
func Get(name string) (Adapter, error) {
	for _, a := range All() {
		if a.Name() == strings.ToLower(name) {
			return a, nil
		}
	}
	return nil, fmt.Errorf("unknown agent %q; use claude, codex or cursor", name)
}

// hookCommand is the command an agent runs for an event. It must never
// change between versions: Codex re-asks for trust when a hook's command does.
func hookCommand(agent string, e Event) string { return "mora hook " + agent + " " + string(e) }

// commandPrefix identifies hook entries mora manages, for clean reinstalls.
func commandPrefix(agent string) string { return "mora hook " + agent + " " }

// legacyName is what mora was called before. Its hooks, MCP servers and
// markers are recognised, so wiring a clone that vibe wired replaces what
// vibe wrote instead of running both.
const legacyName = "vibe"

func legacyCommandPrefix(agent string) string { return legacyName + " hook " + agent + " " }

// pathKeys are the tool_input fields that may name the file a tool touches.
var pathKeys = []string{"file_path", "notebook_path", "path", "target_file", "filePath", "targetFile", "target_notebook"}

func pathsFromToolInput(input map[string]any) []string {
	var out []string
	for _, k := range pathKeys {
		if p, ok := input[k].(string); ok && p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if edits, ok := input["edits"].([]any); ok { // multi-file edit tools
		for _, e := range edits {
			if m, ok := e.(map[string]any); ok {
				for _, p := range pathsFromToolInput(m) {
					if !slices.Contains(out, p) {
						out = append(out, p)
					}
				}
			}
		}
	}
	return out
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only static map/struct values reach here
	}
	return b
}
