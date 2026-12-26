package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"mora/internal/api"
	"mora/internal/client"
)

const (
	listenPoll   = 2 * time.Second
	listenOutage = time.Minute // how long the hub may stay silent before waiting is pointless
)

var errWindowGone = errors.New("the session that ran this is gone, so nobody is left to start")

// runListen waits for work for a session with a role, in that session's
// background. That the command ends is what starts the agent, so it has no time
// limit and ends only when there is something to say.
func runListen(ctx context.Context, env *Env, args []string) error {
	if _, err := parseFlags(newFlags(env, "agent listen", ""), args); err != nil {
		return err
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	c.Agent = env.agentID()
	resp, err := listener{
		alive: func() bool { return env.AgentAlive == nil || env.AgentAlive(c.Agent) },
		ask: func(ticket uint64) (resp api.ListenResponse, err error) {
			err = c.Do(ctx, http.MethodPost, "/v1/listen", api.ListenRequest{Ticket: ticket}, &resp)
			return resp, err
		},
		now: env.Now,
		sleep: func(d time.Duration) error {
			select {
			case <-ctx.Done():
				return errSilent
			case <-time.After(d):
				return nil
			}
		},
	}.wait()
	switch {
	case client.IsUnreachable(err):
		return fmt.Errorf("%w. Nothing can start this session until the hub is back: tell your user, and don't run this again before it is", err)
	case client.IsSessionGone(err):
		return fmt.Errorf("%w. No more work will come, so don't run this again", err)
	case err != nil:
		return olderHost(err)
	}
	switch resp.State {
	case api.ListenWork:
		printf(env, "%s\n", resp.Text)
	case api.ListenSuperseded:
		printf(env, "A newer mora agent listen waits for this session, so this one ended. There is nothing to do.\n")
	default:
		printf(env, "This session has no role, so no work will come. Don't run this again unless your user gives it one.\n")
	}
	return nil
}

// listener asks the hub for work until there is some. What it touches is handed
// in, so a test can let an hour pass.
type listener struct {
	alive func() bool // whether the agent it waits for still runs
	ask   func(ticket uint64) (api.ListenResponse, error)
	now   func() time.Time
	sleep func(time.Duration) error // an error ends the wait
}

func (l listener) wait() (api.ListenResponse, error) {
	var ticket uint64
	var silentSince time.Time
	for {
		// A command left over from a closed window would take work that nobody
		// then does.
		if !l.alive() {
			return api.ListenResponse{}, errWindowGone
		}
		resp, err := l.ask(ticket)
		now := l.now()
		switch {
		case err == nil && resp.State != api.ListenWaiting:
			return resp, nil
		case err == nil:
			ticket, silentSince = resp.Ticket, time.Time{}
		case !client.IsUnreachable(err):
			return resp, err
		case silentSince.IsZero(): // counted from here, not from the last answer: the machine may have slept since
			silentSince = now
		case now.Sub(silentSince) >= listenOutage:
			return resp, err
		}
		if err := l.sleep(listenPoll); err != nil {
			return resp, err
		}
	}
}
