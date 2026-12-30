package cli

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

const (
	waitPoll   = 2 * time.Second
	waitOutage = time.Minute // how long the hub may stay silent before waiting is pointless
)

// runWait returns once nothing blocks the files, so an agent that starts it in
// the background is woken when it can go on. It claims nothing: the wait can
// outlast the agent's interest, and a claim made for nobody would block others.
// With --committed it also waits for the commit: a file can be free and still
// hold changes that only whoever made them can finish.
func runWait(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent wait", "<files...> [--committed] [--timeout 30m] [--json]")
	committed := fs.Bool("committed", false, "wait until nobody's changes to the files are uncommitted, too")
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
	var silentSince time.Time
	answered, free := false, false
	start := env.Now()
	deadline := start.Add(*timeout)
	for {
		var next api.WaitResponse
		err := c.Do(ctx, http.MethodPost, "/v1/wait", req, &next)
		now := env.Now()
		switch {
		case ctx.Err() != nil:
			return errSilent
		case err == nil:
			resp, answered, silentSince, free = next, true, time.Time{}, next.Granted
			if free && *committed {
				if resp.Granted, err = allCommitted(repo, resp.Paths); err != nil {
					return err
				}
			}
		case !client.IsUnreachable(err) || !answered:
			return olderHost(err)
		case silentSince.IsZero(): // counted from here, not from the last answer: the machine may have slept since
			silentSince = now
		case now.Sub(silentSince) >= waitOutage:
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
	case resp.Granted && *committed:
		printf(env, "Nothing blocks these files now, and all changes to them are committed. Claim them before you edit.\n")
	case resp.Granted:
		printf(env, "Nothing blocks these files now. Claim them before you edit.\n")
	case free:
		printf(env, "Still not committed after %s. Run this again to keep waiting, or ask whoever made the changes.\n", dur(int64(env.Now().Sub(start).Seconds())))
	case resp.Yield:
		printf(env, "Waiting won't end this: release your file first, as the warning says, then wait again.\n")
	default:
		printf(env, "Still blocked after %s. Run this again to keep waiting, or tell the user.\n", dur(int64(env.Now().Sub(start).Seconds())))
	}
	return err
}

// allCommitted reports whether nobody has uncommitted changes in the files, here
// or in a teammate's clone, and warns about each file somebody has.
func allCommitted(repo *gitx.Repo, paths []api.PathResult) (bool, error) {
	names := make([]string, len(paths))
	for i, pr := range paths {
		names[i] = pr.Path
	}
	here, err := repo.Dirty(names...)
	if err != nil {
		return false, err
	}
	all := len(here) == 0
	for i, pr := range paths {
		if slices.ContainsFunc(here, func(p string) bool { return strings.EqualFold(p, pr.Path) }) {
			paths[i].Warnings = append(paths[i].Warnings, pr.Path+" has uncommitted changes in this clone")
		}
		for _, r := range pr.Records {
			if r.Commit == "" {
				all = false
				paths[i].Warnings = append(paths[i].Warnings, fmt.Sprintf("%s hasn't committed the changes to %s yet", r.Name, pr.Path))
			}
		}
	}
	return all, nil
}
