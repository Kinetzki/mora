// Package cli implements the mora command. Main is the whole program; the
// Env it receives carries everything that touches the outside world, so tests
// run several guests in one process.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"mora/internal/agentproc"
	"mora/internal/client"
	"mora/internal/gitx"
)

// Version is set at build time with -ldflags "-X mora/internal/cli.Version=v1.2.3".
var Version = "dev"

// Exit codes are a contract for scripts and shell-only agents.
const (
	ExitOK          = 0
	ExitError       = 1
	ExitUsage       = 2
	ExitDenied      = 3 // someone else holds a file you named
	ExitUnreachable = 4 // the hub can't be reached
	ExitNotJoined   = 5 // no session, or it ended
)

// Env is the outside world as the CLI sees it.
type Env struct {
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Getwd    func() (string, error)
	Getenv   func(string) string
	LookPath func(string) (string, error)
	Now      func() time.Time
	Home     string // mora's state directory
	UserHome string // the user's home, for agent configs
	IsTTY    bool   // stdout is a terminal that takes escape codes: screen refresh is allowed
	Color    bool   // colour stdout: a terminal, and NO_COLOR isn't set
	ColorErr bool   // colour stderr, likewise
	Prompt   prompter
	// StartHub starts `mora host <args>` in dir as a background process
	// writing to logPath. nil means a detached copy of this binary.
	StartHub func(dir string, args []string, logPath string) (*hubProcess, error)
	// AgentID names the running coding agent this process works for (see
	// agentproc); nil or "" when unknown. Hooks and mora mcp send it.
	AgentID func() string
	// AgentAlive reports whether that agent still runs; nil when unknown.
	AgentAlive func(id string) bool
}

func (env *Env) agentID() string {
	if env.AgentID == nil {
		return ""
	}
	return env.AgentID()
}

// OSEnv returns the real environment.
func OSEnv() (*Env, error) {
	home, err := client.Home()
	if err != nil {
		return nil, err
	}
	userHome, _ := os.UserHomeDir()
	// Menus and screen refresh move the cursor, which a dumb terminal or a
	// console too old for escape codes can't do: those get plain text, as a
	// pipe does.
	dumb := os.Getenv("TERM") == "dumb"
	isTTY, errTTY := !dumb && terminalOutput(os.Stdout), !dumb && terminalOutput(os.Stderr)
	colors := colorAllowed(os.Getenv)
	return &Env{
		Prompt:   newPrompter(os.Stdin, os.Stdout, isTTY, colors),
		Stdin:    os.Stdin,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Getwd:    os.Getwd,
		Getenv:   os.Getenv,
		LookPath: exec.LookPath,
		Now:      func() time.Time { return time.Now() },
		Home:     home,
		UserHome: userHome,
		IsTTY:    isTTY,
		Color:    isTTY && colors,
		ColorErr: errTTY && colors,

		AgentID:    agentproc.ID,
		AgentAlive: agentproc.Alive,
	}, nil
}

type command struct {
	name    string
	summary string
	hidden  bool
	run     func(ctx context.Context, env *Env, args []string) error
}

func commands() []command {
	return []command{
		{name: "init", summary: "guided setup: host or join, and pick your coding agents", run: runInit},
		{name: "host", summary: "start a session in this clone and print the invite link", run: runHost},
		{name: "join", summary: "join a session with an invite link", run: runJoin},
		{name: "leave", summary: "leave the session", run: runLeave},
		{name: "status", summary: "show who holds which files, plans and recent changes", run: runStatus},
		{name: "watch", summary: "follow the session's activity live", run: runWatch},
		{name: "log", summary: "show recorded changes for a file or the session", run: runLog},
		{name: "role", summary: "show what each agent session is for, or drop the role of one of yours", run: runRole},
		{name: "turn", summary: "run something only one session can use at a time when it is its turn", run: runTurn},
		{name: "tell", summary: "tell one or all of your agent sessions something yourself", run: runTell},
		{name: "whoami", summary: "show this clone's session", run: runWhoami},
		{name: "doctor", summary: "check that everything is wired up", run: runDoctor},
		{name: "install", summary: "wire an agent (claude, codex, cursor) or git hooks to the session", run: runInstall},
		{name: "uninstall", summary: "remove mora's agent or git hook wiring", run: runUninstall},
		{name: "invite", summary: "host: create or revoke invite links", run: runInvite},
		{name: "kick", summary: "host: remove someone from the session", run: runKick},
		{name: "unlock", summary: "host: free a file whoever holds it", run: runUnlock},
		{name: "restart", summary: "host: restart the hub, as after an update, and keep the session", run: runRestart},
		{name: "end", summary: "host: end the session for everyone", run: runEnd},
		{name: "instructions", summary: "print the protocol for agents that only have a shell", run: runInstructions},
		{name: "version", summary: "print the version", run: runVersion},
		// Agents coordinate through MCP and hooks; mora agent is the same
		// protocol for agents that only have a shell, and for scripts.
		{name: "agent", hidden: true, run: runAgent},
		{name: "hook", hidden: true, run: nil}, // handled in Main: it must never fail the agent
		{name: "git", hidden: true, run: runGit},
		{name: "mcp", hidden: true, run: runMCP}, // the stdio MCP server a project .mcp.json starts

	}
}

// agentCommands are the coordination operations agents normally reach
// through MCP tools and hooks.
func agentCommands() []command {
	return []command{
		{name: "claim", summary: "claim files before changing them", run: runClaim},
		{name: "release", summary: "release files, with a summary of what changed", run: runRelease},
		{name: "plan", summary: "announce files you expect to touch, without claiming them", run: runPlan},
		{name: "check", summary: "say whether editing files would be allowed, without claiming", run: runCheck},
		{name: "wait", summary: "return once nobody blocks the files (run it in the background)", run: runWait},
		{name: "task", summary: "say what this session is working on", run: runTask},
		{name: "message", summary: "leave a message for another session, or for whoever holds a file", run: runMessage},
		{name: "inbox", summary: "read what other sessions left for this one", run: runInbox},
		{name: "role", summary: "say what this session is for, so others can ask it for work", run: runAgentRole},
		{name: "listen", summary: "return once there is work for this session's role (run it in the background)", run: runListen},
	}
}

func runAgent(ctx context.Context, env *Env, args []string) error {
	if len(args) > 0 {
		for _, c := range agentCommands() {
			if c.name == args[0] {
				return c.run(ctx, env, args[1:])
			}
		}
	}
	unknown := len(args) > 0 && args[0] != "help" && args[0] != "-h" && args[0] != "--help"
	w := env.Stdout
	if unknown {
		w = env.Stderr
	}
	fmt.Fprintln(w, "Usage: mora agent <command> [arguments]")
	fmt.Fprintln(w, "\nFor coding agents without MCP or hooks (and scripts). Agents wired with mora install do this on their own.\n\nCommands:")
	for _, c := range agentCommands() {
		fmt.Fprintf(w, "  %-9s %s\n", c.name, c.summary)
	}
	fmt.Fprintln(w, "\nmora instructions prints the protocol to give such an agent.")
	if unknown {
		return usagef("unknown agent command %q", args[0])
	}
	return nil
}

// Main runs one mora command and returns the process exit code.
func Main(ctx context.Context, env *Env, args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		usage(env.Stdout, env.out())
		return ExitOK
	}
	if args[0] == "hook" {
		return runHook(ctx, env, args[1:])
	}
	for _, c := range commands() {
		if c.name == args[0] && c.run != nil {
			err := c.run(ctx, env, args[1:])
			var status exitStatus
			if err != nil && !errors.Is(err, errSilent) && !errors.Is(err, errDenied) && !errors.Is(err, flag.ErrHelp) && !errors.As(err, &status) {
				fmt.Fprintln(env.Stderr, env.errs().red("mora "+c.name+":")+" "+err.Error())
			}
			return exitCode(err)
		}
	}
	fmt.Fprintf(env.Stderr, "%s unknown command %q\n\n", env.errs().red("mora:"), args[0])
	usage(env.Stderr, env.errs())
	return ExitUsage
}

func usage(w io.Writer, s style) {
	fmt.Fprintln(w, s.bold("mora")+" coordinates coding agents across a team: claim files before editing, see who is changing what.")
	fmt.Fprintln(w, "\n"+s.bold("Usage:")+" mora <command> [arguments]\n\n"+s.bold("Commands:"))
	for _, c := range commands() {
		if !c.hidden {
			fmt.Fprintf(w, "  %s %s\n", s.cyan(fmt.Sprintf("%-13s", c.name)), c.summary)
		}
	}
	fmt.Fprintln(w, "\nYour agents claim and release files themselves, through MCP and hooks. Agents that only")
	fmt.Fprintln(w, "have a shell use mora agent task|claim|wait|release|plan|check|message|inbox (see mora instructions).")
	fmt.Fprintln(w, "\nRun mora <command> -h for a command's flags. Exit codes: 0 ok, 1 error, 2 usage, 3 denied, 4 hub unreachable, 5 not joined.")
}

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return &usageError{fmt.Sprintf(format, args...)} }

// errDenied makes a command exit with ExitDenied after printing its own output.
var errDenied = errors.New("denied")

// errSilent means the command already explained the failure.
var errSilent = errors.New("")

// exitStatus ends mora with the exit code of the command it ran.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func exitCode(err error) int {
	var ue *usageError
	var status exitStatus
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return ExitOK
	case errors.As(err, &status):
		return int(status)
	case errors.As(err, &ue):
		return ExitUsage
	case errors.Is(err, errDenied):
		return ExitDenied
	case client.IsUnreachable(err):
		return ExitUnreachable
	case errors.Is(err, client.ErrNoSession), client.IsSessionGone(err):
		return ExitNotJoined
	}
	return ExitError
}

// parseFlags parses flags that may come before, between or after positional
// arguments, so "mora agent claim a.go --intent x" works.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, &usageError{err.Error()}
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

func newFlags(env *Env, name, args string) *flag.FlagSet {
	fs := flag.NewFlagSet("mora "+name, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.Usage = func() {
		fmt.Fprintf(env.Stderr, "Usage: mora %s %s\n", name, args)
		fs.PrintDefaults()
	}
	return fs
}

// checkLasts refuses a time that is over as it begins: with an idle time of 0,
// every lock has run out the moment it is made. The hub counts in seconds.
func checkLasts(flag string, d time.Duration) error {
	if d < time.Second {
		return usagef("--%s has to be at least 1s, such as 30m or 8h", flag)
	}
	return nil
}

func checkCount(flag string, n int) error {
	if n < 0 {
		return usagef("--%s can't be negative; 0 means any number", flag)
	}
	return nil
}

// openRepo finds the git work tree the command runs in.
func openRepo(env *Env) (*gitx.Repo, string, error) {
	cwd, err := env.Getwd()
	if err != nil {
		return nil, "", err
	}
	repo, err := gitx.Open(cwd)
	if errors.Is(err, gitx.ErrNotRepo) {
		err = fmt.Errorf("%w; run mora inside your clone of the shared repository", err)
	}
	return repo, cwd, err
}

// joined loads this clone's session, and the work tree of the clone that the command
// runs in.
func joined(env *Env) (*client.Session, *gitx.Repo, string, error) {
	repo, cwd, err := openRepo(env)
	if err != nil {
		return nil, nil, "", err
	}
	sess, err := client.Find(env.Home, repo.Root)
	if err != nil {
		return nil, nil, "", err
	}
	if sess.Ended {
		return nil, nil, "", fmt.Errorf("%w (the session this clone joined has ended)", client.ErrNoSession)
	}
	at := placeOf(&gitx.Repo{Root: sess.RepoRoot}, repo.Root)
	sess.Tree = at.name
	return sess, at.repo, cwd, nil
}

// repoPaths turns command-line paths into repo-relative ones.
func repoPaths(repo *gitx.Repo, cwd string, args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, usagef("name at least one file")
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		rel, ok := repo.Rel(cwd, a)
		if !ok {
			return nil, usagef("%s is not a file inside this clone (%s)", a, repo.Root)
		}
		out = append(out, rel)
	}
	return out, nil
}

const requestTimeout = 5 * time.Second

func printf(env *Env, format string, args ...any) { fmt.Fprintf(env.Stdout, format, args...) }

func warnf(env *Env, format string, args ...any) { fmt.Fprintf(env.Stderr, format, args...) }

// dur renders seconds the way people read them: 45s, 12m, 1h04m.
func dur(secs int64) string {
	d := time.Duration(secs) * time.Second
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// detectAgents lists the agents that look installed on this machine.
func detectAgents(env *Env) []string {
	var found []string
	if claudeCLI(env) != "" {
		found = append(found, "claude")
	}
	if _, err := env.LookPath("codex"); err == nil {
		found = append(found, "codex")
	}
	_, onPath := env.LookPath("cursor")
	if _, err := os.Stat(filepath.Join(env.UserHome, ".cursor")); onPath == nil || err == nil {
		found = append(found, "cursor")
	}
	sort.Strings(found)
	return found
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, strings.ToLower(p))
		}
	}
	return out
}
