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
// files don't differ between them. An agent follows a rule that says when to do
// what; one that only describes mora is read and forgotten.
const ruleText = `# Work through mora

Several people, and several agent sessions each, change this repository at the same time. They see each other only through mora: who is working on what, who holds which file, whose turn it is. Use it for every task, small ones too. What you do outside it, nobody else knows about. Only a question you can answer by reading needs none of this.

## Every task

1. **Start with ` + "`start_task`" + `, before you plan.** Say in one line what you are going to do. The reply shows what the other sessions are working on and which files they hold. Plan around them. If one of them is already on your task, tell your user instead of doing it twice. Plan mode refuses ` + "`start_task`" + `: call ` + "`check_workspace_intents`" + ` there, and ` + "`start_task`" + ` when the work begins.
2. **Claim before you change.** Call ` + "`claim_scope`" + ` with every file the task will create, edit, delete or rename, also those a shell command will change. If a file is denied, nothing was claimed: claim the others and do those first, and don't write to the denied one another way.
3. **Release when you are done.** Call ` + "`release_scope`" + ` as soon as you are finished with a file, with one line on what changed. Release the last one before you start the next task.

When your user asks for something else in the same conversation, that is a new task: go back to step 1.

` + "`check_workspace_intents`" + ` shows at any time what everyone is working on. Look before you plan a larger change, when you come back to a task after a break, and when a file changed that you didn't touch. Don't guess it from ` + "`git status`" + `.

## One session, one task

- **A task** is one change whose goal fits in one sentence with no "and".
- **Split before you start.** When a request holds several tasks, split it by component or layer, so each piece has its own files. Name the pieces to your user, do the first, and leave the rest for other agent sessions they start. That is how the work runs in parallel.
- **Subagents read, they don't write.** Use subagents to search, read and review. Never give a file change to a subagent: make it in the main conversation. During a mora session a subagent's edits are blocked. If you are a subagent yourself, leave mora's tools to the conversation that started you.

## Not only for files

- **A build, a test run, an open editor**, or anything else only one session can use at a time: run it in the shell as ` + "`mora turn <name> -- <command>`" + `. It waits for its turn, runs the command and passes the turn on. Don't write a lock file, and don't arrange turns by message.
- **Telling another session something**, asking about its files, or asking for work that fits its role: ` + "`message_session`" + `. It takes a name from the board, a role, or a file someone holds.

## When you have to wait

- **For a file:** claim it. The denial says how you hear that it is free. Do what you can without it, tell your user what is left, and end your turn.
- **For another session's commit:** run ` + "`mora agent wait --committed <files>`" + ` as a background shell command, and end your turn. It ends when nobody has uncommitted changes in those files.
- **Never** sleep, ask again and again, or write a loop or a script that waits.

## When the tools are missing

- **You see only their names:** load them, then use them.
- **You have none of them:** run ` + "`mora instructions`" + ` and do the same from your shell.
- **mora says this clone is in no session:** tell your user once that ` + "`mora init`" + ` starts one. Then work without mora until it tells you something.
`

const (
	rulesBegin = "<!-- >>> mora (" + ruleMark + "; remove with: mora uninstall codex) -->"
	rulesEnd   = "<!-- <<< mora -->"
)

func wholeFileNote(agent string) string {
	return "<!-- " + ruleMark + "; remove with: mora uninstall " + agent + ". Changes here are overwritten. -->\n\n"
}

func (Claude) rulesPath(env Env) string {
	return filepath.Join(env.RepoRoot, ".claude", "rules", "mora.md")
}

func (Cursor) rulesPath(env Env) string {
	return filepath.Join(env.RepoRoot, ".cursor", "rules", "mora.mdc")
}

func (Codex) rulesPath(env Env) string { return filepath.Join(env.RepoRoot, "AGENTS.md") }

// RulesCurrent reports whether the agent's rule file in the clone holds the rules
// this version of mora writes. An update of mora alone doesn't change that file.
func RulesCurrent(a Adapter, env Env) bool {
	data, err := os.ReadFile(a.rulesPath(env))
	return err == nil && strings.Contains(strings.ReplaceAll(string(data), "\r\n", "\n"), ruleText) // git may have checked it out with CRLF
}

// claudeRules has no frontmatter: a rules file without paths loads in every
// conversation, like CLAUDE.md.
func claudeRules() string { return wholeFileNote("claude") + ruleText }

func cursorRules() string {
	return "---\ndescription: Work through mora - say what you are on, see what others are on, claim, release, take turns\nalwaysApply: true\n---\n\n" +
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
	return Change{Path: path, Action: "wrote mora's rules (no secrets, safe to commit)"}, nil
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
// A bad merge can lose one of the two markers. What follows a begin marker without
// its end can be the team's own text, so an end marker belongs to the nearest begin
// marker before it.
func (m managedBlock) find(text string) (start, end int, found bool) {
	for _, markers := range m.sections {
		for from := 0; ; {
			n := strings.Index(text[from:], markers[1])
			if n < 0 {
				break
			}
			next := from + n + len(markers[1])
			if begin := strings.LastIndex(text[from:next], markers[0]); begin >= 0 {
				return from + begin, next, true
			}
			from = next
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
