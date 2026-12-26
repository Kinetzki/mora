// Spec: docs/design/session-roles.tests.md
package cli

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/client"
)

func TestListenCommand(t *testing.T) {
	waiting, work := api.ListenResponse{State: api.ListenWaiting, Ticket: 7}, api.ListenResponse{State: api.ListenWork, Text: "run the tests"}

	t.Run("T-LISTENCOMMAND-01: it ends with the work once there is some", func(t *testing.T) {
		t.Parallel()
		p, calls := scriptedHub(t, waiting, work)
		p.agent = "claude:1:1"
		if out := p.mustRun("agent", "listen"); out != "run the tests\n" {
			t.Errorf("it prints %q", out)
		}
		want := []hubCall{{"/v1/listen", "claude:1:1", `{"ticket":0}`}, {"/v1/listen", "claude:1:1", `{"ticket":7}`}}
		if got := calls(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("it asked %q, want %q", got, want)
		}
	})

	t.Run("T-LISTENCOMMAND-02: it ends when waiting has no point, and says so", func(t *testing.T) {
		t.Parallel()
		for state, want := range map[string]string{
			api.ListenStop:       "This session has no role",
			api.ListenSuperseded: "A newer mora agent listen waits for this session",
		} {
			p, calls := scriptedHub(t, api.ListenResponse{State: state})
			if out := p.mustRun("agent", "listen"); !strings.HasPrefix(out, want) || len(calls()) != 1 {
				t.Errorf("%s: %q after %d questions", state, out, len(calls()))
			}
		}
	})

	t.Run("T-LISTENCOMMAND-03: it outlasts a short outage, and ends with the session", func(t *testing.T) {
		t.Parallel()
		p, _ := scriptedHub(t, nil)
		var asked atomic.Int64
		p.now = func() time.Time { return time.Unix(60*asked.Add(1), 0) } // a minute between two questions
		if code, _, errOut := p.run("", "agent", "listen"); code != ExitUnreachable || !strings.Contains(errOut, "tell your user, and don't run this again before it is") {
			t.Errorf("a hub that is gone: exit %d, %q", code, errOut)
		}
		for _, status := range []int{http.StatusGone, http.StatusUnauthorized} {
			p, _ := scriptedHub(t, &client.Error{Status: status, Code: api.ErrorCodeUnauthorized, Message: "the host ended this session"})
			if code, _, errOut := p.run("", "agent", "listen"); code != ExitNotJoined || !strings.Contains(errOut, "the host ended this session. No more work will come, so don't run this again") {
				t.Errorf("status %d: exit %d, %q", status, code, errOut)
			}
		}

		down := fmt.Errorf("%w: refused", client.ErrUnreachable)
		for name, tt := range map[string]struct {
			downFrom, upFrom time.Duration // since it started
			want             time.Duration // when it gives up; 0 for never
		}{
			"down from the start": {0, time.Hour, time.Minute},
			"down later":          {10 * time.Minute, time.Hour, 11 * time.Minute},
			"back in time":        {10 * time.Minute, 10*time.Minute + 58*time.Second, 0},
		} {
			passed, err := waitFakeTime(func(since time.Duration) (api.ListenResponse, error) {
				if since >= tt.downFrom && since < tt.upFrom {
					return api.ListenResponse{}, down
				}
				return waiting, nil
			}, nil)
			switch {
			case tt.want == 0 && err != errSilent:
				t.Errorf("%s: it gave up after %v: %v", name, passed, err)
			case tt.want != 0 && (!client.IsUnreachable(err) || passed != tt.want):
				t.Errorf("%s: it ended after %v with %v, want %v", name, passed, err, tt.want)
			}
		}
		// The machine slept: the network isn't back yet at the first question.
		if passed, err := waitFakeTime(func(since time.Duration) (api.ListenResponse, error) {
			if since > 8*time.Hour && since < 8*time.Hour+10*time.Second {
				return api.ListenResponse{}, down
			}
			return waiting, nil
		}, func(since time.Duration) time.Duration {
			if since == 10*time.Second {
				return 8 * time.Hour
			}
			return 0
		}); err != errSilent {
			t.Errorf("after the machine slept, it gave up after %v: %v", passed, err)
		}
	})

	t.Run("T-LISTENCOMMAND-04: an older host is named as the reason", func(t *testing.T) {
		t.Parallel()
		p, _ := scriptedHub(t, &client.Error{Status: http.StatusNotFound})
		if code, _, errOut := p.run("", "agent", "listen"); code != ExitError || !strings.Contains(errOut, errOlderHost.Error()) {
			t.Errorf("exit %d, %q", code, errOut)
		}
	})

	t.Run("T-LISTENCOMMAND-05: it waits for as long as there is no work", func(t *testing.T) {
		t.Parallel()
		asked, last := 0, -time.Hour
		passed, err := waitFakeTime(func(since time.Duration) (api.ListenResponse, error) {
			if since-last < 2*time.Second {
				t.Fatalf("two questions %v apart", since-last)
			}
			asked, last = asked+1, since
			return waiting, nil
		}, nil)
		if err != errSilent || passed < 9*time.Hour || asked < 9*1800 {
			t.Errorf("it ended after %v and %d questions: %v", passed, asked, err)
		}
	})

	t.Run("T-LISTENCOMMAND-06: it asks no more once its window is gone", func(t *testing.T) {
		t.Parallel()
		p, calls := scriptedHub(t, waiting, work)
		p.agent = "claude:1:1"
		var out, errOut syncBuffer
		env := p.env("", &out, &errOut)
		looks := 0
		env.AgentAlive = func(id string) bool {
			looks++
			return id == "claude:1:1" && looks == 1
		}
		if code := Main(context.Background(), env, []string{"agent", "listen"}); code != ExitError || out.String() != "" || !strings.Contains(errOut.String(), errWindowGone.Error()) {
			t.Errorf("exit %d, %q, %q", code, out.String(), errOut.String())
		}
		if n := len(calls()); n != 1 {
			t.Errorf("it asked %d times, want once: the work would be lost", n)
		}
	})
}

// waitFakeTime runs a listener for ten hours of a clock that only its own sleep
// moves, and returns how much of them passed. slept adds to one sleep, as a
// machine that sleeps does. errSilent means that it was still waiting.
func waitFakeTime(ask func(since time.Duration) (api.ListenResponse, error), slept func(since time.Duration) time.Duration) (passed time.Duration, err error) {
	start := time.Unix(1_800_000_000, 0)
	_, err = listener{
		alive: func() bool { return true },
		ask:   func(uint64) (api.ListenResponse, error) { return ask(passed) },
		now:   func() time.Time { return start.Add(passed) },
		sleep: func(d time.Duration) error {
			if slept != nil {
				d += slept(passed)
			}
			if passed += d; passed > 10*time.Hour {
				return errSilent
			}
			return nil
		},
	}.wait()
	return passed, err
}
