package adapters

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Each agent reads standing rules from a file in the clone. They apply with
// or without a session, and before the agent has made a single tool call,
// which is when it decides how to split the work.

// ruleMark is in everything mora writes here; ownMarks lists it, so a
// reinstall doesn't back up mora's own text.
const ruleMark = "managed by mora"

// ruleText is the same for every agent, teammate and clone, so the committed
// files don't differ between them.
const ruleText = `# One task per session (mora)

This repository is shared through mora: several people, and several agent sessions each, work in it at the same time. Every session works on one task.

- **One session, one task.** A task is one change whose goal fits in one sentence with no "and".
- **Split before you start.** When a request holds several tasks, split it by component or layer, so each piece has its own files. Name the pieces to the user, do the first, and leave the rest for other agent sessions the user starts. That is how the work runs in parallel.
- **Say what you are on.** When the mora tools are available, call ` + "`start_task`" + ` with one line on the task before you change files, and again when the task changes (with only a shell: ` + "`mora agent task \"...\"`" + `). Release a task's files with a summary before you start the next task.
- **Subagents read, they don't write.** Use subagents to search, read and review. Never give a file change to a subagent: make it in the main conversation. During a mora session a subagent's edits are blocked.
`

const (
	rulesBegin = "<!-- >>> mora (" + ruleMark + "; remove with: mora uninstall codex) -->"
	rulesEnd   = "<!-- <<< mora -->"
)

func wholeFileNote(agent string) string {
	return "<!-- " + ruleMark + "; remove with: mora uninstall " + agent + ". Changes here are overwritten. -->\n\n"
}

func claudeRulesPath(env Env) string {
	return filepath.Join(env.RepoRoot, ".claude", "rules", "mora.md")
}

func cursorRulesPath(env Env) string {
	return filepath.Join(env.RepoRoot, ".cursor", "rules", "mora.mdc")
}

func codexRulesPath(env Env) string { return filepath.Join(env.RepoRoot, "AGENTS.md") }

// claudeRules has no frontmatter: a rules file without paths loads in every
// conversation, like CLAUDE.md.
func claudeRules() string { return wholeFileNote("claude") + ruleText }

func cursorRules() string {
	return "---\ndescription: One task per session, and subagents don't change files (mora)\nalwaysApply: true\n---\n\n" +
		wholeFileNote("cursor") + ruleText
}

var agentsRules = managedBlock{sections: [][2]string{{rulesBegin, rulesEnd}}, what: "mora's rules for agents"}

// writeRules writes a rules file that is mora's alone.
func writeRules(path, content string) (Change, error) {
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Change{}, err
	}
	if string(old) == content {
		return Change{Path: path, Action: "unchanged"}, nil
	}
	if err := writeFile(path, []byte(content), err == nil); err != nil {
		return Change{}, err
	}
	return Change{Path: path, Action: "wrote the one-task rules (no secrets, safe to commit)"}, nil
}

// removeRules deletes a rules file mora wrote. A file of that name without
// mora's mark is someone else's and stays.
func removeRules(path string) (Change, error) {
	old, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && !bytes.Contains(old, []byte(ruleMark)) {
		return Change{Path: path, Action: "nothing to remove"}, nil
	}
	if err != nil {
		return Change{}, err
	}
	if err := os.Remove(path); err != nil {
		return Change{}, err
	}
	return Change{Path: path, Action: "removed"}, nil
}

// A managedBlock is mora's part of a file someone else owns, kept between
// marker lines so that nothing outside them is touched.
type managedBlock struct {
	sections [][2]string // begin and end markers: mora's first, then older ones a write replaces
	what     string      // names the block in what install prints
}

// find locates the marked section: text[start:end] is all of it, markers included.
func (m managedBlock) find(text string) (start, end int, found bool) {
	for _, markers := range m.sections {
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

// write replaces the marked section of the file at path, or appends it. An
// empty block removes the section, and the file when nothing else is in it.
// check, if not nil, sees the text outside the section before a block is
// written and can refuse.
func (m managedBlock) write(path, block string, check func(outside string) error) (Change, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return Change{}, err
	}
	text := string(data)
	start, end, found := m.find(text)
	outside := text
	if found {
		outside = text[:start] + text[end:]
	}
	if block != "" && check != nil {
		if err := check(outside); err != nil {
			return Change{}, fmt.Errorf("%s %w", path, err)
		}
	}
	begin, finish := m.sections[0][0], m.sections[0][1]
	var next string
	switch {
	case found && block == "":
		next = strings.TrimRight(text[:start], "\n") + "\n" + strings.TrimLeft(text[end:], "\n")
		if strings.TrimSpace(next) == "" {
			if err := os.Remove(path); err != nil {
				return Change{}, err
			}
			return Change{Path: path, Action: "removed"}, nil
		}
	case found:
		next = text[:start] + begin + "\n" + block + finish + text[end:]
	case block == "":
		return Change{Path: path, Action: "nothing to remove"}, nil
	default:
		sep := ""
		if text != "" && !strings.HasSuffix(text, "\n") {
			sep = "\n"
		}
		if text != "" {
			sep += "\n"
		}
		next = text + sep + begin + "\n" + block + finish + "\n"
	}
	if next == text {
		return Change{Path: path, Action: "unchanged"}, nil
	}
	if err := writeFile(path, []byte(next), len(data) > 0); err != nil {
		return Change{}, err
	}
	if block == "" {
		return Change{Path: path, Action: "removed " + m.what}, nil
	}
	return Change{Path: path, Action: "set " + m.what}, nil
}
