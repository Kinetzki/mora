package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// inProcessHub stands in for the detached hub process: it runs `vibe host`
// as p in a goroutine, writing to the log file as the real one does.
func inProcessHub(ctx context.Context, p *person, stopped chan<- struct{}) func([]string, string) (<-chan error, error) {
	return func(args []string, logPath string) (<-chan error, error) {
		log, err := os.Create(logPath)
		if err != nil {
			return nil, err
		}
		var unused syncBuffer
		child := p.env("", &unused, &unused)
		child.Stdout, child.Stderr = log, log
		exited := make(chan error, 1)
		go func() {
			defer close(stopped)
			defer log.Close()
			exited <- fmt.Errorf("exit %d", Main(ctx, child, append([]string{"host"}, args...)))
		}()
		return exited, nil
	}
}

func TestHostRunsInTheBackground(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stopped := make(chan struct{})
	var out, errOut syncBuffer
	env := alice.env("", &out, &errOut)
	env.StartHub = inProcessHub(ctx, alice, stopped)

	if code := Main(ctx, env, []string{"host", "--listen", "127.0.0.1", "--port", "0", "--agents", "none"}); code != ExitOK {
		t.Fatalf("vibe host: exit %d\n%s\n%s", code, out.String(), errOut.String())
	}
	if !inviteRE.MatchString(out.String()) || !strings.Contains(out.String(), "this terminal is free") || !strings.Contains(out.String(), "vibe end") {
		t.Fatalf("vibe host returned without the invite and how to stop it:\n%s", out.String())
	}

	// The terminal is free, and other vibe commands work while the hub runs.
	if s := alice.mustRun("status"); !strings.Contains(s, "alice (you)") {
		t.Fatalf("status while hosting in the background:\n%s", s)
	}
	alice.mustRun("end")
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the background hub didn't stop after vibe end")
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
	env.StartHub = func(_ []string, logPath string) (<-chan error, error) {
		os.WriteFile(logPath, []byte("vibe host: can't listen on 127.0.0.1:7420\n"), 0o600)
		exited := make(chan error, 1)
		exited <- errors.New("exit status 1")
		return exited, nil
	}
	code := Main(context.Background(), env, []string{"host", "--listen", "127.0.0.1", "--agents", "none"})
	if code != ExitError || !strings.Contains(errOut.String(), "can't listen on 127.0.0.1:7420") || !strings.Contains(errOut.String(), "stopped while starting") {
		t.Fatalf("exit %d, stderr %q; want the hub's own error shown", code, errOut.String())
	}
}

func TestEndClearsTheSessionOfAHubThatDied(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	// The hub is gone without ending the session, as after a reboot.
	files, _ := filepath.Glob(filepath.Join(alice.home, "sessions", "*.json"))
	var sess map[string]any
	data, _ := os.ReadFile(files[0])
	json.Unmarshal(data, &sess)
	sess["hubUrl"] = "http://127.0.0.1:1"
	data, _ = json.Marshal(sess)
	os.WriteFile(files[0], data, 0o600)

	if code, out, errOut := alice.run("", "end"); code != ExitOK || !strings.Contains(out, "wasn't running") {
		t.Fatalf("end with the hub gone: exit %d, %s %s", code, out, errOut)
	}
	if code, _, _ := alice.run("", "status"); code != ExitNotJoined {
		t.Fatalf("the stale session survived vibe end: status exit %d", code)
	}
}
