// Spec: docs/design/next-features.tests.md
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

// turnEnd is what Claude Code hands the hooks that run when a turn ends.
func turnEnd(t *testing.T, p *person) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_id": "s1", "cwd": p.root, "hook_event_name": "Stop"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// startWake runs the hook that a turn leaves waiting for the files p's agent
// was denied.
func startWake(t *testing.T, p *person) <-chan waitResult {
	t.Helper()
	payload := turnEnd(t, p)
	done := make(chan waitResult, 1)
	go func() {
		code, out, errOut := p.run(payload, "hook", "claude", "wake")
		done <- waitResult{code, out, errOut}
	}()
	return done
}

func TestWakeHook(t *testing.T) {
	waiting := api.WakeResponse{State: api.WakeWaiting, Ticket: 7}
	free := api.WakeResponse{State: api.WakeReady, Ticket: 7, Text: "two files are free", Files: []string{"src/a.go", "src/b.go"}}

	t.Run("T-WAKEHOOK-01: it starts its agent once the files are free", func(t *testing.T) {
		t.Parallel()
		p, calls := scriptedHub(t, waiting, free)
		p.agent = "claude:1:1"
		if r := waitFor(t, startWake(t, p)); r != (waitResult{2, "", "two files are free\n"}) {
			t.Errorf("%+v; exit code 2 starts the agent, with what is on stderr", r)
		}
		want := []hubCall{{"/v1/wake", "claude:1:1", `{"ticket":0}`}, {"/v1/wake", "claude:1:1", `{"ticket":7}`}}
		if got := calls(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("it asked %q, want %q", got, want)
		}

		p, _ = scriptedHub(t, free)
		p.agent = "claude:1:1"
		writeFile(t, p.root, "src/b.go", "package src\n")
		r := waitFor(t, startWake(t, p))
		if want := "two files are free\n\nThese have uncommitted changes in this clone: src/b.go. What isn't yours in them"; r.code != 2 || !strings.HasPrefix(r.err, want) || !strings.Contains(r.err, "mora agent wait --committed") {
			t.Errorf("with another session's work in a file: %+v", r)
		}
		if got := uncommittedText(&gitx.Repo{Root: t.TempDir()}, []string{"src/b.go"}); got != "" {
			t.Errorf("git can't answer, and it says %q", got)
		}
	})

	t.Run("T-WAKEHOOK-02, T-WAKEHOOK-04: where there is no session to start, it ends at once", func(t *testing.T) {
		t.Parallel()
		for name, tt := range map[string]struct{ agent, started string }{
			"claude -p":                          {"claude:1:1", "sdk-cli"},
			"a program that uses the SDK":        {"claude:1:1", "sdk-ts"},
			"the same in Python":                 {"claude:1:1", "sdk-py"},
			"a GitHub workflow":                  {"claude:1:1", "claude-code-github-action"},
			"Cursor, which runs these hooks too": {"cursor:1:1", ""},
			"nothing says which agent it is for": {"", "claude-vscode"},
		} {
			p, calls := scriptedHub(t, free)
			p.agent, p.vars = tt.agent, map[string]string{"CLAUDE_CODE_ENTRYPOINT": tt.started}
			if r := waitFor(t, startWake(t, p)); r != (waitResult{}) || len(calls()) != 0 {
				t.Errorf("%s: %+v after %d questions", name, r, len(calls()))
			}
		}

		p, calls := scriptedHub(t, free)
		p.agent = "claude:1:1"
		if code, out, errOut := p.run(turnEnd(t, p), "hook", "codex", "wake"); code != ExitOK || out+errOut != "" || len(calls()) != 0 {
			t.Errorf("only Claude Code starts an agent that way: exit %d, %q", code, out+errOut)
		}
		sess := sessionOf(t, p)
		sess.Ended = true
		if err := sess.Save(); err != nil {
			t.Fatal(err)
		}
		if r := waitFor(t, startWake(t, p)); r != (waitResult{}) || len(calls()) != 0 {
			t.Errorf("a session that is over: %+v", r)
		}
		solo := emptyRepo(t)
		solo.agent = "claude:1:1"
		if r := waitFor(t, startWake(t, solo)); r != (waitResult{}) {
			t.Errorf("no session: %+v", r)
		}
	})

	t.Run("T-WAKEHOOK-03: where its user finds the session again, it waits", func(t *testing.T) {
		t.Parallel()
		for _, started := range []string{"claude-vscode", "claude-desktop", "cli", ""} {
			p, _ := scriptedHub(t, free)
			p.agent, p.vars = "claude:1:1", map[string]string{"CLAUDE_CODE_ENTRYPOINT": started}
			if r := waitFor(t, startWake(t, p)); r.code != 2 {
				t.Errorf("started by %q: %+v", started, r)
			}
		}
	})

	t.Run("T-WAKEHOOK-05: nothing to wait for", func(t *testing.T) {
		t.Parallel()
		p, calls := scriptedHub(t, api.WakeResponse{State: api.WakeNone})
		p.agent = "claude:1:1"
		if r := waitFor(t, startWake(t, p)); r != (waitResult{}) || len(calls()) != 1 {
			t.Errorf("%+v after %d questions", r, len(calls()))
		}
	})

	t.Run("T-WAKEHOOK-06, T-WAKEHOOK-09: it waits as long as its window is open", func(t *testing.T) {
		down := fmt.Errorf("%w: refused", client.ErrUnreachable)
		always := func() bool { return true }
		asked, last := 0, -time.Hour
		passed, resp := wakeFakeTime(always, func(since time.Duration, ticket uint64) (api.WakeResponse, error) {
			if since-last < 2*time.Second {
				t.Fatalf("two questions %v apart", since-last)
			}
			asked, last = asked+1, since
			switch {
			case asked > 1 && ticket != 7:
				t.Fatalf("question %d has ticket %d", asked, ticket)
			case since > time.Hour && since < 9*time.Hour: // the host went home and came back
				return api.WakeResponse{}, down
			case since >= 10*time.Hour:
				return free, nil
			}
			return waiting, nil
		})
		if resp.State != api.WakeReady || passed != 10*time.Hour {
			t.Errorf("it ended after %v with %+v", passed, resp)
		}

		for name, tt := range map[string]struct {
			open     int // how often it finds its window open
			answered int // how many questions the hub answers before it goes away
			asks     int
		}{
			"its window closes":                 {40, 40, 40},
			"it closes while the hub is away":   {40, 1, 40},
			"no hub since the turn ended":       {1000, 0, 30},
			"the hub is back before it gave up": {40, -29, 40},
		} {
			looks, asks := 0, 0
			_, resp := wakeFakeTime(func() bool { looks++; return looks <= tt.open }, func(time.Duration, uint64) (api.WakeResponse, error) {
				asks++
				if tt.answered >= 0 && asks > tt.answered || tt.answered < 0 && asks <= -tt.answered {
					return api.WakeResponse{}, down
				}
				return waiting, nil
			})
			if resp.State != "" || asks != tt.asks {
				t.Errorf("%s: it ended after %d questions with %+v, want %d", name, asks, resp, tt.asks)
			}
		}
	})

	t.Run("T-WAKEHOOK-07: the clone leaves the session", func(t *testing.T) {
		for name, leave := range map[string]func(alice, bob *person){
			"left":   func(_, bob *person) { bob.mustRun("leave") },
			"kicked": func(alice, _ *person) { alice.mustRun("kick", "bob") },
			"rejoined": func(alice, bob *person) {
				link := inviteRE.FindString(alice.mustRun("invite"))
				bob.mustRun("leave")
				bob.mustRun("join", link, "--agents", "none", "--name", "bob")
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				alice, bob := pair(t)
				alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")
				window := openWindow(bob, "claude:1:1", "s1")
				window.edit("s1", "src/a.go")
				done := startWake(t, window)
				time.Sleep(200 * time.Millisecond)
				leave(alice, bob)
				if r := waitFor(t, done); r != (waitResult{}) {
					t.Errorf("%+v, want a silent end", r)
				}
			})
		}
	})

	t.Run("T-WAKEHOOK-08: what goes wrong never starts the agent", func(t *testing.T) {
		t.Parallel()
		for name, reply := range map[string]any{
			"an older host":     &client.Error{Status: http.StatusNotFound},
			"kicked":            &client.Error{Status: http.StatusUnauthorized, Code: api.ErrorCodeUnauthorized, Message: "no"},
			"the session ended": &client.Error{Status: http.StatusGone, Code: api.ErrorCodeUnauthorized, Message: "over"},
			"a bug in the hub":  &client.Error{Status: http.StatusInternalServerError, Code: api.ErrorCodeInternal, Message: "oops"},
			"an unknown answer": api.WakeResponse{State: "later", Text: "something else"},
		} {
			p, calls := scriptedHub(t, reply)
			p.agent = "claude:1:1"
			if r := waitFor(t, startWake(t, p)); r != (waitResult{}) || len(calls()) != 1 {
				t.Errorf("%s: %+v after %d questions", name, r, len(calls()))
			}
		}

		p, calls := scriptedHub(t, free)
		p.agent = "claude:1:1"
		if code, _, errOut := p.run("", "hook", "claude", "wake"); code != ExitOK || !strings.Contains(errOut, "claude hook payload") {
			t.Errorf("no payload: exit %d, %q", code, errOut)
		}
		var out, errOut syncBuffer
		env := p.env(turnEnd(t, p), &out, &errOut)
		env.AgentAlive = func(string) bool { panic("a bug") }
		if code := Main(context.Background(), env, []string{"hook", "claude", "wake"}); code != ExitOK || !strings.Contains(errOut.String(), "internal error (a bug)") {
			t.Errorf("a panic: exit %d, %q", code, errOut.String())
		}
		if len(calls()) != 0 {
			t.Fatalf("it asked %d times", len(calls()))
		}
		if code, _, _ := p.run("\xef\xbb\xbf"+turnEnd(t, p), "hook", "claude", "wake"); code != 2 {
			t.Errorf("a payload PowerShell put a BOM before: exit %d, want 2", code)
		}
	})

	t.Run("it ends with its window, and when it is stopped", func(t *testing.T) {
		t.Parallel()
		p, calls := scriptedHub(t, waiting)
		p.agent = "claude:1:1"
		run := func(ctx context.Context, alive func(string) bool) (int, string) {
			var out, errOut syncBuffer
			env := p.env(turnEnd(t, p), &out, &errOut)
			env.AgentAlive = alive
			return Main(ctx, env, []string{"hook", "claude", "wake"}), out.String() + errOut.String()
		}
		if code, said := run(context.Background(), func(id string) bool { return id != "claude:1:1" }); code != ExitOK || said != "" || len(calls()) != 0 {
			t.Errorf("a closed window: exit %d, %q, %d questions", code, said, len(calls()))
		}
		ctx, stop := context.WithCancel(context.Background())
		var asked atomic.Int64
		if code, said := run(ctx, func(string) bool {
			if asked.Add(1) == 1 {
				time.AfterFunc(300*time.Millisecond, stop)
			}
			return true
		}); code != ExitOK || said != "" || asked.Load() != 1 {
			t.Errorf("stopped: exit %d, %q after %d rounds", code, said, asked.Load())
		}
	})
}

// wakeFakeTime runs a waiting hook on a clock that only its own sleep moves, and
// returns how much of it passed.
func wakeFakeTime(alive func() bool, ask func(since time.Duration, ticket uint64) (api.WakeResponse, error)) (passed time.Duration, resp api.WakeResponse) {
	resp = waker{
		alive: alive,
		ask:   func(ticket uint64) (api.WakeResponse, error) { return ask(passed, ticket) },
		sleep: func(d time.Duration) error {
			if passed += d; passed > 48*time.Hour {
				return errors.New("it would wait for ever")
			}
			return nil
		},
	}.wait()
	return passed, resp
}
