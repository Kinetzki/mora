package cli

import (
	"cmp"
	"context"
	"flag"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"mora/internal/adapters"
	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

// claudeChoice is how the user wants Claude Code wired (see adapters.Env). What is
// empty stays as the clone has it.
type claudeChoice struct{ mcp, wake string }

// startingFrom fills in what the user didn't say for a work tree that isn't wired
// yet: it is as its clone is. In the ones that Claude Code makes it is so already,
// because they get a copy of the clone's settings.
func (c claudeChoice) startingFrom(clone, tree string) claudeChoice {
	if wired(adapters.Claude{}, wiringIn(clone, tree)) {
		return c
	}
	c.mcp = cmp.Or(c.mcp, adapters.ClaudeMCPMode(wiringIn(clone, clone)))
	if c.wake == "" && adapters.ClaudeWakes(wiringIn(clone, clone)) {
		c.wake = adapters.WakeOn
	}
	return c
}

// wiringIn is where an agent session that is opened in tree, the clone itself or a
// work tree inside it, finds its configs: in tree. Claude Code reads its local
// settings from the clone in all of them, but not on Windows
// (https://code.claude.com/docs/en/settings#where-claude-code-keeps-the-local-file-in-a-git-repository).
func wiringIn(clone, tree string) adapters.Env {
	if runtime.GOOS == "windows" {
		return adapters.Env{RepoRoot: tree}
	}
	return adapters.Env{RepoRoot: tree, ClaudeRoot: clone}
}

// wired reports whether sessions of the agent run mora's hooks.
func wired(a adapters.Adapter, wiring adapters.Env) bool {
	data, err := os.ReadFile(adapters.HookFile(a, wiring))
	return err == nil && strings.Contains(string(data), "mora hook "+a.Name()+" ")
}

// agentEnv is where agent configs get written for this clone's session, for the
// sessions that are opened in root.
func agentEnv(env *Env, sess *client.Session, root string, claude claudeChoice) adapters.Env {
	ae := wiringIn(sess.RepoRoot, root)
	ae.UserHome = env.UserHome
	ae.CodexHome = env.Getenv("CODEX_HOME")
	ae.HubURL = sess.HubURL
	ae.Token = sess.Token
	ae.ClaudeMCP = claude.mcp
	ae.ClaudeWake = claude.wake
	if path := claudeCLI(env); path != "" {
		ae.RunClaude = func(args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, path, args...)
			cmd.Dir = root
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
	}
	return ae
}

// claudeCLI finds the claude command: on PATH, else the copy the Claude Code
// extension bundles for VS Code or Cursor (newest first). "" when there is none.
func claudeCLI(env *Env) string {
	if path, err := env.LookPath("claude"); err == nil {
		return path
	}
	return bundledClaude(env.UserHome)
}

func bundledClaude(userHome string) string {
	name := "claude"
	if runtime.GOOS == "windows" {
		name = "claude.exe"
	}
	var found []string
	for _, editor := range []string{".vscode", ".vscode-insiders", ".cursor"} {
		pattern := filepath.Join(userHome, editor, "extensions", "anthropic.claude-code-*", "resources", "native-binary", name)
		matches, _ := filepath.Glob(pattern)
		found = append(found, matches...)
	}
	newest, newestTime := "", time.Time{}
	for _, f := range found {
		if info, err := os.Stat(f); err == nil && info.ModTime().After(newestTime) {
			newest, newestTime = f, info.ModTime()
		}
	}
	return newest
}

// claudeFlags declares --claude-mcp and --claude-wake for the commands that wire
// agents.
func claudeFlags(fs *flag.FlagSet) *claudeChoice {
	c := &claudeChoice{}
	fs.StringVar(&c.mcp, "claude-mcp", "", "how Claude Code reaches the session: project (a .mcp.json entry that runs mora mcp; "+
		"works in the VS Code extension and the CLI) or local (claude mcp add). Default: what this clone uses already, else project")
	fs.StringVar(&c.wake, "claude-wake", "", "on: a Claude Code session that ended its turn starts again by itself once files it was denied are free. "+
		"off: it waits for you. Default: what this clone uses already, else off")
	return c
}

func (c claudeChoice) check() error {
	switch c.mcp {
	case "", adapters.MCPProject, adapters.MCPLocal:
	default:
		return usagef("--claude-mcp must be %s or %s", adapters.MCPProject, adapters.MCPLocal)
	}
	switch c.wake {
	case "", adapters.WakeOn, adapters.WakeOff:
		return nil
	}
	return usagef("--claude-wake must be %s or %s", adapters.WakeOn, adapters.WakeOff)
}

// installIntegrations wires the chosen agents and, with gitHooks, the git
// hooks. which is "auto" (agents found on this machine), "none", or a list.
func installIntegrations(env *Env, sess *client.Session, repo *gitx.Repo, which string, claude claudeChoice, gitHooks bool) {
	var agents []string
	switch which {
	case "", "auto":
		agents = detectAgents(env)
	case "none":
	default:
		agents = splitList(which)
	}
	if len(agents) > 0 {
		printf(env, "\n%s %s\n", env.out().bold("Wiring agents:"), strings.Join(agents, ", "))
	}
	for _, name := range agents {
		a, err := adapters.Get(name)
		if err != nil {
			warnf(env, "  %v\n", err)
			continue
		}
		changes, err := a.Install(agentEnv(env, sess, sess.RepoRoot, claude))
		if err != nil {
			warnf(env, "  %s %v\n", env.errs().red(name+":"), err)
			continue
		}
		printChanges(env, name, changes)
	}
	if gitHooks {
		installGitHooks(env, repo)
	}
	if which == "auto" && len(agents) == 0 {
		printf(env, "No coding agents found on PATH. Wire one later with: mora install claude|codex|cursor\n")
	}
}

func installGitHooks(env *Env, repo *gitx.Repo) {
	if hp := repo.HooksPath(); hp != "" {
		printf(env, "  git: core.hooksPath is %s, so mora didn't write hooks. Add these lines to that hook manager:\n", hp)
		for _, name := range adapters.GitHooks {
			printf(env, "    %s: mora git %s\n", name, name)
		}
		return
	}
	hooksDir, err := repo.HooksDir()
	if err != nil {
		warnf(env, "  git: %v\n", err)
		return
	}
	changes, err := adapters.InstallGitHooks(hooksDir)
	if err != nil {
		warnf(env, "  git: %v\n", err)
	}
	var names []string
	for _, c := range changes {
		if c.Action == "installed" {
			names = append(names, filepath.Base(c.Path))
		} else {
			printf(env, "  git: %s: %s\n", c.Action, shortPath(repo.Root, c.Path))
		}
	}
	if len(names) > 0 {
		printf(env, "  %s installed %s hooks (they warn, never block)\n", env.out().cyan("git:"), strings.Join(names, ", "))
	}
}

// shortPath shows p relative to root when it is inside it.
func shortPath(root, p string) string {
	if rel, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return p
}

// followFeed prints session events as they happen until ctx ends. With
// backlog it first shows the last few events.
func followFeed(ctx context.Context, env *Env, c *client.Client, backlog bool) error {
	var after uint64
	first := true
	for {
		var feed api.FeedResponse
		err := c.Do(ctx, http.MethodGet, "/v1/feed?limit=500&after="+strconv.FormatUint(after, 10), nil, &feed)
		switch {
		case ctx.Err() != nil:
			return nil
		case client.IsSessionGone(err):
			return err
		case err != nil:
			warnf(env, "%s  %s\n", time.Now().Format("15:04"), env.errs().yellow("(hub unreachable; retrying)"))
		default:
			events := feed.Events
			if first && backlog {
				events = events[max(0, len(events)-10):]
			} else if first {
				events = nil
			}
			for _, e := range events {
				printf(env, "%s\n", eventLine(env.out(), e))
			}
			if feed.Gap && !first {
				printf(env, "%s\n", env.out().yellow("(some events were dropped)"))
			}
			after, first = feed.Last, false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
	}
}

func knownAgent(name string) bool {
	return slices.ContainsFunc(adapters.All(), func(a adapters.Adapter) bool { return a.Name() == name })
}
