package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/hub"
	"mora/internal/state"
)

// withHubs runs p's commands with every hub they start in this process.
func withHubs(t *testing.T, p *person) func(stdin string, args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var hubs []chan struct{}
	t.Cleanup(func() {
		cancel()
		for _, stopped := range hubs {
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
			}
		}
	})
	return func(stdin string, args ...string) (int, string, string) {
		var out, errOut syncBuffer
		env := p.env(stdin, &out, &errOut)
		env.StartHub = func(dir string, args []string, logPath string) (*hubProcess, error) {
			stopped := make(chan struct{})
			hubs = append(hubs, stopped)
			return inProcessHub(ctx, p, stopped)(dir, args, logPath)
		}
		code := Main(ctx, env, args)
		return code, out.String(), errOut.String()
	}
}

func hostHere(t *testing.T, run func(string, ...string) (int, string, string), args ...string) (link string) {
	t.Helper()
	code, out, errOut := run("", append([]string{"host", "--listen", "127.0.0.1", "--port", "0", "--agents", "none"}, args...)...)
	if code != ExitOK {
		t.Fatalf("mora host: exit %d\n%s\n%s", code, out, errOut)
	}
	return inviteRE.FindString(out)
}

// stopOnly has the hub save its session and go, as one that is killed right after
// it saved.
func stopOnly(t *testing.T, p *person) {
	t.Helper()
	sess := sessionOf(t, p)
	if err := stopHub(context.Background(), &Env{Home: p.home, Now: time.Now}, sess.RepoRoot, sess); err != nil {
		t.Fatal(err)
	}
}

func hostless(t *testing.T) *person { t.Helper(); return newPerson(t, newOrigin(t), "alice") }

func TestRestartKeepsTheSession(t *testing.T) {
	t.Parallel()
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	run := withHubs(t, alice)
	link := hostHere(t, run, "--cross-branch", "warn")
	bob.mustRun("join", link, "--agents", "none", "--name", "bob")
	one := openWindow(alice, "claude:1:1", "a1")
	one.edit("a1", "src/a.go")
	one.mustRun("agent", "role", "test runner")
	alice.mustRun("tell", "claude 1", "take your time")
	before := sessionOf(t, alice)

	code, out, errOut := run("", "restart")
	if code != ExitOK || !strings.Contains(out, "It goes on where it was") || strings.Contains(out, "Its address changed") {
		t.Fatalf("mora restart: exit %d\n%s\n%s", code, out, errOut)
	}
	after := sessionOf(t, alice)
	if after.SessionID != before.SessionID || after.Token != before.Token || after.HubURL != before.HubURL {
		t.Fatalf("session %s at %s, want %s at %s with the same token", after.SessionID, after.HubURL, before.SessionID, before.HubURL)
	}
	if l := leaseOf(t, bob, "src/a.go"); l == nil || l.Instance != "claude 1" || l.Parked {
		t.Fatalf("bob, who didn't join again, sees src/a.go = %+v", l)
	}
	status := bob.mustRun("status")
	if !strings.Contains(status, "Cross-branch edits: warn") || !strings.Contains(status, "test runner") {
		t.Fatalf("status:\n%s", status)
	}
	if got := one.edit("a1", "src/a.go"); !strings.Contains(got, "take your time") {
		t.Fatalf("a message left before is gone: %s", got)
	}
	carol := newPerson(t, origin, "carol")
	carol.mustRun("join", link, "--agents", "none", "--name", "carol")

	if code, _, errOut := bob.run("", "restart"); code != ExitError || !strings.Contains(errOut, "alice hosts this session") {
		t.Fatalf("a guest restarting it: exit %d, %s", code, errOut)
	}
	if code, out, errOut := run("", "end"); code != ExitOK {
		t.Fatalf("mora end: exit %d %s %s", code, out, errOut)
	}
	eventually(t, "the saved session goes with it", func() bool { return len(savedFiles(t, alice)) == 0 })
	if code, _, errOut := run("", "restart"); code != ExitError || !strings.Contains(errOut, "no session here to go on with") {
		t.Fatalf("restarting an ended session: exit %d, %s", code, errOut)
	}
}

// A hub stops listening before it answers its last requests, and writes its
// session only after them.
func TestRestartWaitsForTheHandOver(t *testing.T) {
	t.Parallel()
	env, root := &Env{Home: t.TempDir(), Now: time.Now}, t.TempDir()
	write := func(handedOver bool) error {
		data, err := json.Marshal(savedSession{SavedAt: time.Now(), HandedOver: handedOver})
		if err != nil {
			return err
		}
		return client.ReplaceFile(hubFile(env, root, ".session.json"), data)
	}
	if err := os.MkdirAll(filepath.Join(env.Home, "hubs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := write(false); err != nil {
		t.Fatal(err)
	}
	var handing atomic.Bool
	written := make(chan error, 1)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		srv.Listener.Close()
		time.AfterFunc(500*time.Millisecond, func() {
			handing.Store(true)
			written <- write(true)
		})
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	sess := client.ForRoot(env.Home, root)
	sess.HubURL, sess.Token, sess.Host = srv.URL, "token", true

	err := stopHub(context.Background(), env, root, sess)
	if early := !handing.Load(); err != nil || early {
		t.Errorf("stopHub = %v, before the hub handed over = %v", err, early)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

func savedFiles(t *testing.T, p *person) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(p.home, "hubs", "*.session.json"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestHostingAfterTheHubDied(t *testing.T) {
	t.Parallel()
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	run := withHubs(t, alice)
	bob.mustRun("join", hostHere(t, run), "--agents", "none", "--name", "bob")
	first := sessionOf(t, alice)
	stopOnly(t, alice)

	code, out, _ := run("", "host", "--cross-branch", "warn")
	if code != ExitOK || !strings.Contains(out, "It goes on where it was") || !strings.Contains(out, "Cross-branch:  warn") {
		t.Fatalf("mora host after a crash: exit %d\n%s", code, out)
	}
	if got := bob.mustRun("status"); !strings.Contains(got, "Session "+first.SessionID) {
		t.Fatalf("bob's status:\n%s", got)
	}

	// Its session file is lost, and with it the only copy of the host's token.
	stopOnly(t, alice)
	if err := os.Remove(first.Path()); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("", "restart"); code != ExitOK {
		t.Fatalf("mora restart: exit %d\n%s%s", code, out, errOut)
	}
	if now := sessionOf(t, alice); now.SessionID != first.SessionID || now.Token == first.Token {
		t.Fatalf("session %s, want %s with a new token", now.SessionID, first.SessionID)
	}
	alice.mustRun("status")

	stopOnly(t, alice)
	if code, out, _ := run("", "host", "--new", "--listen", "127.0.0.1", "--port", "0", "--agents", "none"); code != ExitOK || strings.Contains(out, "It goes on") {
		t.Fatalf("mora host --new: exit %d\n%s", code, out)
	}
	if now := sessionOf(t, alice); now.SessionID == first.SessionID {
		t.Fatal("--new went on with the old session")
	}

	stopOnly(t, alice)
	files := savedFiles(t, alice)
	if len(files) != 1 {
		t.Fatalf("saved sessions: %v", files)
	}
	if err := os.WriteFile(files[0], []byte(`{"savedAt":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("", "host", "--listen", "127.0.0.1", "--port", "0", "--agents", "none"); code != ExitOK || strings.Contains(out, "It goes on") || !strings.Contains(errOut, "can't go on with the last session here") {
		t.Fatalf("with a damaged file: exit %d\n%s\n%s", code, out, errOut)
	}

	stopOnly(t, alice)
	if code, out, _ := run("", "end"); code != ExitOK || !strings.Contains(out, "wasn't running") || len(savedFiles(t, alice)) != 0 {
		t.Fatalf("mora end with the hub gone: exit %d, %s; saved: %v", code, out, savedFiles(t, alice))
	}
}

func TestInitOffersToGoOn(t *testing.T) {
	t.Parallel()
	alice := hostless(t)
	run := withHubs(t, alice)
	hostHere(t, run)
	first := sessionOf(t, alice).SessionID
	if code, out, errOut := run("1\n", "init"); code != ExitError || strings.Contains(out, "What do you want to do") || !strings.Contains(errOut, "mora restart") {
		t.Fatalf("mora init with a live session: exit %d\n%s%s", code, out, errOut)
	}

	stopOnly(t, alice)
	code, out, errOut := run("1\n", "init")
	if code != ExitOK || !strings.Contains(out, "Your last session here never ended") || sessionOf(t, alice).SessionID != first {
		t.Fatalf("going on: exit %d\n%s%s", code, out, errOut)
	}
	stopOnly(t, alice)
	code, out, errOut = run("2\n1\nalice\nnone\n1\n2\n", "init") // something else, host, name, no agents, wait, just me
	if code != ExitOK || sessionOf(t, alice).SessionID == first {
		t.Fatalf("a new one: exit %d\n%s%s", code, out, errOut)
	}
}

func TestJoiningEndsWhatWasHostedHere(t *testing.T) {
	t.Parallel()
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	run := withHubs(t, bob)
	hostHere(t, run)
	stopOnly(t, bob)
	link, _ := startHost(t, alice)
	bob.mustRun("join", link, "--agents", "none", "--name", "bob")
	if files := savedFiles(t, bob); len(files) != 0 {
		t.Fatalf("saved sessions: %v", files)
	}
}

func TestAnOlderHubCannotHandOver(t *testing.T) {
	alice := hosted(t)
	old := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(old.Close)
	pointSessionAt(t, alice, old.URL)
	if code, _, errOut := alice.run("", "restart"); code != ExitError || !strings.Contains(errOut, "older mora") || !strings.Contains(errOut, "mora end") {
		t.Fatalf("exit %d, %s", code, errOut)
	}
}

func TestStatusSaysWhenTheHubIsOlder(t *testing.T) {
	st := api.StatusResponse{SessionID: "s", HostName: "alice", You: "alice", HubVersion: "v0"}
	show := func(st api.StatusResponse) string {
		var out syncBuffer
		renderStatus(&Env{Stdout: &out}, st, nil)
		return out.String()
	}
	if got := show(st); !strings.Contains(got, "Its hub runs mora v0, and you have "+Version+" now. mora restart") {
		t.Errorf("the host sees:\n%s", got)
	}
	for name, change := range map[string]func(*api.StatusResponse){
		"the same version":       func(s *api.StatusResponse) { s.HubVersion = Version },
		"a guest":                func(s *api.StatusResponse) { s.You = "bob" },
		"a hub that doesn't say": func(s *api.StatusResponse) { s.HubVersion = "" },
	} {
		other := st
		change(&other)
		if got := show(other); strings.Contains(got, "mora restart") {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}

func TestSessionSaver(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	h := hub.New(hub.Config{State: state.DefaultConfig(), Now: func() time.Time { return now }})
	if _, err := h.AddHost("alice", "/repo"); err != nil {
		t.Fatal(err)
	}
	var errOut syncBuffer
	path := filepath.Join(t.TempDir(), "hubs", "x.session.json")
	s := &sessionSaver{env: &Env{Stderr: &errOut, Now: func() time.Time { return now }}, h: h, path: path, keep: savedSession{Port: 7420, Args: []string{"--name=alice"}}}
	read := func() (saved savedSession) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &saved); err != nil {
			t.Fatal(err)
		}
		return saved
	}
	s.save()
	first := read()
	if first.Port != 7420 || len(first.Args) != 1 || !first.SavedAt.Equal(now) || len(first.Hub) == 0 {
		t.Fatalf("saved %+v", first)
	}
	now = now.Add(20 * time.Minute)
	s.save()
	if got := read(); !got.SavedAt.Equal(first.SavedAt) {
		t.Fatal("an unchanged session was written again")
	}
	h.NewInvite(time.Hour, 0)
	s.save()
	if got := read(); !got.SavedAt.Equal(now) {
		t.Fatal("a changed session wasn't written")
	}
	now = now.Add(90 * time.Minute)
	s.save()
	if got := read(); !got.SavedAt.Equal(now) {
		t.Fatal("an idle session looks abandoned")
	}

	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(path), nil, 0o600); err != nil { // a file where the folder should be
		t.Fatal(err)
	}
	for range 3 {
		h.NewInvite(time.Hour, 0)
		s.save()
	}
	if got := strings.Count(errOut.String(), "couldn't save the session"); got != 1 {
		t.Fatalf("it said so %d times:\n%s", got, errOut.String())
	}
}

func TestAnOldSessionIsNotGoneOnWith(t *testing.T) {
	now := time.Now()
	env := &Env{Home: t.TempDir(), Now: func() time.Time { return now }}
	data, _ := json.Marshal(savedSession{SavedAt: now.Add(-23 * time.Hour), Port: 7420, Hub: json.RawMessage(`{}`)})
	if err := client.ReplaceFile(hubFile(env, "/repo", ".session.json"), data); err != nil {
		t.Fatal(err)
	}
	if s, err := loadSavedSession(env, "/repo"); err != nil || s == nil {
		t.Fatalf("after 23 hours: %+v, %v", s, err)
	}
	now = now.Add(2 * time.Hour)
	if s, err := loadSavedSession(env, "/repo"); err != nil || s != nil {
		t.Fatalf("after 25 hours: %+v, %v", s, err)
	}
}
