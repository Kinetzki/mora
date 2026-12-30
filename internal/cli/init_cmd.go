package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"mora/internal/adapters"
	"mora/internal/client"
	"mora/internal/gitx"
)

// initAgents are the agents mora init offers, in display order.
var initAgents = []struct{ name, label string }{
	{"claude", "Claude Code"},
	{"codex", "Codex"},
	{"cursor", "Cursor"},
}

// runInit is the guided setup: host or join, name, agents, then the same
// code paths as mora host and mora join.
func runInit(ctx context.Context, env *Env, args []string) error {
	if _, err := parseFlags(newFlags(env, "init", ""), args); err != nil {
		return err
	}
	repo, _, err := openRepo(env)
	if err != nil {
		return err
	}
	if err := refuseIfJoined(ctx, env, repo); err != nil {
		return err
	}
	p := env.Prompt
	p.Intro("mora")

	last, _ := loadSavedSession(env, repo.Root) // mora host says what is wrong with one it can't read
	if last != nil {
		choice, err := p.Select(fmt.Sprintf("Your last session here never ended (its hub stopped %s ago). What do you want to do?", dur(int64(env.Now().Sub(last.SavedAt).Seconds()))), []option{
			{Label: "Go on with it", Hint: "people, files, tasks, roles and messages are kept"},
			{Label: "Something else", Hint: "host a new one, or join a teammate's"},
		}, 0)
		if err != nil {
			return canceled(p, err)
		}
		if choice == 0 {
			p.Outro("Starting its hub again…")
			return runRestart(ctx, env, nil)
		}
	}

	mode, err := p.Select("What do you want to do?", []option{
		{Label: "Host a new session", Hint: "you get an invite link to share"},
		{Label: "Join a teammate's session", Hint: "you have an invite link"},
	}, 0)
	if err != nil {
		return canceled(p, err)
	}
	if !repo.HasCommits() {
		if err := firstCommit(env, repo, p, mode == 0); err != nil {
			return canceled(p, err)
		}
	}

	var link string
	if mode == 1 {
		link, err = p.Text("Paste the invite link", "", func(s string) error {
			if s == "" {
				return errors.New("paste the link the host shared, like http://192.168.1.20:7420/j/…")
			}
			_, _, err := client.ParseInvite(s)
			return err
		})
		if err != nil {
			return canceled(p, err)
		}
	}

	name, err := p.Text("Your name", defaultName(repo), func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("teammates see this name next to the files you hold")
		}
		return nil
	})
	if err != nil {
		return canceled(p, err)
	}

	detected := detectAgents(env)
	opts := make([]option, len(initAgents))
	def := make([]bool, len(initAgents))
	for i, a := range initAgents {
		opts[i] = option{Label: a.label}
		if slices.Contains(detected, a.name) {
			opts[i].Hint, def[i] = "found on this machine", true
		}
	}
	chosen, err := p.MultiSelect("Which coding agents do you use in this repo?", "space to toggle, enter to confirm", opts, def)
	if err != nil {
		return canceled(p, err)
	}
	var agents []string
	for i, on := range chosen {
		if on {
			agents = append(agents, initAgents[i].name)
		}
	}
	agentList := "none"
	if len(agents) > 0 {
		agentList = strings.Join(agents, ",")
	}
	wiring := []string{"--name", name, "--agents", agentList}
	if slices.Contains(agents, "claude") {
		how, err := askClaudeMCP(env, p)
		if err != nil {
			return canceled(p, err)
		}
		wake, err := askClaudeWake(p)
		if err != nil {
			return canceled(p, err)
		}
		wiring = append(wiring, "--claude-mcp", how, "--claude-wake", wake)
	}

	if mode == 1 {
		p.Outro("Joining…")
		return runJoin(ctx, env, append([]string{link}, wiring...))
	}

	cross, err := p.Select("A teammate holds a file on another branch. Should your team's agents…", []option{
		{Label: "Wait for it", Hint: "deny the edit (recommended)"},
		{Label: "Edit anyway", Hint: "allow it with a merge-conflict warning"},
	}, 0)
	if err != nil {
		return canceled(p, err)
	}
	where, err := p.Select("Who will join?", []option{
		{Label: "Teammates on my network", Hint: "share a LAN link"},
		{Label: "Just me, on this machine", Hint: "for trying it with two clones"},
	}, 0)
	if err != nil {
		return canceled(p, err)
	}
	hostArgs := append(wiring, "--cross-branch", []string{"deny", "warn"}[cross])
	if where == 1 {
		hostArgs = append(hostArgs, "--listen", "127.0.0.1")
	}
	if last != nil {
		hostArgs = append(hostArgs, "--new")
	}
	p.Outro("Starting the session…")
	return runHost(ctx, env, hostArgs)
}

// askClaudeMCP asks how Claude Code reaches the session. Both ways work in the
// VS Code extension and the claude CLI, which read the same configuration.
func askClaudeMCP(env *Env, p prompter) (string, error) {
	localHint := "registers the hub for this folder in ~/.claude.json; redone on every join"
	if claudeCLI(env) == "" {
		localHint = "needs the claude CLI, which wasn't found"
	}
	how, err := p.Select("How should Claude Code connect to the session?", []option{
		{Label: "Through .mcp.json", Hint: "for the VS Code extension and the CLI; no secrets, safe to commit (recommended)"},
		{Label: "Through claude mcp add", Hint: localHint},
	}, 0)
	if err != nil {
		return "", err
	}
	return []string{adapters.MCPProject, adapters.MCPLocal}[how], nil
}

// askClaudeWake asks whether idle sessions are started again. It is a question
// because such a turn uses the user's tokens with nobody there to watch it.
func askClaudeWake(p prompter) (string, error) {
	wake, err := p.Select("A Claude Code session ends its turn because another session holds a file it needs. Once the file is free, should it…", []option{
		{Label: "Go on by itself", Hint: "mora starts it again, whether you are there or not (recommended)"},
		{Label: "Wait for you", Hint: "it goes on when you prompt it"},
	}, 0)
	if err != nil {
		return "", err
	}
	return []string{adapters.WakeOn, adapters.WakeOff}[wake], nil
}

// firstCommit handles a repository with no commits yet, before any other
// question. A host may let mora create an empty first commit, since that is
// what identifies the project. A guest needs the host's history, so they are
// told to clone it: a commit made here would be unrelated history.
func firstCommit(env *Env, repo *gitx.Repo, p prompter, hosting bool) error {
	if !hosting {
		return errNoCommitsJoin
	}
	choice, err := p.Select("This repository has no commits yet, and mora identifies a project by its first commit.", []option{
		{Label: "Create an empty first commit", Hint: "git commit --allow-empty -m \"Initial commit\""},
		{Label: "Stop, I'll commit myself"},
	}, 0)
	if err != nil {
		return err
	}
	if choice == 1 {
		return errNoCommitsHost
	}
	if _, err := repo.Git("commit", "--allow-empty", "-q", "-m", "Initial commit"); err != nil {
		return fmt.Errorf("couldn't create the first commit (%v). Set git user.name and user.email, or commit yourself, then run mora init again", err)
	}
	printf(env, "Created an empty first commit. Push it (git push) so teammates can clone the repository.\n")
	return nil
}

func canceled(p prompter, err error) error {
	if errors.Is(err, errCanceled) {
		p.Outro("Canceled. Nothing was changed.")
		return errSilent
	}
	return err
}
