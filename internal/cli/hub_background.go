package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mora/internal/client"
	"mora/internal/gitx"
)

// hubStartTimeout bounds how long mora host waits for a background hub to
// listen. A first run can be slow while antivirus scans the binary.
const hubStartTimeout = 30 * time.Second

// hostInBackground runs the hub as a detached `mora host --foreground` and
// returns once it is listening, so the terminal stays free for other mora
// commands. Claiming the host's modified files, the banner and agent wiring
// happen here, in the user's terminal; the hub's own output goes to a log file.
func hostInBackground(ctx context.Context, env *Env, repo *gitx.Repo, args []string, agents, claudeMCP string, noRehydrate bool) error {
	dir := filepath.Join(env.Home, "hubs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	base := strings.TrimSuffix(filepath.Base(client.ForRoot(env.Home, repo.Root).Path()), ".json") // one hub per clone
	logPath, readyPath := filepath.Join(dir, base+".log"), filepath.Join(dir, base+".ready")
	os.Remove(readyPath)

	start := env.StartHub
	if start == nil {
		start = startDetachedHub
	}
	// The hub runs in the clone's root, not wherever mora host was typed: on
	// Windows a running process's working directory can't be deleted.
	hub, err := start(repo.Root, append(slices.Clone(args), "--foreground", "--ready-file", readyPath), logPath)
	if err != nil {
		return fmt.Errorf("couldn't start the hub in the background: %w", err)
	}

	info, err := waitForHub(ctx, readyPath, hub)
	if err != nil {
		if out, readErr := os.ReadFile(logPath); readErr == nil && len(out) > 0 {
			warnf(env, "%s", out)
		}
		return fmt.Errorf("%w (hub log: %s)", err, logPath)
	}
	sess, err := client.Find(env.Home, repo.Root)
	if err != nil {
		return err
	}

	s := env.out()
	claimModified(ctx, env, sess, repo, noRehydrate) // before anyone can have the invite link
	printHostBanner(env, info)
	installIntegrations(env, sess, repo, agents, claudeMCP, true)
	printf(env, "\n%s\n", s.green("The hub runs in the background, so this terminal is free."))
	printf(env, "  Follow activity:  %s\n", s.cyan("mora watch"))
	printf(env, "  See the board:    %s\n", s.cyan("mora status"))
	printf(env, "  End the session:  %s\n", s.cyan("mora end"))
	printf(env, "  Hub log:          %s\n", s.dim(logPath))
	return nil
}

// hubProcess is a background hub that mora host started.
type hubProcess struct {
	exited <-chan error // receives its exit
	kill   func()
}

// abandon kills a hub that mora host gave up on while it was starting, and
// waits briefly for it to go, so it can't come up later with no agents wired.
func (h *hubProcess) abandon() {
	h.kill()
	select {
	case <-h.exited:
	case <-time.After(5 * time.Second):
	}
}

// waitForHub waits until the background hub reports it is listening. If it
// exits first, the wait runs out or ctx ends, the start has failed and the
// hub is stopped.
func waitForHub(ctx context.Context, readyPath string, hub *hubProcess) (hostInfo, error) {
	deadline := time.After(hubStartTimeout)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if data, err := os.ReadFile(readyPath); err == nil {
			os.Remove(readyPath)
			var info hostInfo
			if err := json.Unmarshal(data, &info); err != nil {
				return hostInfo{}, fmt.Errorf("the hub's start report is unreadable: %w", err)
			}
			return info, nil
		}
		select {
		case err := <-hub.exited:
			return hostInfo{}, fmt.Errorf("the hub stopped while starting (%v)", err)
		case <-deadline:
			hub.abandon()
			return hostInfo{}, fmt.Errorf("the hub didn't start within %s, so mora stopped it", hubStartTimeout)
		case <-ctx.Done():
			hub.abandon()
			return hostInfo{}, errors.New("canceled; mora stopped the hub it was starting")
		case <-tick.C:
		}
	}
}

// startDetachedHub runs this binary as `mora host <args>` in dir and in its
// own process group, outliving this terminal, with its output in logPath.
func startDetachedHub(dir string, args []string, logPath string) (*hubProcess, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close() // the hub keeps its own handle
	cmd := exec.Command(exe, append([]string{"host"}, args...)...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	kill := func() { _ = cmd.Process.Kill() } // fails only if it already exited
	return &hubProcess{exited: exited, kill: kill}, nil
}
