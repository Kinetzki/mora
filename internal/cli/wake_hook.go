package cli

import (
	"context"
	"net/http"
	"strings"
	"time"

	"mora/internal/adapters"
	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

const (
	wakePoll   = 2 * time.Second
	wakeTries  = 30 // questions without a single answer before a hook gives up
	exitRewake = 2  // starts the next turn, with what the hook printed on stderr as its prompt
)

// runWake serves `mora hook claude wake`. Claude Code starts it at the end of a
// turn and lets it run on (asyncRewake). It ends at once unless its agent was
// denied files, and else when they are free. Once it knows that there are such
// files it doesn't give up on a hub that is away, as long as its agent runs:
// nothing else would start that session.
func runWake(ctx context.Context, env *Env, root string) int {
	agent := env.agentID()
	if agent == "" || !staysOpen(env, agent) {
		return ExitOK
	}
	resp := waker{
		alive: func() bool { return env.AgentAlive == nil || env.AgentAlive(agent) },
		ask: func(ticket uint64) (resp api.WakeResponse, err error) {
			sess, err := client.Find(env.Home, root) // each time: the hub may have moved, or the clone left
			if err != nil || sess.Ended {
				return api.WakeResponse{State: api.WakeNone}, nil
			}
			c := sess.Client(hookTimeout)
			c.Agent = agent
			err = c.Do(ctx, http.MethodPost, "/v1/wake", api.WakeRequest{Ticket: ticket}, &resp)
			return resp, err
		},
		sleep: func(d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}.wait()
	if resp.State != api.WakeReady {
		return ExitOK
	}
	warnf(env, "%s\n", joinLines(resp.Text, uncommittedText(&gitx.Repo{Root: root}, resp.Files)))
	return exitRewake
}

// waker asks the hub until the files its agent waits for are free, or there is
// nothing to wait for. What it touches is handed in, so a test can let hours pass.
type waker struct {
	alive func() bool // whether the agent it waits for still runs
	ask   func(ticket uint64) (api.WakeResponse, error)
	sleep func(time.Duration) error // an error ends the wait
}

func (w waker) wait() api.WakeResponse {
	var ticket uint64
	for asked := 1; w.alive(); asked++ { // a closed window leaves this running
		resp, err := w.ask(ticket)
		switch {
		case err == nil && resp.State != api.WakeWaiting, err != nil && !client.IsUnreachable(err):
			return resp
		case err == nil:
			ticket = resp.Ticket
		case ticket == 0 && asked >= wakeTries: // every turn leaves one of these, and with the hub gone they would add up
			return api.WakeResponse{}
		}
		if w.sleep(wakePoll) != nil {
			break
		}
	}
	return api.WakeResponse{}
}

// staysOpen reports whether the Claude Code session this process works for is
// there after its turn. A headless run isn't, and would wait for the hook before
// it exits. Claude Code says how it was started in a variable its docs don't
// mention (seen in 2.1.358). Without it only its own program counts: Cursor can
// run Claude Code's hooks too.
func staysOpen(env *Env, agent string) bool {
	switch started := env.Getenv("CLAUDE_CODE_ENTRYPOINT"); {
	case strings.HasPrefix(started, "sdk"), started == "claude-code-github-action":
		return false
	case started != "":
		return true
	}
	return strings.HasPrefix(agent, "claude:")
}

// startedAgain reports whether the session this process works for is started once
// files it was denied are free. Its hooks are those of the work tree it was opened
// in, wherever it went from there.
func (env *Env) startedAgain(clone *gitx.Repo, agent string) bool {
	if agent == "" || !staysOpen(env, agent) {
		return false
	}
	opened := clone
	if dir := env.Getenv("CLAUDE_PROJECT_DIR"); dir != "" {
		opened = clone.Tree(gitx.Canonical(dir))
	}
	return adapters.ClaudeWakes(wiringIn(clone.Root, opened.Root))
}

// uncommittedText names the free files that still have uncommitted changes in
// this clone. Another session of the same user may have released them that way.
func uncommittedText(repo *gitx.Repo, files []string) string {
	dirty, err := repo.Dirty(files...)
	if err != nil || len(dirty) == 0 {
		return "" // without git's answer the agent is started all the same, and sees the changes when it reads the files
	}
	return "These have uncommitted changes in this clone: " + strings.Join(dirty, ", ") + ". What isn't yours in them is another session's work, so keep it. " +
		"If yours has to wait until that is committed, run mora agent wait --committed <files> as a background shell command and end your turn."
}
