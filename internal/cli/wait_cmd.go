package cli

import (
	"context"
	"errors"
	"net/http"
	"time"

	"mora/internal/api"
	"mora/internal/client"
)

const (
	waitPoll   = 2 * time.Second
	waitOutage = time.Minute // how long the hub may stay silent before waiting is pointless
)

// runWait returns once nothing blocks the files, so an agent that starts it in
// the background is woken when it can go on. It claims nothing: the wait can
// outlast the agent's interest, and a claim made for nobody would block others.
func runWait(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent wait", "<files...> [--timeout 30m] [--json]")
	timeout := fs.Duration("timeout", 30*time.Minute, "stop waiting after this long, with exit code 3")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if *timeout < 0 {
		return usagef("--timeout can't be negative")
	}
	sess, repo, cwd, err := joined(env)
	if err != nil {
		return err
	}
	req := api.WaitRequest{Branch: repo.Branch()}
	if req.Paths, err = repoPaths(repo, cwd, pos); err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	c.Agent = env.agentID() // another window of the same developer blocks this one too

	var resp api.WaitResponse
	var answered time.Time
	start := env.Now()
	deadline := start.Add(*timeout)
	for {
		var next api.WaitResponse
		err := c.Do(ctx, http.MethodPost, "/v1/wait", req, &next)
		now := env.Now()
		var apiErr *client.Error
		switch {
		case ctx.Err() != nil:
			return errSilent
		case err == nil:
			resp, answered = next, now
		case errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound:
			return errors.New("the host's mora is older and can't do this yet; ask them to update it")
		case !client.IsUnreachable(err) || now.Sub(answered) > waitOutage:
			return err
		}
		if resp.Granted || resp.Yield || !now.Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return errSilent
		case <-time.After(min(waitPoll, deadline.Sub(now))):
		}
	}

	err = reportClaim(ctx, env, sess, repo, api.ClaimResponse{Granted: resp.Granted, Paths: resp.Paths}, req.Branch, true, *asJSON)
	if *asJSON {
		return err
	}
	switch {
	case resp.Granted:
		printf(env, "Nothing blocks these files now. Claim them before you edit.\n")
	case resp.Yield:
		printf(env, "Waiting won't end this: release your file first, as the warning says, then wait again.\n")
	default:
		printf(env, "Still blocked after %s. Run this again to keep waiting, or tell the user.\n", dur(int64(env.Now().Sub(start).Seconds())))
	}
	return err
}
