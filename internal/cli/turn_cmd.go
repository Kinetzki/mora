package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

const (
	lanePoll   = 2 * time.Second
	laneBeat   = 5 * time.Second // while the command runs; the hub waits 30 s for the next one
	laneOutage = time.Minute     // how long the hub may stay silent before waiting for it is pointless
	// lanesEnv names the lanes a command runs inside, each as "<session>/<lane>".
	// A command that asks for one of them again would wait for itself.
	lanesEnv = "MORA_LANES"
)

const turnUsage = "[--json]\n" +
	"       mora turn [--first] <lane> -- <command...>\n" +
	"       mora turn take [--first] <lane> \"what for\"\n" +
	"       mora turn end <lane>"

// runTurn serves mora turn. A lane is something only one of the user's sessions
// can use at a time, such as a build, the full test run or an open editor.
func runTurn(ctx context.Context, env *Env, args []string) error {
	command := []string(nil)
	split := slices.Index(args, "--")
	if split >= 0 {
		args, command = args[:split], args[split+1:]
	}
	fs := newFlags(env, "turn", turnUsage)
	first := fs.Bool("first", false, "go before everyone who waits without it")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	switch {
	case split >= 0 && len(pos) == 1 && len(command) > 0:
		return runInLane(ctx, env, pos[0], *first, command)
	case split >= 0:
		return usagef("name one lane and the command: mora turn rust -- cargo test")
	case len(pos) == 0:
		return showLanes(ctx, env, *asJSON)
	case pos[0] == "take" && len(pos) >= 2:
		return takeLane(ctx, env, pos[1], strings.Join(pos[2:], " "), *first)
	case pos[0] == "take":
		return usagef("name the lane, and what you need it for: mora turn take rust \"what for\"")
	case pos[0] == "end" && len(pos) == 2:
		return endLane(ctx, env, pos[1])
	case pos[0] == "end":
		return usagef("name the one lane whose turn is over: mora turn end rust. mora turn lists them")
	}
	return usagef("to run a command when it is its turn: mora turn %s -- <command>. Without one, mora turn lists the lanes, and mora turn take and mora turn end hold one by hand", cmp.Or(pos[len(pos)-1], "<lane>"))
}

// runInLane runs a command once it is its turn, and passes the turn on when it
// ends. mora may not be the reason that a build or a test doesn't run, so without
// a session, or a hub that answers, it runs at once.
func runInLane(ctx context.Context, env *Env, lane string, first bool, command []string) error {
	run := laneCommand{env: env, args: command}
	sess, repo, _, err := joined(env)
	if err != nil {
		warnf(env, "mora: %v, so this runs without waiting for a turn\n", err)
		return run.start(ctx)
	}
	run.within, run.lane = env.Getenv(lanesEnv), sess.SessionID+"/"+strings.ToLower(strings.TrimSpace(lane))
	if slices.Contains(strings.Split(run.within, ";"), run.lane) {
		return run.start(ctx)
	}

	c := sess.Client(requestTimeout)
	c.Agent = env.agentID()
	req := api.LaneRequest{Lane: lane, What: strings.Join(command, " "), First: first}
	for _, w := range strings.Split(run.within, ";") {
		if name, here := strings.CutPrefix(w, sess.SessionID+"/"); here {
			req.Within = append(req.Within, name)
		}
	}
	got, err := waitForLane(ctx, env, c, req)
	switch {
	case ctx.Err() != nil:
		return errSilent
	case client.IsUnreachable(err), client.IsSessionGone(err), errors.Is(err, errOlderHost):
		warnf(env, "mora: %v, so this runs without waiting for a turn\n", err)
		return run.start(ctx)
	case err != nil:
		return err
	case got.Ticket == 0: // this agent took the turn before, or an outer command has it
		return run.start(ctx)
	}

	before, stateErr := stateOfClone(repo)
	started := env.Now()
	stopBeat := beatLane(ctx, c, api.LaneRequest{Lane: lane, Ticket: got.Ticket}, laneBeat)
	err = run.start(ctx)
	stopBeat()

	leave := api.LaneLeaveRequest{Lane: lane, Ticket: got.Ticket}
	var status exitStatus
	if ran := err == nil || errors.As(err, &status); ran && status != exitNotStarted {
		leave.Run = &api.LaneRun{Exit: int(status), TookSecs: int64(env.Now().Sub(started).Seconds())}
		if stateErr == nil {
			leave.Run.Head, leave.Run.Uncommitted = before.Head[:min(len(before.Head), 7)], len(before.Files)
			changed, err := before.changedSince(repo)
			if err == nil {
				leave.Run.Changed = capPaths(changed)
			}
			saveLaneState(env, repo, lane, got.Ticket, before)
		}
	}
	// The user may have pressed Ctrl+C, and the next one still has to get its turn.
	if leaveErr := c.Do(context.WithoutCancel(ctx), http.MethodPost, "/v1/lane/leave", leave, nil); leaveErr != nil && !isNotFound(leaveErr) {
		warnf(env, "mora: couldn't pass the turn on (%v), so the next one gets it in half a minute\n", leaveErr)
	}
	return err
}

// laneCommand is the command that has its turn. It reads, writes and ends as if
// it had been started without mora.
type laneCommand struct {
	env    *Env
	args   []string
	within string // lanesEnv as this command inherited it
	lane   string // what is added to it; "" for none
}

const exitNotStarted exitStatus = 127 // as a shell says it

func (r laneCommand) start(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, r.args[0], r.args[1:]...)
	// Ctrl+C reaches the command too, which may have things to clean up first.
	cmd.Cancel = func() error { return nil }
	cmd.WaitDelay = 10 * time.Second
	cmd.Stdin, cmd.Stdout, cmd.Stderr = r.env.Stdin, r.env.Stdout, r.env.Stderr
	if dir, err := r.env.Getwd(); err == nil {
		cmd.Dir = dir
	}
	if r.lane != "" {
		cmd.Env = append(os.Environ(), lanesEnv+"="+strings.TrimPrefix(r.within+";"+r.lane, ";"))
	}
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return exitStatus(exit.ExitCode())
	case cmd.ProcessState == nil:
		warnf(r.env, "mora: can't run %s: %v\n", r.args[0], err)
		return exitNotStarted
	case ctx.Err() != nil:
		return exitStatus(130) // as a shell says it after Ctrl+C
	}
	return exitStatus(1)
}

// waitForLane gets in line and returns once it is this request's turn. It says
// on stderr whom it waits for, whenever that changes.
func waitForLane(ctx context.Context, env *Env, c *client.Client, req api.LaneRequest) (api.LaneResponse, error) {
	return laneQueue{
		ask: func(ticket uint64) (resp api.LaneResponse, err error) {
			req.Ticket = ticket
			err = olderHost(c.Do(ctx, http.MethodPost, "/v1/lane", req, &resp))
			return resp, err
		},
		say: func(text string) { warnf(env, "mora: %s\n", text) },
		now: env.Now,
		sleep: func(d time.Duration) error {
			select {
			case <-ctx.Done():
				return errSilent
			case <-time.After(d):
				return nil
			}
		},
		lane: req.Lane,
	}.wait()
}

// laneQueue waits for a turn. What it touches is handed in, so a test can let an
// hour pass.
type laneQueue struct {
	ask   func(ticket uint64) (api.LaneResponse, error)
	say   func(string)
	now   func() time.Time
	sleep func(time.Duration) error // an error ends the wait
	lane  string
}

func (q laneQueue) wait() (api.LaneResponse, error) {
	var ticket uint64
	var silentSince time.Time
	said := ""
	for {
		resp, err := q.ask(ticket)
		now := q.now()
		switch {
		case err == nil && resp.State == api.LaneYours:
			if said != "" {
				q.say("it is your turn in the " + q.lane + " lane")
			}
			return resp, nil
		case err == nil && resp.State == api.LaneLost:
			ticket, silentSince = 0, time.Time{}
			q.say("this lost its place in the " + q.lane + " lane and gets in line again")
			continue
		case err == nil:
			ticket, silentSince = resp.Ticket, time.Time{}
			if text := waitingText(q.lane, resp); waitingKey(resp) != said {
				said = waitingKey(resp)
				q.say(text)
			}
		case !client.IsUnreachable(err) || ticket == 0:
			return resp, err
		case silentSince.IsZero():
			silentSince = now
		case now.Sub(silentSince) >= laneOutage:
			return resp, err
		}
		if err := q.sleep(lanePoll); err != nil {
			return resp, err
		}
	}
}

func waitingKey(r api.LaneResponse) string { return fmt.Sprint(r.Ahead, r.Now.Instance, r.Now.What) }

func waitingText(lane string, r api.LaneResponse) string {
	text := fmt.Sprintf("waiting for the %s lane. %s, %s so far", lane, laneUserLine(r.Now), dur(r.Now.ForSecs))
	if more := r.Ahead - 1; more > 0 {
		text += fmt.Sprintf(", and %d more before this", more)
	}
	return text
}

func laneUserLine(u api.LaneUser) string {
	who := cmp.Or(u.Instance, "you")
	doing := " runs "
	switch {
	case u.Hold && u.Instance == "":
		doing = " have it for "
	case u.Hold:
		doing = " has it for "
	case u.Instance == "":
		doing = " run "
	}
	return who + doing + fmt.Sprintf("%q", cmp.Or(u.What, "something"))
}

// beatLane tells the hub that the command still runs, until the returned function
// is called.
func beatLane(ctx context.Context, c *client.Client, req api.LaneRequest, every time.Duration) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				_ = c.Do(ctx, http.MethodPost, "/v1/lane", req, nil) // the command goes on whatever the hub says
			}
		}
	}()
	return func() { cancel(); <-done }
}

func isNotFound(err error) bool {
	var apiErr *client.Error
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// takeLane has the caller hold a turn with no command behind it, as an agent
// does that works in an open editor.
func takeLane(ctx context.Context, env *Env, lane, what string, first bool) error {
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	c.Agent = env.agentID()
	got, err := waitForLane(ctx, env, c, api.LaneRequest{Lane: lane, What: what, First: first, Hold: true})
	if err != nil {
		return err
	}
	printf(env, "%s Give it back with: %s\n", env.out().green("It is your turn in the "+lane+" lane."), env.out().cyan("mora turn end "+quoteLane(lane)))
	if got.Now.Instance != "" {
		printf(env, "It also ends 2 minutes after you finish your own turn.\n")
	}
	return nil
}

func endLane(ctx context.Context, env *Env, lane string) error {
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	c.Agent = env.agentID()
	var was api.LaneUser
	if err := c.Do(ctx, http.MethodPost, "/v1/lane/leave", api.LaneLeaveRequest{Lane: lane}, &was); err != nil {
		return olderHost(err)
	}
	printf(env, "%s\n", env.out().green("The turn in the "+lane+" lane is over."))
	if !was.Hold {
		printf(env, "%s. That command goes on: stop it yourself if the next one can't run beside it.\n", laneUserLine(was))
	}
	return nil
}

func quoteLane(lane string) string {
	if strings.Contains(lane, " ") {
		return `"` + lane + `"`
	}
	return lane
}

// laneView is a lane with what only this machine knows: which files changed since
// its last run.
type laneView struct {
	api.Lane
	ChangedSince []string `json:"changedSince,omitempty"`
	Compared     bool     `json:"compared"` // ChangedSince is known; false when the state it ran on wasn't kept
}

func showLanes(ctx context.Context, env *Env, asJSON bool) error {
	sess, repo, _, err := joined(env)
	if err != nil {
		return err
	}
	var st api.StatusResponse
	if err := sess.Client(requestTimeout).Do(ctx, http.MethodGet, "/v1/status", nil, &st); err != nil {
		return err
	}
	views := laneViews(env, repo, st.Lanes)
	if asJSON {
		return printJSON(env, struct {
			Lanes []laneView `json:"lanes"`
		}{views})
	}
	if len(views) == 0 {
		printf(env, "No session takes turns on anything. To run a command when nobody else is in the way: mora turn rust -- cargo test\n")
		return nil
	}
	renderLanes(env, views)
	return nil
}

func laneViews(env *Env, repo *gitx.Repo, lanes []api.Lane) []laneView {
	views := make([]laneView, 0, len(lanes))
	for _, l := range lanes {
		v := laneView{Lane: l}
		if l.Last != nil {
			if was, ok := loadLaneState(env, repo, l.Lane, l.Last.Ticket); ok {
				changed, err := was.changedSince(repo)
				v.ChangedSince, v.Compared = changed, err == nil
			}
		}
		views = append(views, v)
	}
	return views
}

func renderLanes(env *Env, views []laneView) {
	s := env.out()
	for _, v := range views {
		now := s.green("free")
		if v.Now != nil {
			now = fmt.Sprintf("%s (%s)", laneUserLine(*v.Now), dur(v.Now.ForSecs))
		}
		printf(env, "  %s  %s\n", s.bold(v.Lane.Lane), now)
		for i, u := range v.Waiting {
			wants := " to run "
			if u.Hold {
				wants = " to have it for "
			}
			printf(env, "      %s %s%s%q, for %s now\n", s.dim(fmt.Sprintf("%d. waits:", i+1)), cmp.Or(u.Instance, "you"), wants, cmp.Or(u.What, "something"), dur(u.ForSecs))
		}
		if v.Last == nil {
			continue
		}
		how := s.green("ok")
		if v.Last.Exit != 0 {
			how = s.red(fmt.Sprintf("failed (exit code %d)", v.Last.Exit))
		}
		line := fmt.Sprintf("last run %s ago by %s: %q, %s", dur(v.Last.AgoSecs), cmp.Or(v.Last.Instance, "you"), v.Last.What, how)
		if v.Last.Head != "" {
			line += ", on " + v.Last.Head
			if n := v.Last.Uncommitted; n > 0 {
				line += fmt.Sprintf(" with %d uncommitted file(s)", n)
			}
		}
		printf(env, "      %s\n", line)
		if n := len(v.Last.Changed); n > 0 {
			printf(env, "      %s %s\n", s.yellow("changed while it ran:"), someOf(v.Last.Changed))
		}
		switch {
		case len(v.ChangedSince) > 0:
			printf(env, "      %s %s\n", s.yellow("changed since it began:"), someOf(v.ChangedSince))
		case v.Compared:
			printf(env, "      %s\n", s.green("nothing changed since"))
		}
	}
}

func someOf(names []string) string {
	const show = 5
	text := strings.Join(names[:min(len(names), show)], ", ")
	if more := len(names) - show; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// laneFile keeps the files' state that a lane's last run began with. Only this
// machine can compare it, and the hub has no use for it.
func laneFile(env *Env, repo *gitx.Repo, lane string) string {
	sum := sha256.Sum256([]byte(repo.Root + "|" + strings.ToLower(strings.TrimSpace(lane))))
	return filepath.Join(env.Home, "lanes", hex.EncodeToString(sum[:10])+".json")
}

type savedLane struct {
	Ticket uint64     `json:"ticket"`
	State  cloneState `json:"state"`
}

func saveLaneState(env *Env, repo *gitx.Repo, lane string, ticket uint64, state cloneState) {
	path := laneFile(env, repo, lane)
	data, err := json.Marshal(savedLane{ticket, state})
	if err == nil {
		err = client.ReplaceFile(path, data)
	}
	if err != nil {
		warnf(env, "mora: couldn't keep what this ran on (%v), so mora turn won't say what changed since\n", err)
	}
}

func loadLaneState(env *Env, repo *gitx.Repo, lane string, ticket uint64) (cloneState, bool) {
	data, err := os.ReadFile(laneFile(env, repo, lane))
	if err != nil {
		return cloneState{}, false
	}
	var saved savedLane
	if json.Unmarshal(data, &saved) != nil || saved.Ticket != ticket {
		return cloneState{}, false
	}
	return saved.State, true
}
