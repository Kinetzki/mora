package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

// sh is a command that runs a script on every system the tests run on: git
// brings a shell along.
func sh(script string) []string { return []string{"git", "-c", "alias.x=!" + script, "x"} }

// until waits for a file. It gives up after a minute, because a shell outlives
// a test that is killed.
func until(file string) string {
	return "n=0; until [ -e " + file + " ] || [ $n -ge 600 ]; do n=$((n+1)); sleep 0.1; done"
}

func turnArgs(lane string, command []string) []string {
	return append([]string{"turn", lane, "--"}, command...)
}

func lanesOf(p *person) []laneView {
	p.t.Helper()
	var list struct{ Lanes []laneView }
	if err := json.Unmarshal([]byte(p.mustRun("turn", "--json")), &list); err != nil {
		p.t.Fatal(err)
	}
	return list.Lanes
}

func hosted(t *testing.T) *person {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	return alice
}

// eventually blocks until ok, or fails the test.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited in vain: %s", what)
}

func TestTurnRunsTheCommandAsIfMoraWasNotThere(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	writeFile(t, alice.root, "src/a.go", "package src // in progress\n")
	code, out, errOut := alice.run("typed in\n", turnArgs("Rust", sh("cat; echo $MORA_LANES; echo oops >&2; exit 3"))...)
	if code != 3 || !strings.HasPrefix(out, "typed in\n") || !strings.Contains(out, "/rust\n") || errOut != "oops\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want its own exit code, input and output", code, out, errOut)
	}

	head, _ := (&gitx.Repo{Root: alice.root}).Head()
	lanes := lanesOf(alice)
	if len(lanes) != 1 || lanes[0].Lane.Lane != "Rust" || lanes[0].Now != nil || lanes[0].Last == nil {
		t.Fatalf("lanes = %+v", lanes)
	}
	if last := lanes[0].Last; last.Exit != 3 || last.Head != head[:7] || last.Uncommitted != 1 || !strings.HasPrefix(last.What, "git -c") || len(last.Changed) != 0 {
		t.Fatalf("last run = %+v", last)
	}
	for _, cmd := range []string{"turn", "status"} {
		if out := alice.mustRun(cmd); !strings.Contains(out, "failed (exit code 3), on "+head[:7]+" with 1 uncommitted file(s)") || !strings.Contains(out, "nothing changed since") {
			t.Errorf("mora %s:\n%s", cmd, out)
		}
	}

	code, _, errOut = alice.run("", "turn", "rust", "--", "no-such-program-here")
	if code != 127 || !strings.Contains(errOut, "can't run no-such-program-here") {
		t.Fatalf("a command that isn't there: exit %d, %q", code, errOut)
	}
	if lanes := lanesOf(alice); lanes[0].Now != nil || lanes[0].Last.Exit != 3 {
		t.Fatalf("it left %+v; it never ran, so the last run is still the one before", lanes[0])
	}
}

func TestTurnsDoNotOverlap(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	one, two := openWindow(alice, "claude:1:1", "a1"), openWindow(alice, "claude:2:2", "a2")
	script := func(name string) []string {
		return sh("echo start " + name + " >> ../log; " + until("../go-"+name) + "; echo stop " + name + " >> ../log")
	}
	log := func() string {
		data, _ := os.ReadFile(filepath.Join(alice.root, "..", "log"))
		return strings.Join(strings.Fields(strings.ReplaceAll(string(data), "\n", " ")), " ")
	}
	first := inBackground(one, turnArgs("rust", script("one"))...)
	eventually(t, "the first command starts", func() bool { return log() == "start one" })
	second := inBackground(two, turnArgs("rust", script("two"))...)
	eventually(t, "the second one waits", func() bool { return len(lanesOf(alice)[0].Waiting) == 1 })
	if out := alice.mustRun("status"); !strings.Contains(out, `claude 1 runs "git -c`) || !strings.Contains(out, "1. waits: claude 2 to run \"git -c") {
		t.Fatalf("status:\n%s", out)
	}
	if out := two.hook("session-start", map[string]any{"session_id": "a2", "source": "compact"}); !strings.Contains(out, "- rust: claude 1 runs") || !strings.Contains(out, "; 1 waiting") || !strings.Contains(out, "Take turns on them.") {
		t.Fatalf("what a session is told about lanes: %s", out)
	}

	writeFile(t, alice.root, "../go-one", "")
	if r := waitFor(t, first); r.code != ExitOK {
		t.Fatalf("the first: %+v", r)
	}
	writeFile(t, alice.root, "../go-two", "")
	r := waitFor(t, second)
	if r.code != ExitOK || !strings.Contains(r.err, `mora: waiting for the rust lane. claude 1 runs "git -c`) || !strings.Contains(r.err, "mora: it is your turn in the rust lane") {
		t.Fatalf("the second: %+v", r)
	}
	if got := log(); got != "start one stop one start two stop two" {
		t.Fatalf("they ran as %q", got)
	}
	if out := one.prompt("a1", "go on"); !strings.Contains(out, "alice (claude 2) ran git -c") || !strings.Contains(out, "in the rust lane: ok, on ") {
		t.Fatalf("the other window hears how it ended: %s", out)
	}
}

func TestTurnSaysWhatChangedSinceARun(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	gitCmd(t, alice.root, "config", "core.autocrlf", "false") // or a checkout writes other bytes than were tested
	since := func() string { return strings.Join(lanesOf(alice)[0].ChangedSince, " ") }
	writeFile(t, alice.root, "src/a.go", "package src // tested\n")
	alice.mustRun(turnArgs("tests", sh("echo changed > src/meanwhile.txt"))...)
	if last := lanesOf(alice)[0].Last; strings.Join(last.Changed, " ") != "src/meanwhile.txt" {
		t.Fatalf("changed while it ran: %q", last.Changed)
	}
	if err := os.Remove(filepath.Join(alice.root, "src", "meanwhile.txt")); err != nil {
		t.Fatal(err)
	}

	if got := since(); got != "" {
		t.Fatalf("with the files as they were: %q", got)
	}
	gitCmd(t, alice.root, "commit", "-qam", "what was tested")
	if got := since(); got != "" {
		t.Fatalf("committing what was tested: %q", got)
	}
	writeFile(t, alice.root, "src/a.go", "package src // after the test\n")
	writeFile(t, alice.root, "src/new.go", "package src\n")
	if got := since(); got != "src/a.go src/new.go" {
		t.Fatalf("after two changes: %q", got)
	}
	gitCmd(t, alice.root, "add", ".")
	gitCmd(t, alice.root, "commit", "-qm", "not tested")
	if got := since(); got != "src/a.go src/new.go" {
		t.Fatalf("after committing them: %q", got)
	}
	if out := alice.mustRun("turn"); !strings.Contains(out, "changed since it began: src/a.go, src/new.go") {
		t.Fatalf("mora turn:\n%s", out)
	}
	gitCmd(t, alice.root, "reset", "-q", "--hard", "HEAD~1")
	if got := since(); got != "" {
		t.Fatalf("back at what was tested: %q", got)
	}

	if err := os.RemoveAll(filepath.Join(alice.home, "lanes")); err != nil {
		t.Fatal(err)
	}
	if v := lanesOf(alice)[0]; v.Compared {
		t.Fatalf("with nothing to compare: %+v", v)
	}
	if out := alice.mustRun("turn"); strings.Contains(out, "nothing changed since") {
		t.Fatalf("it claims to know:\n%s", out)
	}
}

func TestTurnNeverStopsACommandFromRunning(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	run := func(p *person, getenv func(string) string) (int, string, string) {
		var out, errOut syncBuffer
		env := p.env("", &out, &errOut)
		if getenv != nil {
			env.Getenv = getenv
		}
		code := Main(context.Background(), env, turnArgs("rust", sh("echo ran")))
		return code, out.String(), errOut.String()
	}
	stranger := *alice
	stranger.home = t.TempDir()
	if code, out, errOut := run(&stranger, nil); code != ExitOK || out != "ran\n" || !strings.Contains(errOut, "runs without waiting for a turn") {
		t.Errorf("in no session: exit %d, %q, %q", code, out, errOut)
	}

	alice.mustRun("turn", "take", "rust", "a look around")
	other := openWindow(alice, "claude:1:1", "a1")
	inside := sessionOf(t, alice).SessionID + "/rust"
	if code, out, errOut := run(other, func(k string) string { return map[string]string{lanesEnv: "x/y;" + inside}[k] }); code != ExitOK || out != "ran\n" || errOut != "" {
		t.Errorf("inside a command that has the turn: exit %d, %q, %q", code, out, errOut)
	}
	if code, out, errOut := run(alice, nil); code != ExitOK || out != "ran\n" || errOut != "" {
		t.Errorf("by whoever holds the turn: exit %d, %q, %q", code, out, errOut)
	}

	old := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(old.Close)
	for name, url := range map[string]string{"with the hub down": "http://127.0.0.1:1", "with an older hub": old.URL} {
		pointSessionAt(t, alice, url)
		if code, out, errOut := run(alice, nil); code != ExitOK || out != "ran\n" || !strings.Contains(errOut, "runs without waiting for a turn") {
			t.Errorf("%s: exit %d, %q, %q", name, code, out, errOut)
		}
	}
}

func TestHoldingATurnByHand(t *testing.T) {
	t.Parallel()
	alice := hosted(t)
	one, two := openWindow(alice, "claude:1:1", "a1"), openWindow(alice, "claude:2:2", "a2")
	if out := one.mustRun("turn", "take", "unreal editor", "place the lights"); !strings.Contains(out, `mora turn end "unreal editor"`) || !strings.Contains(out, "2 minutes after you finish") {
		t.Fatalf("taking it: %s", out)
	}
	waiting := inBackground(two, turnArgs("unreal editor", sh("echo ran"))...)
	eventually(t, "the other window waits", func() bool { return len(lanesOf(alice)[0].Waiting) == 1 })
	if out := alice.mustRun("turn"); !strings.Contains(out, `claude 1 has it for "place the lights"`) {
		t.Fatalf("mora turn:\n%s", out)
	}
	if code, _, errOut := two.run("", "turn", "end", "unreal editor"); code != ExitError || !strings.Contains(errOut, "alice (claude 2) has no turn on unreal editor") {
		t.Fatalf("another window ending it: exit %d, %s", code, errOut)
	}
	one.mustRun("turn", "end", "Unreal Editor")
	if r := waitFor(t, waiting); r.code != ExitOK || r.out != "ran\n" || !strings.Contains(r.err, `claude 1 has it for "place the lights"`) {
		t.Fatalf("the one that waited: %+v", r)
	}

	// A person can end any turn, and is told that the command itself goes on.
	busy := inBackground(one, turnArgs("rust", sh(until("../go")))...)
	eventually(t, "the command starts", func() bool { l := lanesOf(alice); return len(l) == 2 && l[0].Now != nil })
	if out := alice.mustRun("turn", "end", "rust"); !strings.Contains(out, "claude 1 runs") || !strings.Contains(out, "That command goes on") {
		t.Fatalf("ending a command's turn: %s", out)
	}
	alice.mustRun(turnArgs("rust", sh("true"))...)
	writeFile(t, alice.root, "../go", "")
	if r := waitFor(t, busy); r.code != ExitOK || r.err != "" {
		t.Fatalf("the command whose turn was ended: %+v", r)
	}
}

func TestTurnUsage(t *testing.T) {
	alice := hosted(t)
	if out := alice.mustRun("turn"); !strings.Contains(out, "mora turn rust -- cargo test") {
		t.Fatalf("with no lane: %s", out)
	}
	for _, tt := range []struct{ args, want string }{
		{"rust", "mora turn rust -- <command>"},
		{"rust cargo test", "mora turn test -- <command>"},
		{"rust --", "mora turn rust -- cargo test"},
		{"-- cargo", "mora turn rust -- cargo test"},
		{"a b -- cargo", "mora turn rust -- cargo test"},
		{"take", `mora turn take rust "what for"`},
		{"end", "mora turn end rust"},
		{"end a b", "mora turn end rust"},
	} {
		code, _, errOut := alice.run("", append([]string{"turn"}, strings.Fields(tt.args)...)...)
		if code != ExitUsage || !strings.Contains(errOut, tt.want) {
			t.Errorf("mora turn %s: exit %d, %q, want %q", tt.args, code, errOut, tt.want)
		}
	}
	if code, _, errOut := alice.run("", "turn", "a;b", "--", "git", "version"); code != ExitError || !strings.Contains(errOut, "a lane's name has") {
		t.Errorf("a bad name: exit %d, %q", code, errOut)
	}
}

func TestLaneQueue(t *testing.T) {
	unreachable := errors.Join(client.ErrUnreachable)
	waiting := func(ahead int, who string) api.LaneResponse {
		return api.LaneResponse{State: api.LaneWaiting, Ticket: 7, Ahead: ahead, Now: api.LaneUser{Instance: who, What: "cargo test", ForSecs: 90}}
	}
	type answer struct {
		resp api.LaneResponse
		err  error
	}
	run := func(answers ...answer) (tickets []uint64, said []string, resp api.LaneResponse, err error) {
		now, i := time.Unix(0, 0), 0
		q := laneQueue{
			lane: "rust",
			ask: func(ticket uint64) (api.LaneResponse, error) {
				tickets = append(tickets, ticket)
				a := answers[min(i, len(answers)-1)]
				i++
				return a.resp, a.err
			},
			say:   func(s string) { said = append(said, s) },
			now:   func() time.Time { return now },
			sleep: func(d time.Duration) error { now = now.Add(d); return nil },
		}
		resp, err = q.wait()
		return tickets, said, resp, err
	}
	yours := answer{resp: api.LaneResponse{State: api.LaneYours, Ticket: 9}}

	if _, said, resp, err := run(yours); err != nil || resp.Ticket != 9 || len(said) != 0 {
		t.Errorf("a free lane: %v, %q", err, said)
	}
	_, said, _, err := run(answer{resp: waiting(2, "claude 1")}, answer{resp: waiting(2, "claude 1")}, answer{resp: waiting(1, "claude 3")}, yours)
	if want := []string{`waiting for the rust lane. claude 1 runs "cargo test", 1m so far, and 1 more before this`, `waiting for the rust lane. claude 3 runs "cargo test", 1m so far`, "it is your turn in the rust lane"}; err != nil || strings.Join(said, "|") != strings.Join(want, "|") {
		t.Errorf("said %q, want %q", said, want)
	}
	if tickets, said, _, err := run(answer{resp: waiting(1, "claude 1")}, answer{resp: api.LaneResponse{State: api.LaneLost}}, yours); err != nil || tickets[1] != 7 || tickets[2] != 0 || !strings.Contains(said[1], "gets in line again") {
		t.Errorf("after losing its place: tickets %v, said %q", tickets, said)
	}
	if tickets, _, _, err := run(answer{err: unreachable}); !client.IsUnreachable(err) || len(tickets) != 1 {
		t.Errorf("a hub that is down from the start: %v after %d tries, want one", err, len(tickets))
	}
	if tickets, _, _, err := run(answer{resp: waiting(1, "claude 1")}, answer{err: unreachable}, answer{err: unreachable}, yours); err != nil || len(tickets) != 4 {
		t.Errorf("a short outage: %v", err)
	}
	if tickets, _, _, err := run(answer{resp: waiting(1, "claude 1")}, answer{err: unreachable}); !client.IsUnreachable(err) || len(tickets) != 32 {
		t.Errorf("a long outage: %v after %d tries, want a minute of them", err, len(tickets))
	}
	stuck := &client.Error{Status: http.StatusConflict, Message: "waiting would never end"}
	if _, _, _, err := run(answer{err: stuck}); !errors.Is(err, stuck) {
		t.Errorf("a refusal: %v", err)
	}
}

func TestARunningCommandKeepsCallingIn(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.LaneRequest
		if json.NewDecoder(r.Body).Decode(&req) == nil && req.Ticket == 7 && req.Lane == "rust" {
			calls.Add(1)
		}
		w.WriteHeader(http.StatusInternalServerError) // which must not matter
	}))
	defer srv.Close()
	stop := beatLane(context.Background(), client.New(srv.URL, "t", time.Second), api.LaneRequest{Lane: "rust", Ticket: 7}, 10*time.Millisecond)
	eventually(t, "three signs of life", func() bool { return calls.Load() >= 3 })
	stop()
	time.Sleep(50 * time.Millisecond) // one that was on its way may still arrive
	after := calls.Load()
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != after {
		t.Fatal("it went on after the command had ended")
	}
}
