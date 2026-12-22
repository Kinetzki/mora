package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// inProcessHub stands in for the detached hub process: it runs `mora host`
// as p in a goroutine, in dir and writing to the log file as the real one does.
func inProcessHub(ctx context.Context, p *person, stopped chan<- struct{}) func(string, []string, string) (*hubProcess, error) {
	return func(dir string, args []string, logPath string) (*hubProcess, error) {
		log, err := os.Create(logPath)
		if err != nil {
			return nil, err
		}
		var unused syncBuffer
		child := p.env("", &unused, &unused)
		child.Stdout, child.Stderr = log, log
		child.Getwd = func() (string, error) { return dir, nil }
		ctx, kill := context.WithCancel(ctx)
		exited := make(chan error, 1)
		go func() {
			defer close(stopped)
			defer log.Close()
			exited <- fmt.Errorf("exit %d", Main(ctx, child, append([]string{"host"}, args...)))
		}()
		return &hubProcess{exited: exited, kill: kill}, nil
	}
}

// pointSessionAt rewrites p's session file to send requests to hubURL.
func pointSessionAt(t *testing.T, p *person, hubURL string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(p.home, "sessions", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("session files: %v %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var sess map[string]any
	if err := json.Unmarshal(data, &sess); err != nil {
		t.Fatal(err)
	}
	sess["hubUrl"] = hubURL
	if data, err = json.Marshal(sess); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
	return files[0]
}

func TestHostRunsInTheBackground(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	writeFile(t, alice.root, "src/a.go", "package src // alice was in the middle of this\n")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stopped := make(chan struct{})
	var out, errOut syncBuffer
	env := alice.env("", &out, &errOut)
	env.StartHub = inProcessHub(ctx, alice, stopped)

	if code := Main(ctx, env, []string{"host", "--listen", "127.0.0.1", "--port", "0", "--agents", "none"}); code != ExitOK {
		t.Fatalf("mora host: exit %d\n%s\n%s", code, out.String(), errOut.String())
	}
	if l := leaseOf(t, alice, "src/a.go"); l == nil {
		t.Fatal("the host's modified file wasn't claimed")
	}
	if !inviteRE.MatchString(out.String()) || !strings.Contains(out.String(), "this terminal is free") || !strings.Contains(out.String(), "mora end") {
		t.Fatalf("mora host returned without the invite and how to stop it:\n%s", out.String())
	}

	// The terminal is free, and other mora commands work while the hub runs.
	if s := alice.mustRun("status"); !strings.Contains(s, "alice (you)") {
		t.Fatalf("status while hosting in the background:\n%s", s)
	}
	alice.mustRun("end")
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the background hub didn't stop after mora end")
	}
	if code, _, _ := alice.run("", "status"); code != ExitNotJoined {
		t.Fatalf("status after the hub ended: exit %d", code)
	}
}

func TestBackgroundHostReportsAFailedStart(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	var out, errOut syncBuffer
	env := alice.env("", &out, &errOut)
	env.StartHub = func(_ string, _ []string, logPath string) (*hubProcess, error) {
		os.WriteFile(logPath, []byte("mora host: can't listen on 127.0.0.1:7420\n"), 0o600)
		exited := make(chan error, 1)
		exited <- errors.New("exit status 1")
		return &hubProcess{exited: exited, kill: func() {}}, nil
	}
	code := Main(context.Background(), env, []string{"host", "--listen", "127.0.0.1", "--agents", "none"})
	if code != ExitError || !strings.Contains(errOut.String(), "can't listen on 127.0.0.1:7420") || !strings.Contains(errOut.String(), "stopped while starting") {
		t.Fatalf("exit %d, stderr %q; want the hub's own error shown", code, errOut.String())
	}
}

func TestBackgroundHostStopsTheHubWhenCanceled(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errOut syncBuffer
	env := alice.env("", &out, &errOut)
	killed := false
	env.StartHub = func(string, []string, string) (*hubProcess, error) {
		exited := make(chan error, 1)
		cancel() // Ctrl+C while the hub is still starting
		return &hubProcess{exited: exited, kill: func() { killed = true; exited <- errors.New("killed") }}, nil
	}
	if code := Main(ctx, env, []string{"host", "--listen", "127.0.0.1", "--agents", "none"}); code == ExitOK || !killed {
		t.Fatalf("exit %d, killed %v; want a failed start and the hub stopped\n%s", code, killed, errOut.String())
	}
}

func TestEndClearsTheSessionOfAHubThatDied(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	// The hub is gone without ending the session, as after a reboot.
	pointSessionAt(t, alice, "http://127.0.0.1:1")

	if code, out, errOut := alice.run("", "end"); code != ExitOK || !strings.Contains(out, "wasn't running") {
		t.Fatalf("end with the hub gone: exit %d, %s %s", code, out, errOut)
	}
	if code, _, _ := alice.run("", "status"); code != ExitNotJoined {
		t.Fatalf("the stale session survived mora end: status exit %d", code)
	}
}

func TestEndKeepsTheSessionOfAHubThatStillListens(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	// Something accepts at the hub's address but never answers, as a hub too
	// busy to reply would look. Clearing its session would orphan it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	file := pointSessionAt(t, alice, "http://"+ln.Addr().String())

	if code, out, _ := alice.run("", "end"); code == ExitOK || strings.Contains(out, "wasn't running") {
		t.Fatalf("end with the hub still listening: exit %d, %s", code, out)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("mora end removed the session of a hub that still listens: %v", err)
	}
}
