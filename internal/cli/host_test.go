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

	"mora/internal/client"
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

// With an idle time of 0 every lock would run out as it is made, and a link that
// lasts for less than nothing would be printed all the same.
func TestTimesAndNumbersThatCannotWorkAreRefused(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	fresh := newPerson(t, newOrigin(t), "alice")
	for _, args := range [][]string{
		{"host", "--idle-ttl", "0"}, {"host", "--idle-ttl", "-5m"}, {"host", "--idle-ttl", "900ms"},
		{"host", "--parked-ttl", "0"}, {"host", "--invite-ttl", "-1h"}, {"host", "--invite-uses", "-1"},
		{"invite", "--expires", "-1h"}, {"invite", "--expires", "500ms"}, {"invite", "--expires", "0"}, {"invite", "--uses", "-2"},
		{"agent", "claim", "src/a.go", "--intent", "x", "--for", "-1h"}, {"agent", "claim", "src/a.go", "--intent", "x", "--for", "0"},
	} {
		p := alice
		if args[0] == "host" {
			p = fresh
		}
		flag := args[len(args)-2]
		if code, out, errOut := p.run("", args...); code != ExitUsage || !strings.Contains(errOut, flag+" ") || out != "" {
			t.Errorf("mora %s: exit %d, %q, %q; want a usage error about %s", strings.Join(args, " "), code, out, errOut, flag)
		}
	}
	if l := leaseOf(t, alice, "src/a.go"); l != nil {
		t.Errorf("a refused claim took the file: %+v", l)
	}
	alice.mustRun("invite", "--expires", "1s", "--uses", "0") // 0 uses: any number
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "x", "--for", "1s")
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

func TestEndClearsADeadSessionWhosePortAnotherHubHas(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	other := newPerson(t, newOrigin(t), "alice")
	link, _ := startHost(t, other)
	base, _, err := client.ParseInvite(link)
	if err != nil {
		t.Fatal(err)
	}
	pointSessionAt(t, alice, base) // as after a reboot, with the other project hosted first

	if code, out, errOut := alice.run("", "end"); code != ExitOK || !strings.Contains(out, "wasn't running") {
		t.Fatalf("end with another hub on the port: exit %d, %s %s", code, out, errOut)
	}
	if code, _, _ := alice.run("", "status"); code != ExitNotJoined {
		t.Fatalf("the stale session survived mora end: status exit %d", code)
	}
	if out := other.mustRun("status"); !strings.Contains(out, "alice (you)") {
		t.Fatalf("the other project's session was affected:\n%s", out)
	}
}

func TestEndByAGuestWhoWasRemovedKeepsTheirSession(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	bob.mustRun("join", link, "--name", "bob", "--agents", "none")
	alice.mustRun("kick", "bob")

	if code, out, _ := bob.run("", "end"); code == ExitOK || strings.Contains(out, "wasn't running") {
		t.Fatalf("a removed guest was told the hub had stopped: exit %d, %s", code, out)
	}
}

func TestInitHostsBesideAnotherSession(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	// If this fails, something else has the port, which is just as good.
	if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", defaultPort)); err == nil {
		t.Cleanup(func() { ln.Close() })
	}
	alice := newPerson(t, newOrigin(t), "alice")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stopped := make(chan struct{})
	var out, errOut syncBuffer
	env := alice.env("1\nalice\n\n1\n2\n", &out, &errOut) // host, name, no agents, wait, just me
	env.StartHub = inProcessHub(ctx, alice, stopped)

	if code := Main(ctx, env, []string{"init"}); code != ExitOK {
		t.Fatalf("mora init: exit %d\n%s\n%s", code, out.String(), errOut.String())
	}
	link := inviteRE.FindString(out.String())
	if link == "" || strings.Contains(link, fmt.Sprintf(":%d/", defaultPort)) {
		t.Fatalf("invite link %q; want one on another port\n%s", link, out.String())
	}
	if s := alice.mustRun("status"); !strings.Contains(s, "alice (you)") {
		t.Fatalf("status on the other port:\n%s", s)
	}
	alice.mustRun("end")
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the hub didn't stop after mora end")
	}
}

func TestHubListenersFindAPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })
	taken := busy.Addr().(*net.TCPAddr).Port
	// 127.0.0.2 plays the LAN address. Its port is free, as it is beside a
	// session hosted for this machine only.
	lan := []string{"127.0.0.2", "127.0.0.1"}

	t.Run("taken and not picked", func(t *testing.T) {
		got, err := hubListeners(lan, taken, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeAll(got) })
		first, second := got[0].Addr().(*net.TCPAddr).Port, got[1].Addr().(*net.TCPAddr).Port
		if first != second || first <= taken || first > taken+20 {
			t.Fatalf("ports %d and %d; want the same one, just after %d", first, second, taken)
		}
	})
	t.Run("taken and picked", func(t *testing.T) {
		got, err := hubListeners(lan, taken, true)
		if err == nil {
			closeAll(got)
			t.Fatal("a port the user picked was replaced")
		}
		if want := fmt.Sprintf("127.0.0.1:%d", taken); !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "--port") {
			t.Fatalf("error %q should name %s and --port", err, want)
		}
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.2:%d", taken))
		if err != nil {
			t.Fatalf("the first address stayed open after the second failed: %v", err)
		}
		ln.Close()
	})
	t.Run("an address this machine doesn't have", func(t *testing.T) {
		if got, err := hubListeners([]string{"192.0.2.1"}, taken, false); err == nil {
			closeAll(got)
			t.Fatal("listened on an address that isn't this machine's")
		} else if !strings.Contains(err.Error(), "192.0.2.1") {
			t.Fatalf("error %q should name the address", err)
		}
	})
}
