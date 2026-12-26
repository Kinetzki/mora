package state

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// An agent that finished its turn does nothing until someone prompts it, so it
// shouldn't keep its files: what it didn't change is freed, and what it changed
// and didn't commit is left for its user's other agents.

func (f *fixture) agentEdit(inst InstanceID, session, path string) ClaimResult {
	f.t.Helper()
	return f.claim(ClaimRequest{Guest: "alice", Session: SessionID(session), Instance: inst, Agent: "claude", Branch: "main", Paths: refs(path), Edit: true})
}

func (f *fixture) endTurn(inst InstanceID, session string) {
	f.t.Helper()
	if err := f.s.EndTurn(f.now, "alice", inst, SessionID(session)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) active(inst InstanceID, session string) {
	f.t.Helper()
	if err := f.s.AgentActive(f.now, "alice", inst, SessionID(session)); err != nil {
		f.t.Fatal(err)
	}
}

// held describes alice's lease on each path: held, left (parked) or free.
func (f *fixture) held(paths ...string) string {
	f.t.Helper()
	var out []string
	for _, p := range paths {
		switch l := f.lease("alice", p); {
		case l == nil:
			out = append(out, "free")
		case l.Parked:
			out = append(out, "left")
		default:
			out = append(out, "held")
		}
	}
	return strings.Join(out, " ")
}

func (f *fixture) wantHeld(why, want string, paths ...string) {
	f.t.Helper()
	if got := f.held(paths...); got != want {
		f.t.Fatalf("%s: %v are %q, want %q", why, paths, got, want)
	}
}

func (f *fixture) messages(typ EventType) []string {
	var out []string
	for e := range f.s.feed.after(0) {
		if e.Type == typ {
			out = append(out, e.Message)
		}
	}
	return out
}

func TestAFinishedSessionLetsGoOfItsFiles(t *testing.T) {
	// alice's first window claimed three files and changed two, one of which it
	// committed. Its turn is over.
	start := func(t *testing.T) *fixture {
		f := newFixture(t)
		f.window("alice", "s1", window1)
		f.window("alice", "s2", window2)
		f.agentClaim(window1, "login", "changed.go", "committed.go", "untouched.go")
		f.agentEdit(window1, "s1", "changed.go")
		f.agentEdit(window1, "s1", "committed.go")
		f.agentCommit("alice", window1, "c0ffee1", "committed.go")
		f.endTurn(window1, "s1")
		return f
	}
	all := []string{"changed.go", "committed.go", "untouched.go"}

	t.Run("after the grace period: free unless changed", func(t *testing.T) {
		f := start(t)
		f.tick(f.s.cfg.Grace - time.Second)
		f.wantHeld("a moment before", "held held held", all...)
		f.tick(time.Second)
		f.wantHeld("after the grace period", "left free free", all...)

		if res := f.take("bob", "main", "untouched.go", "committed.go"); !res.Granted {
			t.Fatalf("bob: %+v, want the unchanged files", res)
		}
		if res := f.take("bob", "main", "changed.go"); res.Granted || !res.Paths[0].Holders[0].Parked {
			t.Fatalf("bob: %+v; the uncommitted file must stay out of a teammate's reach", res)
		}
		if res := f.agentClaim(window2, "logout", "changed.go"); !res.Granted {
			t.Fatalf("alice's other window: %+v, want it to take the file", res)
		}
	})

	t.Run("a prompt in time keeps everything", func(t *testing.T) {
		f := start(t)
		f.tick(f.s.cfg.Grace - time.Second)
		f.active(window1, "s1")
		f.tick(f.s.cfg.ActiveTTL - time.Second)
		f.wantHeld("while it works on the next prompt", "held held held", all...)
	})

	t.Run("a mora call is a sign of work too", func(t *testing.T) {
		f := start(t)
		f.tick(time.Minute)
		f.active(window1, "") // mora mcp doesn't know the conversation
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after a tool call", "held held held", all...)
	})

	t.Run("another conversation of the agent keeps them", func(t *testing.T) {
		for how, stop := range map[string]func(f *fixture){
			"it finishes": func(f *fixture) { f.endTurn(window1, "s9") },
			"it closes":   func(f *fixture) { f.closeWindow("alice", "s9") },
		} {
			f := start(t) // all chats of one Cursor window are one agent
			f.window("alice", "s9", window1)
			f.active(window1, "s9")
			f.endTurn(window1, "s1")
			f.tick(f.s.cfg.Grace)
			f.wantHeld("while s9 is at work", "held held held", all...)
			f.active(window1, "") // a tool call, which can only be s9's
			stop(f)
			f.tick(f.s.cfg.Grace)
			f.wantHeld("once "+how, "left free free", all...)
		}
	})

	t.Run("compacting or resuming the conversation isn't work", func(t *testing.T) {
		for _, inst := range []InstanceID{window1, "claude:4300:3"} {
			f := start(t)
			f.tick(time.Minute)
			f.window("alice", "s1", inst)
			f.tick(f.s.cfg.Grace - time.Minute)
			f.wantHeld("with s1 in "+string(inst), "left free free", all...)
		}
	})

	t.Run("nor is what another window's shell changes", func(t *testing.T) {
		f := start(t)
		f.tick(time.Minute)
		f.active(window2, "s2")
		f.edit("alice", "s2", "main", "changed.go") // such as a formatter that goes over every file
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after the formatter ran", "left free free", all...)
	})

	t.Run("a closed conversation doesn't come back to life", func(t *testing.T) {
		f := start(t)
		f.closeWindow("alice", "s1")
		f.endTurn(window1, "s1") // its hook was slow
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after it closed", "left free free", all...)
		if f.s.KnownSession("alice", "s1") {
			t.Fatal("the closed conversation is still known")
		}
	})

	t.Run("one the hub hasn't heard of", func(t *testing.T) {
		f := newFixture(t) // the session was hosted in the middle of its turn
		f.agentClaim(window1, "login", "untouched.go")
		f.endTurn(window1, "s1")
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after its turn", "free", "untouched.go")
	})

	t.Run("one whose process can't be told", func(t *testing.T) {
		f := newFixture(t)
		f.window("alice", "s2", window2)
		f.heard("alice", window2)
		f.agentEdit("", "s1", "changed.go")
		f.endTurn("", "s1")
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after its turn", "left", "changed.go")
		if got := f.heard("alice", window2); len(got) != 1 || !strings.HasPrefix(got[0], "alice finished its turn with uncommitted changes in changed.go.") {
			t.Fatalf("the other window hears %q", got)
		}
	})

	t.Run("files only its shell changed", func(t *testing.T) {
		f := start(t)
		f.active(window1, "s1")
		f.edit("alice", "s1", "main", "generated.go") // a shell diff names no agent
		f.endTurn(window1, "s1")
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after its turn", "left", "generated.go")
	})

	t.Run("a claim by hand stays", func(t *testing.T) {
		f := start(t)
		f.claim(ClaimRequest{Guest: "alice", Branch: "main", Paths: refs("by-hand.go"), Source: SourceCLI, Hold: time.Hour})
		f.endTurn(window1, "s1")
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after the turn", "held", "by-hand.go")
	})

	t.Run("no renewal past the age limit", func(t *testing.T) {
		f := start(t)
		l := f.lease("alice", "changed.go")
		l.GrantedAt = f.now.Add(time.Minute - f.s.cfg.MaxAge)
		f.active(window1, "s1")
		f.endTurn(window1, "s1")
		if left := l.Deadline.Sub(f.now); left != time.Minute {
			t.Fatalf("%v left, want the minute up to the limit", left)
		}
	})

	t.Run("bad ids", func(t *testing.T) {
		f := start(t)
		for _, err := range []error{
			f.s.EndTurn(f.now, "alice", "not an id", "s1"),
			f.s.EndTurn(f.now, "alice", window1, ""),
			f.s.EndTurn(f.now, "nobody", window1, "s1"),
		} {
			if err == nil {
				t.Error("no error")
			}
		}
	})
}

func TestLettingGoIsToldOnce(t *testing.T) {
	f := newFixture(t)
	f.window("alice", "s1", window1)
	f.window("alice", "s2", window2)
	f.heard("alice", window1)
	f.heard("alice", window2)
	f.agentClaim(window1, "login", "a.go", "b.go", "c.go", "d.go", "e.go", "x.go", "y.go")
	for _, p := range []string{"a.go", "b.go", "c.go", "d.go", "e.go"} {
		f.agentEdit(window1, "s1", p)
	}
	f.endTurn(window1, "s1")
	f.heard("alice", window2)
	f.tick(f.s.cfg.Grace)
	f.s.Advance(f.now)

	const left = "alice (claude 1) finished its turn with uncommitted changes in 5 files (a.go, b.go, c.go and 2 more). " +
		"Until they are committed, released or unlocked, only alice's sessions can take them"
	const freed = "alice (claude 1) finished its turn, which frees x.go and y.go"
	if got := append(f.messages(EventLeaseParked), f.messages(EventLeaseExpired)...); !slices.Equal(got, []string{left, freed}) {
		t.Fatalf("the feed says\n%s\nwant one line for what is left and one for what is free", strings.Join(got, "\n"))
	}
	if got := f.heard("alice", window2); !slices.Equal(got, []string{left, freed}) {
		t.Fatalf("the other window hears %q", got)
	}
	if got := f.heard("alice", window1); len(got) != 0 {
		t.Fatalf("the finished window hears %q; it is told at its next prompt instead", got)
	}

	told := func() string {
		var out []string
		for _, p := range f.s.TakeLetGo(f.now, "alice", "s1") {
			out = append(out, p.Display())
		}
		return strings.Join(out, " ")
	}
	if got := told(); got != "a.go b.go c.go d.go e.go x.go y.go" {
		t.Fatalf("the finished window is told of %q", got)
	}
	if got := told(); got != "" {
		t.Fatalf("it is told again: %q", got)
	}

	f.agentEdit(window1, "s1", "a.go")
	f.agentEdit(window1, "s1", "b.go")
	f.endTurn(window1, "s1")
	f.tick(f.s.cfg.Grace)
	f.agentEdit(window2, "s2", "b.go")
	f.active(window1, "s1")
	f.agentEdit(window1, "s1", "a.go")
	if got := told(); got != "b.go" {
		t.Fatalf("it is told of %q, want only the file it hasn't taken again", got)
	}
}

func TestLettingGoForOtherReasonsIsOneLineToo(t *testing.T) {
	tests := []struct {
		name string
		end  func(f *fixture)
		want string
	}{
		{"idle in the middle of a turn", func(f *fixture) { f.tick(f.s.cfg.ActiveTTL) }, "alice (claude 1) has been idle for 15m with uncommitted changes in a.go and b.go."},
		{"its window closed", func(f *fixture) { f.closeWindow("alice", "s1"); f.tick(f.s.cfg.Grace) }, "alice (claude 1) ended its session with uncommitted changes in a.go and b.go."},
		{"at the age limit", func(f *fixture) {
			for range int(f.s.cfg.MaxAge / (10 * time.Minute)) {
				f.tick(10 * time.Minute)
				f.active(window1, "s1")
			}
		}, "alice (claude 1) reached the 4h limit with uncommitted changes in a.go and b.go."},
		{"claimed by hand for an hour", func(f *fixture) {
			f.claim(ClaimRequest{Guest: "alice", Branch: "main", Paths: refs("a.go", "b.go"), Source: SourceCLI, Hold: time.Hour})
			f.tick(time.Hour)
		}, "alice (claude 1) let a claim run out with uncommitted changes in a.go and b.go."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.window("alice", "s1", window1)
			f.agentEdit(window1, "s1", "a.go")
			f.agentEdit(window1, "s1", "b.go")
			tt.end(f)
			f.s.Advance(f.now)
			if got := f.messages(EventLeaseParked); len(got) != 1 || !strings.HasPrefix(got[0], tt.want) {
				t.Fatalf("the feed says %q, want one line starting with %q", got, tt.want)
			}
			if got := f.s.TakeLetGo(f.now, "alice", "s1"); len(got) != 0 {
				t.Fatalf("TakeLetGo = %v; its notices say this already", got)
			}
			f.tick(f.s.cfg.ParkedTTL)
			f.s.Advance(f.now)
			const lapsed = "alice (claude 1)'s uncommitted changes in a.go and b.go no longer block anyone: nobody touched them for 4h. They may still be in alice's clone"
			if got := f.messages(EventLeaseExpired); !slices.Equal(got, []string{lapsed}) {
				t.Fatalf("after 4h more the feed says %q", got)
			}
		})
	}
}

func TestTakingOverWhatAFinishedSessionLeft(t *testing.T) {
	start := func(t *testing.T) *fixture {
		f := newFixture(t)
		f.window("alice", "s1", window1)
		f.window("alice", "s2", window2)
		f.agentClaim(window1, "login", "a.go")
		f.agentEdit(window1, "s1", "a.go")
		f.endTurn(window1, "s1")
		f.tick(f.s.cfg.Grace)
		f.s.Advance(f.now)
		f.heard("alice", window1)
		return f
	}

	t.Run("the next agent is told what is in the file", func(t *testing.T) {
		f := start(t)
		res := f.agentEdit(window2, "s2", "a.go")
		if want := []string{"a.go has uncommitted changes that alice (claude 1) left in it: read it before you change it, and keep them"}; !res.Granted || !slices.Equal(res.Paths[0].Warnings, want) {
			t.Fatalf("%+v, want it granted with %q", res, want)
		}
		if l := f.lease("alice", "a.go"); l.Instance != window2 || l.Intent != autoIntent || !l.Edited {
			t.Fatalf("lease = %+v, want it window 2's, without window 1's intent and still marked changed", l)
		}
		if got := f.heard("alice", window1); !slices.Equal(got, []string{"alice (claude 2) took a.go on main: " + autoIntent}) {
			t.Fatalf("window 1 hears %q", got)
		}
		if res := f.agentEdit(window1, "s1", "a.go"); res.Granted {
			t.Fatal("window 1 edits a file that window 2 took over")
		}
	})

	t.Run("its own agent just goes on", func(t *testing.T) {
		f := start(t)
		if res := f.agentEdit(window1, "s1", "a.go"); !res.Granted || len(res.Paths[0].Warnings) != 0 {
			t.Fatalf("%+v, want it granted without a word", res)
		}
		if l := f.lease("alice", "a.go"); l.Intent != "login" {
			t.Fatalf("intent = %q, want its own", l.Intent)
		}
	})

	t.Run("the developer picks it up without a word", func(t *testing.T) {
		f := start(t)
		if res := f.take("alice", "main", "a.go"); !res.Granted || len(res.Paths[0].Warnings) != 0 {
			t.Fatalf("%+v, want it granted without a word", res)
		}
		if l := f.lease("alice", "a.go"); l.Instance != "" || len(l.Sessions) != 0 {
			t.Fatalf("lease = %+v, want it the developer's alone", l)
		}
	})

	t.Run("from a claim by hand, it follows the agent that took it", func(t *testing.T) {
		f := start(t)
		f.claim(ClaimRequest{Guest: "alice", Branch: "main", Paths: refs("b.go"), Source: SourceCLI, Hold: time.Hour, Edit: true})
		f.tick(time.Hour)
		f.agentEdit(window2, "s2", "b.go")
		f.endTurn(window2, "s2")
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after window 2's turn", "left", "b.go")
	})

	t.Run("closing the first window takes nothing from the second", func(t *testing.T) {
		f := start(t)
		f.active(window1, "s1")
		f.edit("alice", "s1", "main", "b.go") // window 1's shell
		// Through MCP, which attaches no conversation.
		f.agentClaim(window2, "logout", "a.go", "b.go")
		f.closeWindow("alice", "s1")
		f.tick(f.s.cfg.Grace)
		f.wantHeld("after window 1 closed", "held held", "a.go", "b.go")
	})
}

func TestWaitingForAFinishedSession(t *testing.T) {
	f := newFixture(t)
	f.window("alice", "s1", window1)
	f.window("alice", "s2", window2)
	f.agentClaim(window1, "login", "a.go")
	f.agentEdit(window1, "s1", "a.go")
	if f.agentClaim(window2, "logout", "a.go").Granted || f.take("bob", "main", "a.go").Granted {
		t.Fatal("setup: window 1 holds a.go")
	}
	f.heard("alice", window2)
	f.open("bob", "mcp")
	f.endTurn(window1, "s1")
	f.tick(f.s.cfg.Grace)
	f.s.Advance(f.now)

	const free = "a.go is free for alice's sessions: alice (claude 1) left uncommitted changes in it and isn't working on it now"
	if got := f.heard("alice", window2); !slices.Contains(got, free) {
		t.Fatalf("the waiting window hears %q, want %q", got, free)
	}
	for _, e := range f.notices("bob", "mcp") {
		if e.Type == EventFileAvailable {
			t.Fatalf("bob hears %q, but the file is still held for him", e.Message)
		}
	}
	if ws := f.s.waiters["a.go"]; len(ws) != 1 {
		t.Fatalf("waiters = %v, want bob only", ws)
	}
	if got := f.wanted("alice", string(window2)); len(got) != 1 {
		t.Fatalf("alice's working agent is told %q, want that bob waits for a.go", got)
	}
}

func TestAFinishedTurnStartsTheSessionsThatWatch(t *testing.T) {
	start := func(t *testing.T) (*fixture, *listeningWindow) {
		f := newFixture(t)
		f.window("alice", "s1", window1)
		f.window("alice", "s2", window2)
		f.setRole(RoleRequest{Guest: "alice", Instance: window2, Name: "test runner", Watch: true})
		tester := f.listener("alice", window2)
		tester.waits("nothing is finished")
		return f, tester
	}
	lapse := func(f *fixture) { f.tick(f.s.cfg.Grace); f.s.Advance(f.now); f.tick(f.s.cfg.StartQuiet) }

	t.Run("with what it changed and didn't release", func(t *testing.T) {
		f, tester := start(t)
		f.agentClaim(window1, "login", "a.go", "untouched.go")
		f.agentEdit(window1, "s1", "a.go")
		f.endTurn(window1, "s1")
		lapse(f)
		res := tester.works("window 1 finished")
		if got := done(res); !slices.Equal(got, []string{"alice (claude 1): a.go, "}) || !res.Finished[0].Left {
			t.Fatalf("started for %q (%+v), want the file it changed, and that it was left", got, res.Finished)
		}
	})

	t.Run("also when it closed right after, as claude -p does", func(t *testing.T) {
		f, tester := start(t)
		f.agentEdit(window1, "s1", "a.go")
		f.endTurn(window1, "s1")
		f.closeWindow("alice", "s1")
		f.tick(f.s.cfg.Grace)
		lapse(f)
		if got := done(tester.works("window 1 finished and closed")); !slices.Equal(got, []string{"alice (claude 1): a.go, "}) {
			t.Fatalf("started for %q", got)
		}
	})

	t.Run("with what it released before, too", func(t *testing.T) {
		f, tester := start(t)
		f.agentClaim(window1, "login", "a.go", "untouched.go")
		f.agentRelease("alice", window1, "login works", "a.go")
		f.endTurn(window1, "s1")
		lapse(f)
		res := tester.works("window 1 finished")
		if got := done(res); !slices.Equal(got, []string{"alice (claude 1): a.go, "}) || res.Finished[0].Left {
			t.Fatalf("started for %q (%+v), want the file it released and nothing left", got, res.Finished)
		}
	})

	t.Run("not when it changed nothing", func(t *testing.T) {
		f, tester := start(t)
		f.agentClaim(window1, "login", "untouched.go")
		f.endTurn(window1, "s1")
		lapse(f)
		tester.waits("window 1 changed nothing")
	})

	t.Run("not twice after a release", func(t *testing.T) {
		f, tester := start(t)
		f.agentEdit(window1, "s1", "a.go")
		f.agentRelease("alice", window1, "login works", "a.go")
		f.endTurn(window1, "s1")
		lapse(f)
		if got := done(tester.works("window 1 released")); !slices.Equal(got, []string{"alice (claude 1): a.go, login works"}) {
			t.Fatalf("started for %q", got)
		}
		lapse(f)
		tester.waits("the turn's end adds nothing")
	})

	t.Run("never for its own files", func(t *testing.T) {
		f, tester := start(t)
		f.agentEdit(window2, "s2", "report.md")
		f.edit("alice", "s2", "main", "generated.go") // its shell's: a lease that names no agent
		f.endTurn(window2, "s2")
		lapse(f)
		tester.waits("the changes are its own")
	})
}
