package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

func printJSON(env *Env, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	printf(env, "%s\n", data)
	return nil
}

func runStatus(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "status", "[--json] [--mine] [--watch]")
	asJSON := fs.Bool("json", false, "print JSON")
	mine := fs.Bool("mine", false, "only your own leases")
	watch := fs.Bool("watch", false, "refresh every 3 seconds until Ctrl+C")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	sess, repo, _, err := joined(env)
	if err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	for {
		var st api.StatusResponse
		if err := c.Do(ctx, http.MethodGet, "/v1/status", nil, &st); err != nil {
			return err
		}
		if *mine {
			kept := st.Leases[:0]
			for _, l := range st.Leases {
				if l.Name == st.You {
					kept = append(kept, l)
				}
			}
			st.Leases = kept
		}
		if *asJSON {
			return printJSON(env, st)
		}
		if *watch && env.IsTTY {
			printf(env, "\x1b[H\x1b[2J")
		}
		renderStatus(env, st, laneViews(env, repo, st.Lanes))
		if !*watch {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

func renderStatus(env *Env, st api.StatusResponse, lanes []laneView) {
	s := env.out()
	printf(env, "%s hosted by %s. Cross-branch edits: %s. Integration branch: %s.\n",
		s.bold("Session "+st.SessionID), s.bold(st.HostName), st.CrossBranch, st.IntegrationBranch)
	if hubIsOlder(st) {
		printf(env, "%s\n", s.yellow("Its hub runs mora "+st.HubVersion+", and you have "+Version+" now. mora restart switches to it and keeps everything."))
	}
	var people []string
	for _, g := range st.Guests {
		p := g.Name
		switch {
		case g.Name == st.You:
			p = s.cyan(p + " (you)")
		case g.Host:
			p += " (host)"
		}
		if !g.Hooks {
			p += " " + s.yellow("[no agent hooks yet]")
		}
		people = append(people, p)
	}
	printf(env, "%s %s\n\n", s.bold("People:"), strings.Join(people, ", "))
	if len(st.Tasks) > 0 {
		printf(env, "%s\n", s.bold("Working on:"))
		var rows [][]cell
		for _, t := range st.Tasks {
			who := cell{"  " + t.Name, nil}
			if t.Name == st.You {
				who.paint = s.cyan
			}
			if t.Instance != "" {
				who.text += " (" + t.Instance + ")"
			}
			since := dur(t.ForSecs)
			if t.IdleSecs > 0 {
				since += ", idle for " + dur(t.IdleSecs)
			}
			rows = append(rows, []cell{who, {t.Task, nil}, {since, s.dim}})
		}
		printTable(env.Stdout, rows)
		printf(env, "\n")
	}
	if len(st.Roles) > 0 {
		printf(env, "%s\n", s.bold("Roles:"))
		printTable(env.Stdout, roleRows(s, st))
		printf(env, "\n")
	}
	if len(lanes) > 0 {
		printf(env, "%s\n", s.bold("Taking turns:"))
		renderLanes(env, lanes)
		printf(env, "\n")
	}
	rows := [][]cell{{{"FILE", s.bold}, {"HOLDER", s.bold}, {"BRANCH", s.bold}, {"STATE", s.bold}, {"HELD", s.bold}, {"LEFT", s.bold}, {"INTENT", s.bold}}}
	for _, l := range st.Leases {
		if l.Parked {
			continue
		}
		state := cell{"held", s.green}
		if l.Edited {
			state = cell{"editing", s.yellow}
		}
		if l.Waiting > 0 {
			state.text += fmt.Sprintf(" (%d waiting)", l.Waiting)
		}
		rows = append(rows, []cell{{l.Path, nil}, holderCell(s, st, l), {l.Branch, s.dim}, state, {dur(l.HeldSecs), s.dim}, {dur(l.LeftSecs), s.dim}, {l.Intent, nil}})
	}
	held := len(rows) > 1
	if held {
		printTable(env.Stdout, rows)
	}
	if left := leftRows(s, st); len(left) > 0 {
		if held {
			printf(env, "\n")
		}
		printf(env, "%s\n", s.bold("Uncommitted changes nobody is working on. A commit frees the files for teammates:"))
		printTable(env.Stdout, left)
	} else if !held {
		printf(env, "Nobody holds any file.\n")
	}
	if len(st.Plans) > 0 {
		printf(env, "\n%s\n", s.bold("Plans:"))
		for _, p := range st.Plans {
			printf(env, "  %s: %s %s\n", s.bold(p.Name), p.Summary, s.dim("("+strings.Join(p.Paths, ", ")+")"))
		}
	}
	if len(st.Records) > 0 {
		printf(env, "\n%s\n", s.bold("Recent changes:"))
		for _, r := range st.Records[:min(len(st.Records), 8)] {
			printf(env, "  %s\n", recordLine(s, r))
		}
	}
}

// hubIsOlder reports whether the reader hosts a hub that still runs another
// version than the one installed, which mora restart changes.
func hubIsOlder(st api.StatusResponse) bool {
	return st.You == st.HostName && st.HubVersion != "" && st.HubVersion != Version
}

func holderCell(s style, st api.StatusResponse, l api.Lease) cell {
	holder := cell{l.Name, nil}
	if l.Name == st.You {
		holder.paint = s.cyan
	}
	if l.Instance != "" {
		holder.text += " (" + l.Instance + ")" // which of their running agents, such as "claude 2"
	}
	return holder
}

// leftRows lists the parked files, one row for each agent that left some and
// each branch: a session can leave hundreds. Those someone waits for come first
// and are always named.
func leftRows(s style, st api.StatusResponse) [][]cell {
	type leaver struct{ name, instance, branch string }
	var order []leaver
	left := map[leaver][]api.Lease{}
	for _, l := range st.Leases {
		if !l.Parked {
			continue
		}
		by := leaver{l.Name, l.Instance, l.Branch}
		if left[by] == nil {
			order = append(order, by)
		}
		left[by] = append(left[by], l)
	}
	var rows [][]cell
	for _, by := range order {
		ls := left[by]
		slices.SortStableFunc(ls, func(a, b api.Lease) int { return cmp.Compare(b.Waiting, a.Waiting) })
		var names []string
		var secs int64 // until the last of them is free without a commit
		for _, l := range ls {
			secs = max(secs, l.LeftSecs)
			switch {
			case l.Waiting > 0:
				names = append(names, fmt.Sprintf("%s (%d waiting)", l.Path, l.Waiting))
			case len(names) < 3:
				names = append(names, l.Path)
			}
		}
		files := strings.Join(names, ", ")
		if more := len(ls) - len(names); more > 0 {
			files += fmt.Sprintf(" and %d more", more)
		}
		who := holderCell(s, st, ls[0])
		who.text = "  " + who.text
		rows = append(rows, []cell{who, {by.branch, s.dim}, {dur(secs) + " left", s.dim}, {files, nil}})
	}
	return rows
}

func recordLine(s style, r api.Record) string {
	where := s.yellow("uncommitted")
	if r.Commit != "" {
		where = r.Commit[:min(len(r.Commit), 7)]
		if r.Pushed {
			where += ", pushed"
		}
	}
	line := fmt.Sprintf("%s  %s by %s on %s (%s)", s.dim(r.At.Local().Format("Jan 2 15:04")), s.bold(r.Path), r.Name, r.Branch, where)
	if r.Summary != "" {
		line += ": " + r.Summary
	}
	if r.Diffstat != "" {
		line += " " + s.dim("["+r.Diffstat+"]")
	}
	return line
}

func runClaim(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent claim", "<files...> --intent \"what and why\" [--for 1h] [--json]")
	intent := fs.String("intent", "", "one line on what you are about to change and why (required)")
	hold := fs.Duration("for", 0, "how long to hold the files (default: the session's idle time, at most 4h)")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*intent) == "" {
		return usagef("--intent is required: say what you are about to change, so teammates know")
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "for" {
			err = checkLasts("for", *hold)
		}
	})
	if err != nil {
		return err
	}
	return claimOrCheck(ctx, env, pos, api.ClaimRequest{Intent: *intent, HoldSecs: int64(hold.Seconds())}, *asJSON)
}

func runCheck(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent check", "<files...> [--json]")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	return claimOrCheck(ctx, env, pos, api.ClaimRequest{DryRun: true}, *asJSON)
}

func claimOrCheck(ctx context.Context, env *Env, files []string, req api.ClaimRequest, asJSON bool) error {
	sess, repo, cwd, err := joined(env)
	if err != nil {
		return err
	}
	if req.Paths, err = repoPaths(repo, cwd, files); err != nil {
		return err
	}
	req.Branch = repo.Branch()
	c := sess.Client(requestTimeout)
	c.Agent = env.agentID() // the claim is the developer's, but an agent with a read-only role gets none
	var resp api.ClaimResponse
	if err := c.Do(ctx, http.MethodPost, "/v1/claim", req, &resp); err != nil {
		return err
	}
	return reportClaim(ctx, env, sess, repo, resp, req.Branch, req.DryRun, asJSON)
}

// reportClaim prints what the hub said about the files, with what this clone
// is missing of them, and returns errDenied when something blocks them.
func reportClaim(ctx context.Context, env *Env, sess *client.Session, repo *gitx.Repo, resp api.ClaimResponse, branch string, dryRun, asJSON bool) error {
	fetch := func(branch, _ string) bool { return fetchBranch(repo, branch, 10*time.Second) }
	warnings, settled := staleWarnings(repo, resp.Paths, branch, sess.IntegrationBranch, fetch)
	settle(ctx, sess, settled)
	if asJSON {
		out := struct {
			api.ClaimResponse
			StaleWarnings []string `json:"staleWarnings,omitempty"`
		}{resp, warnings}
		if err := printJSON(env, out); err != nil {
			return err
		}
	} else {
		renderClaim(env, resp, dryRun)
		for _, w := range warnings {
			warnf(env, "%s %s\n", env.errs().yellow("warning:"), w)
		}
	}
	if !resp.Granted {
		return errDenied
	}
	return nil
}

func renderClaim(env *Env, resp api.ClaimResponse, dryRun bool) {
	s := env.out()
	for _, pr := range resp.Paths {
		switch pr.Outcome {
		case "denied":
			for _, h := range pr.Holders {
				state := "held"
				if h.Parked {
					state = "parked (uncommitted changes nobody is working on; a commit frees it)"
				}
				printf(env, "%s  %s is %s by %s on %s for %s: %q\n", s.red("denied:"), pr.Path, state, s.bold(h.Name), h.Branch, dur(h.HeldSecs), h.Intent)
			}
		case "skipped":
			if dryRun {
				printf(env, "%s %s\n", s.green("free:   "), pr.Path)
				continue
			}
			printf(env, "%s %s (not claimed because another file was denied)\n", s.yellow("skipped:"), pr.Path)
		case "shared":
			printf(env, "%s %s (never locked, so edit it freely)\n", s.green("shared: "), pr.Path)
		default:
			verb := map[string]string{"granted": "claimed", "renewed": "renewed", "co-leased": "claimed (also held on another branch)"}[pr.Outcome]
			if dryRun {
				verb = map[string]string{"granted": "free", "renewed": "yours", "co-leased": "allowed (held on another branch too)"}[pr.Outcome]
			}
			paint := s.green
			if pr.Outcome == "co-leased" {
				paint = s.yellow
			}
			printf(env, "%s %s\n", paint(fmt.Sprintf("%-8s", verb+":")), pr.Path)
		}
		for _, w := range pr.Warnings {
			warnf(env, "%s %s\n", env.errs().yellow("warning:"), w)
		}
	}
	if !resp.Granted && !dryRun {
		printf(env, "Nothing was claimed. You'll see it in mora watch when the files free up.\n")
	}
	for _, e := range resp.Notices.Events {
		printf(env, "  %s %s\n", s.dim("·"), e.Message)
	}
}

func settle(ctx context.Context, sess *client.Session, ids []uint64) {
	if len(ids) > 0 {
		_ = sess.Client(time.Second).Do(ctx, http.MethodPost, "/v1/settle", api.SettleRequest{Records: ids}, nil) // only retires warnings early
	}
}

func runRelease(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent release", "<files...>|--all [--summary \"what changed\"] [--json]")
	all := fs.Bool("all", false, "release every file you hold")
	summary := fs.String("summary", "", "one line on what changed, for teammates")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	sess, repo, cwd, err := joined(env)
	if err != nil {
		return err
	}
	req := api.ReleaseRequest{All: *all, Summary: *summary}
	if !*all {
		if req.Paths, err = repoPaths(repo, cwd, pos); err != nil {
			return err
		}
	}
	var resp api.ReleaseResponse
	if err := sess.Client(requestTimeout).Do(ctx, http.MethodPost, "/v1/release", req, &resp); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env, resp)
	}
	e := env.errs()
	switch {
	case len(resp.Released) > 0:
		printf(env, "%s %s\n", env.out().green("released:"), strings.Join(resp.Released, ", "))
		if len(resp.Uncommitted) > 0 {
			warnf(env, "%s %s: teammates can't get those changes until you do\n", e.yellow("commit and push"), strings.Join(resp.Uncommitted, ", "))
		}
		if len(resp.Unpushed) > 0 {
			warnf(env, "%s %s: it's committed, but mora hasn't seen it pushed\n", e.yellow("push"), strings.Join(resp.Unpushed, ", "))
		}
	case len(resp.Recorded) > 0:
		printf(env, "You held no lease on %s, but the summary was recorded.\n", strings.Join(resp.Recorded, ", "))
	default:
		printf(env, "You held none of those files.\n")
	}
	if *summary == "" && len(resp.Released) > 0 {
		warnf(env, "%s add --summary \"what changed\" so teammates know what to expect\n", e.dim("tip:"))
	}
	return nil
}

// runUnlock is the host's way to free files someone else holds: a lease
// parked by a teammate who went home, or held by an agent that crashed.
func runUnlock(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "unlock", "<files...>")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	sess, repo, cwd, err := joined(env)
	if err != nil {
		return err
	}
	if !sess.Host {
		return fmt.Errorf("only the host can unlock files held by someone else")
	}
	paths, err := repoPaths(repo, cwd, pos)
	if err != nil {
		return err
	}
	var resp api.ReleaseResponse
	if err := sess.Client(requestTimeout).Do(ctx, http.MethodPost, "/v1/release", api.ReleaseRequest{Paths: paths, Force: true}, &resp); err != nil {
		return err
	}
	if len(resp.Released) == 0 {
		printf(env, "Nobody holds %s.\n", strings.Join(paths, ", "))
		return nil
	}
	printf(env, "%s %s\n", env.out().green("unlocked:"), strings.Join(resp.Released, ", "))
	return nil
}

func runPlan(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent plan", "<files...> --summary \"the task\" [--json]")
	summary := fs.String("summary", "", "one line on the planned task (required)")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*summary) == "" {
		return usagef("--summary is required")
	}
	sess, repo, cwd, err := joined(env)
	if err != nil {
		return err
	}
	paths, err := repoPaths(repo, cwd, pos)
	if err != nil {
		return err
	}
	var resp api.PlanResponse
	if err := sess.Client(requestTimeout).Do(ctx, http.MethodPost, "/v1/plan", api.PlanRequest{Paths: paths, Summary: *summary}, &resp); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env, resp)
	}
	if len(resp.Overlaps) == 0 {
		printf(env, "Plan announced. Nobody holds or plans those files.\n")
		return nil
	}
	printf(env, "Plan announced. %s\n", env.out().yellow("Overlaps:"))
	for _, o := range resp.Overlaps {
		for _, h := range o.Holders {
			printf(env, "  %s is held by %s on %s: %q\n", o.Path, env.out().bold(h.Name), h.Branch, h.Intent)
		}
		for _, p := range o.Planners {
			printf(env, "  %s is also in %s's plan\n", o.Path, p)
		}
	}
	return nil
}

func runTask(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent task", "\"one line on the task\" [--json]")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	description := strings.TrimSpace(strings.Join(pos, " "))
	if description == "" {
		return usagef("say what the task is: mora agent task \"one line\"")
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	c.Agent = env.agentID() // the agent whose shell ran this, so the task is that agent's when the hub knows it
	var resp api.TaskResponse
	if err := c.Do(ctx, http.MethodPost, "/v1/task", api.TaskRequest{Description: description}, &resp); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env, resp)
	}
	printf(env, "Task recorded.\n")
	if len(resp.Holding) > 0 {
		warnf(env, "mora: you still hold files from your last task (%q): %s. Release the ones that task is done with before you go on.\n",
			resp.Previous, strings.Join(resp.Holding, ", "))
	}
	if resp.Others != "" {
		printf(env, "\n%s\n", resp.Others)
	}
	return nil
}

func runLog(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "log", "[file] [--limit 20] [--json]")
	limit := fs.Int("limit", 20, "most records to show")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	sess, repo, cwd, err := joined(env)
	if err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}}
	if len(pos) > 0 {
		paths, err := repoPaths(repo, cwd, pos[:1])
		if err != nil {
			return err
		}
		q.Set("path", paths[0])
	}
	var resp api.LogResponse
	if err := sess.Client(requestTimeout).Do(ctx, http.MethodGet, "/v1/log?"+q.Encode(), nil, &resp); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env, resp)
	}
	if len(resp.Records) == 0 {
		printf(env, "No recorded changes yet.\n")
	}
	for _, r := range resp.Records {
		printf(env, "%s\n", recordLine(env.out(), r))
	}
	return nil
}

func runWatch(ctx context.Context, env *Env, args []string) error {
	if _, err := parseFlags(newFlags(env, "watch", ""), args); err != nil {
		return err
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	printf(env, "%s\n", env.out().dim("Following session "+sess.SessionID+". Press Ctrl+C to stop."))
	return followFeed(ctx, env, sess.Client(requestTimeout), true)
}
