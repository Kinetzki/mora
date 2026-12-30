package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type laneOpt func(*LaneRequest)

func asFirst(r *LaneRequest) { r.First = true }
func asHold(r *LaneRequest)  { r.Hold = true }
func inside(lanes ...string) laneOpt {
	return func(r *LaneRequest) { r.Within = lanes }
}

func (f *fixture) lane(inst InstanceID, name string, ticket uint64, opts ...laneOpt) LaneResult {
	f.t.Helper()
	req := LaneRequest{Guest: "alice", Instance: inst, Lane: name, Ticket: ticket, What: "cargo test"}
	for _, o := range opts {
		o(&req)
	}
	res, err := f.s.TakeLane(f.now, req)
	if err != nil {
		f.t.Fatalf("TakeLane(%+v): %v", req, err)
	}
	return res
}

func (f *fixture) leaveLane(inst InstanceID, name string, ticket uint64, run *LaneRun) LaneUser {
	f.t.Helper()
	was, err := f.s.LeaveLane(f.now, "alice", inst, name, ticket, run)
	if err != nil {
		f.t.Fatalf("LeaveLane: %v", err)
	}
	return was
}

// pass lets time go by with the hub's sweeper running, and the commands with
// these tickets calling in every two seconds as mora turn does.
func (f *fixture) pass(d time.Duration, inst InstanceID, name string, tickets ...uint64) {
	f.t.Helper()
	for end := f.now.Add(d); f.now.Before(end); {
		f.tick(2 * time.Second)
		f.s.Advance(f.now)
		for _, ticket := range tickets {
			f.lane(inst, name, ticket)
		}
	}
}

func wantLane(t *testing.T, what string, res LaneResult, state LaneState, ahead int) {
	t.Helper()
	if res.State != state || res.Ahead != ahead {
		t.Fatalf("%s: %+v, want %s with %d ahead", what, res, state, ahead)
	}
}

func TestLanesGoInTheOrderTheyWereAskedFor(t *testing.T) {
	f := newFixture(t)
	one := f.lane(window1, "Rust", 0)
	wantLane(t, "the first", one, LaneYours, 0)
	f.tick(3 * time.Second)
	two := f.lane(window2, "rust", 0)
	wantLane(t, "the second", two, LaneWaiting, 1)
	if two.Now != (LaneUser{Instance: "claude 1", What: "cargo test", For: 3 * time.Second}) {
		t.Fatalf("it waits for %+v", two.Now)
	}
	three := f.lane("", "rust", 0)
	wantLane(t, "the user", three, LaneWaiting, 2)
	urgent := f.lane(window2, "rust", 0, asFirst)
	wantLane(t, "one that goes first", urgent, LaneWaiting, 1)
	wantLane(t, "another that goes first", f.lane("", "rust", 0, asFirst), LaneWaiting, 2)
	wantLane(t, "the second, asking again", f.lane(window2, "rust", two.Ticket), LaneWaiting, 3)
	wantLane(t, "another lane", f.lane(window2, "ui", 0), LaneYours, 0)

	f.leaveLane(window1, "rust", one.Ticket, nil)
	wantLane(t, "the one that goes first, once it is free", f.lane(window2, "rust", urgent.Ticket), LaneYours, 0)
	wantLane(t, "a ticket that was given back", f.lane(window1, "rust", one.Ticket), LaneLost, 0)

	info := f.s.Lanes(f.now, "alice")
	if len(info) != 2 || info[0].Lane != "Rust" || info[0].Now.Instance != "claude 2" || len(info[0].Waiting) != 3 || info[1].Lane != "ui" {
		t.Fatalf("lanes = %+v", info)
	}
	if got := f.s.Lanes(f.now, "bob"); len(got) != 0 {
		t.Fatalf("bob sees %+v; alice's lanes run on her machine", got)
	}
	if _, err := f.s.TakeLane(f.now, LaneRequest{Guest: "bob", Lane: "rust"}); err != nil || len(f.s.Lanes(f.now, "bob")) != 1 {
		t.Fatalf("bob's own rust lane: %v", err)
	}
}

func TestLaneNames(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxLanes = 2; c.MaxLaneQueue = 2 })
	for _, name := range []string{"", "  ", "-x", "a;b", "a\nb", "a/b", strings.Repeat("x", 41)} {
		if _, err := f.s.TakeLane(f.now, LaneRequest{Guest: "alice", Lane: name}); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%q: %v, want it refused", name, err)
		}
	}
	f.lane(window1, "unreal-editor", 0)
	f.lane(window1, " GPU 0 ", 0)
	if _, err := f.s.TakeLane(f.now, LaneRequest{Guest: "alice", Lane: "third"}); err == nil || !strings.Contains(err.Error(), "Use one of them: GPU 0, unreal-editor") {
		t.Errorf("a lane too many: %v", err)
	}
	f.lane(window2, "gpu 0", 0)
	if _, err := f.s.TakeLane(f.now, LaneRequest{Guest: "alice", Lane: "gpu 0"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("one in line too many: %v", err)
	}
	if _, err := f.s.TakeLane(f.now, LaneRequest{Guest: "mallory", Lane: "x"}); !errors.Is(err, ErrUnknownGuest) {
		t.Errorf("unknown guest: %v", err)
	}
	if _, err := f.s.TakeLane(f.now, LaneRequest{Guest: "alice", Instance: "x/y", Lane: "x"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("bad agent: %v", err)
	}
}

func TestACommandThatFallsSilentLosesItsTurn(t *testing.T) {
	f := newFixture(t)
	one, two, three := f.lane(window1, "rust", 0), f.lane(window2, "rust", 0), f.lane(window2, "rust", 0)

	f.pass(28*time.Second, window2, "rust", three.Ticket)
	wantLane(t, "just before", f.lane(window2, "rust", three.Ticket), LaneWaiting, 2)
	f.pass(4*time.Second, window2, "rust", three.Ticket)
	wantLane(t, "after 30 silent seconds of both before it", f.lane(window2, "rust", three.Ticket), LaneYours, 0)
	for _, ticket := range []uint64{one.Ticket, two.Ticket} {
		wantLane(t, "one that was silent", f.lane(window1, "rust", ticket), LaneLost, 0)
	}
}

// The commands and the hub run on one machine. When it sleeps, or the hub was
// restarted, nobody could call in.
func TestASleepingMachineEndsNoTurn(t *testing.T) {
	f := newFixture(t)
	one, two := f.lane(window1, "rust", 0), f.lane(window2, "rust", 0)
	f.pass(10*time.Second, window1, "rust", one.Ticket, two.Ticket)
	f.tick(8 * time.Hour)
	f.s.Advance(f.now)
	wantLane(t, "the running one", f.lane(window1, "rust", one.Ticket), LaneYours, 0)
	wantLane(t, "the waiting one", f.lane(window2, "rust", two.Ticket), LaneWaiting, 1)
	f.pass(32*time.Second, window2, "rust", two.Ticket)
	wantLane(t, "the waiting one, once the other really is silent", f.lane(window2, "rust", two.Ticket), LaneYours, 0)
}

func TestAnAgentHoldsATurnWithoutACommand(t *testing.T) {
	start := func(t *testing.T) *fixture {
		f := newFixture(t)
		f.resume("a1", window1)
		f.resume("a2", window2)
		wantLane(t, "taking it", f.lane(window1, "editor", 0, asHold), LaneYours, 0)
		return f
	}
	free := func(f *fixture) bool {
		f.s.Advance(f.now)
		lanes := f.s.Lanes(f.now, "alice")
		return len(lanes) == 0
	}
	t.Run("it and its own commands", func(t *testing.T) {
		f := start(t)
		first := f.lane(window1, "editor", 0, asHold)
		wantLane(t, "taking it again", first, LaneYours, 0)
		if res := f.lane(window1, "editor", 0); res.State != LaneYours || res.Ticket != 0 {
			t.Fatalf("a command of its own: %+v, want it to run without a turn of its own", res)
		}
		wantLane(t, "another window", f.lane(window2, "editor", 0), LaneWaiting, 1)
		if _, err := f.s.LeaveLane(f.now, "alice", window2, "editor", 0, nil); !errors.Is(err, ErrNotFound) {
			t.Fatalf("another window ending it: %v", err)
		}
		if was := f.leaveLane(window1, "editor", 0, nil); was.Instance != "claude 1" || !was.Hold {
			t.Fatalf("it ended %+v", was)
		}
	})
	t.Run("while it works", func(t *testing.T) {
		f := start(t)
		for range 12 { // an hour
			f.tick(5 * time.Minute)
			f.active(window1, "a1")
		}
		if free(f) {
			t.Fatal("a working agent lost its turn")
		}
	})
	for name, stop := range map[string]func(f *fixture) time.Duration{
		"its own turn is over":    func(f *fixture) time.Duration { f.endTurn(window1, "a1"); return f.s.cfg.Grace },
		"its window closed":       func(f *fixture) time.Duration { f.s.EndSession(f.now, "alice", "a1"); return f.s.cfg.Grace },
		"it crashed":              func(f *fixture) time.Duration { return f.s.cfg.ActiveTTL + f.s.cfg.Grace },
		"it has had it for hours": func(f *fixture) time.Duration { return 0 },
	} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			left := stop(f)
			if left == 0 {
				for f.now.Before(t0.Add(f.s.cfg.MaxAge - time.Minute)) {
					f.tick(time.Minute)
					f.active(window1, "a1")
				}
				left = time.Minute
			}
			f.tick(left - time.Second)
			if free(f) {
				t.Fatal("it lost its turn too early")
			}
			f.tick(time.Second)
			if !free(f) {
				t.Fatalf("it still has its turn: %+v", f.s.Lanes(f.now, "alice"))
			}
		})
	}
	t.Run("one without hooks", func(t *testing.T) {
		f := newFixture(t)
		f.lane(window1, "editor", 0, asHold)
		f.tick(16 * time.Minute)
		f.active(window1, "") // an MCP call
		f.tick(16 * time.Minute)
		if free(f) {
			t.Fatal("it lost its turn though it called in")
		}
		f.tick(2 * time.Minute)
		if !free(f) {
			t.Fatal("it still has its turn")
		}
	})
	t.Run("the user, from a terminal", func(t *testing.T) {
		f := newFixture(t)
		f.lane("", "editor", 0, asHold)
		f.tick(3 * time.Hour)
		if free(f) {
			t.Fatal("the user lost the turn; they may just be working in the editor")
		}
		wantLane(t, "an agent meanwhile", f.lane(window1, "editor", 0), LaneWaiting, 1)
		if was := f.leaveLane("", "editor", 0, nil); was.Instance != "" {
			t.Fatalf("it ended %+v", was)
		}
	})
	t.Run("a wait for it counts as a command", func(t *testing.T) {
		f := start(t)
		two := f.lane(window2, "editor", 0, asHold)
		f.pass(40*time.Second, window1, "editor")
		wantLane(t, "a wait that was killed", f.lane(window2, "editor", two.Ticket), LaneLost, 0)
	})
}

// The command got in line before its own agent's turn began. Behind that turn it
// would wait for an agent that may be waiting for it.
func TestACommandDoesNotWaitForItsOwnAgentsTurn(t *testing.T) {
	f := newMessageFixture(t)
	hold := func(req *LaneRequest) { req.Hold = true }
	other := f.lane(alice2, "rust", 0)
	take := f.lane(alice1, "rust", 0, hold)
	command, theirs := f.lane(alice1, "rust", 0), f.lane(alice2, "rust", 0)
	f.leaveLane(alice2, "rust", other.Ticket, nil)
	wantLane(t, "its command, before it knows that its turn began", f.lane(alice1, "rust", command.Ticket), LaneWaiting, 1)
	wantLane(t, "the agent that asked for a turn", f.lane(alice1, "rust", take.Ticket, hold), LaneYours, 0)
	if again := f.lane(alice1, "rust", 0, hold); again.State != LaneYours || again.Ticket != take.Ticket {
		t.Fatalf("asking for it again gives %+v, want the turn it has", again)
	}

	if got := f.lane(alice1, "rust", command.Ticket); got.State != LaneYours || got.Ticket != 0 {
		t.Fatalf("its command gets %+v, want it to run inside that turn", got)
	}
	wantLane(t, "another agent's command", f.lane(alice2, "rust", theirs.Ticket), LaneWaiting, 1)
	f.leaveLane(alice1, "rust", take.Ticket, nil)
	wantLane(t, "the one that is next", f.lane(alice2, "rust", theirs.Ticket), LaneYours, 0)
}

func TestTheUserCanEndAnyTurn(t *testing.T) {
	f := newFixture(t)
	one := f.lane(window1, "rust", 0)
	if was := f.leaveLane("", "RUST", 0, nil); was.Instance != "claude 1" || was.What != "cargo test" {
		t.Fatalf("it ended %+v", was)
	}
	wantLane(t, "the command", f.lane(window1, "rust", one.Ticket), LaneLost, 0)
	if _, err := f.s.LeaveLane(f.now, "alice", "", "rust", 0, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("with nobody left: %v", err)
	}
}

func TestCommandsInsideOneAnother(t *testing.T) {
	ask := func(f *fixture, inst InstanceID, lane string, within ...string) error {
		_, err := f.s.TakeLane(f.now, LaneRequest{Guest: "alice", Instance: inst, Lane: lane, What: "x", Within: within})
		return err
	}
	t.Run("the same lane", func(t *testing.T) {
		f := newFixture(t)
		f.lane(window1, "rust", 0)
		if res := f.lane(window1, "rust", 0, inside("Rust")); res.State != LaneYours || res.Ticket != 0 {
			t.Fatalf("%+v; waiting for itself would never end", res)
		}
	})
	t.Run("two that wait for each other", func(t *testing.T) {
		f := newFixture(t)
		f.lane(window1, "rust", 0)
		f.lane(window2, "ui", 0)
		if err := ask(f, window1, "ui", "rust"); err != nil {
			t.Fatal(err)
		}
		if err := ask(f, window2, "rust", "ui"); !errors.Is(err, ErrStuck) || !strings.Contains(err.Error(), "alice (claude 1) has its turn on rust") {
			t.Fatalf("err = %v, want it refused: neither would go on", err)
		}
		if err := ask(f, window2, "rust"); err != nil {
			t.Fatalf("a command outside both can wait: %v", err)
		}
	})
	t.Run("a longer circle", func(t *testing.T) {
		f := newFixture(t)
		for i, lane := range []string{"a", "b", "c"} {
			f.lane(InstanceID(fmt.Sprintf("claude:%d:1", i+1)), lane, 0)
		}
		if err := errors.Join(ask(f, "claude:1:1", "b", "a"), ask(f, "claude:2:1", "c", "b")); err != nil {
			t.Fatal(err)
		}
		if err := ask(f, "claude:3:1", "a", "c"); !errors.Is(err, ErrStuck) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestHowALaneRunEnded(t *testing.T) {
	f := newFixture(t)
	f.open("alice", "session:other")
	f.open("bob", "mcp")
	one, two := f.lane(window1, "rust", 0), f.lane(window2, "rust", 0)
	f.leaveLane(window2, "rust", two.Ticket, &LaneRun{Exit: 1}) // it gave up waiting, so nothing ran
	if last := f.s.Lanes(f.now, "alice")[0].Last; last != nil {
		t.Fatalf("a command that never had its turn left %+v", last)
	}
	f.leaveLane(window1, "rust", one.Ticket, &LaneRun{Exit: 101, Took: 12 * time.Minute, Head: "6692a0f", Uncommitted: 3, Changed: []string{"src/a.rs"}})

	const want = "alice (claude 1) ran cargo test in the rust lane: failed with exit code 101 after 12m, on 6692a0f with 3 uncommitted files. Changed while it ran, so it may have seen an older version: src/a.rs"
	b, err := f.s.Notices(f.now, NoticeQuery{Guest: "alice", Instance: window2, Channel: "session:other"})
	if err != nil || len(b.Events) != 1 || b.Events[0].Message != want {
		t.Fatalf("her other window hears %+v, %v\nwant %q", b.Events, err, want)
	}
	if got := f.notices("bob", "mcp"); len(got) != 0 {
		t.Fatalf("bob hears of alice's command line: %+v", got)
	}

	f.tick(5 * time.Minute)
	last := f.s.Lanes(f.now, "alice")[0].Last
	if last == nil || last.Instance != "claude 1" || last.What != "cargo test" || last.Ago != 5*time.Minute || last.Exit != 101 {
		t.Fatalf("last = %+v", last)
	}
	f.tick(f.s.cfg.RecordTTL)
	if got := f.s.Lanes(f.now, "alice"); len(got) != 0 {
		t.Fatalf("a day later: %+v", got)
	}
}

func TestLaneRunOutcome(t *testing.T) {
	for want, run := range map[string]LaneRun{
		"ok":                               {},
		"ok, on 6692a0f":                   {Took: 30 * time.Second, Head: "6692a0f"},
		"failed with exit code 2 after 1m": {Exit: 2, Took: time.Minute},
		"ok. Changed while it ran, so it may have seen an older version: a, b, c, d, e and 2 more": {Changed: strings.Split("abcdefg", "")},
	} {
		if got := run.Outcome(); got != want {
			t.Errorf("%+v: %q, want %q", run, got, want)
		}
	}
}

func TestLanesAndThoseWhoLeave(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	f.lane(window1, "editor", 0, asHold)
	f.resume("a1", window2) // the conversation goes on in another window
	if got := f.s.Lanes(f.now, "alice")[0].Now.Instance; got != "claude 2" {
		t.Fatalf("the turn is %q's", got)
	}
	f.leaveLane(window2, "editor", 0, nil)

	f.lane(window1, "rust", 0)
	if err := f.s.RemoveGuest(f.now, "alice", "left"); err != nil || len(f.s.lanes) != 0 {
		t.Fatalf("%v, lanes = %v", err, f.s.lanes)
	}
	if !slices.Equal(f.s.laneNames("alice"), nil) {
		t.Fatal("names survived")
	}
}
