package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"vibe-team/internal/client"
	"vibe-team/internal/gitx"
)

// hubStartTimeout bounds how long vibe host waits for a background hub to
// listen. A first run can be slow while antivirus scans the binary.
const hubStartTimeout = 30 * time.Second

// hostInBackground runs the hub as a detached `vibe host --foreground` and
// returns once it is listening, so the terminal stays free for other vibe
// commands. The banner and agent wiring happen here, in the user's terminal;
// the hub's own output goes to a log file.
func hostInBackground(ctx context.Context, env *Env, repo *gitx.Repo, args []string, agents, claudeMCP string) error {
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
	exited, err := start(append(slices.Clone(args), "--foreground", "--ready-file", readyPath), logPath)
	if err != nil {
		return fmt.Errorf("couldn't start the hub in the background: %w", err)
	}

	info, err := waitForHub(ctx, readyPath, exited)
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
	printHostBanner(env, info)
	installIntegrations(env, sess, repo, agents, claudeMCP, true)
	printf(env, "\n%s\n", s.green("The hub runs in the background, so this terminal is free."))
	printf(env, "  Follow activity:  %s\n", s.cyan("vibe watch"))
	printf(env, "  See the board:    %s\n", s.cyan("vibe status"))
	printf(env, "  End the session:  %s\n", s.cyan("vibe end"))
	printf(env, "  Hub log:          %s\n", s.dim(logPath))
	return nil
}

// waitForHub waits until the background hub reports it is listening, it
// exits, or the wait runs out.
func waitForHub(ctx context.Context, readyPath string, exited <-chan error) (hostInfo, error) {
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
		case err := <-exited:
			return hostInfo{}, fmt.Errorf("the hub stopped while starting (%v)", err)
		case <-deadline:
			return hostInfo{}, fmt.Errorf("the hub didn't start within %s", hubStartTimeout)
		case <-ctx.Done():
			return hostInfo{}, fmt.Errorf("stopped waiting for the hub; it may still be starting: check with vibe status, stop it with vibe end")
		case <-tick.C:
		}
	}
}

// startDetachedHub runs this binary as `vibe host <args>` in its own process
// group, outliving this terminal, with its output in logPath.
func startDetachedHub(args []string, logPath string) (<-chan error, error) {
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
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}
