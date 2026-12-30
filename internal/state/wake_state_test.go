// Spec: docs/design/next-features.tests.md
package state

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// waker is the command that waits for the files one window was denied, once that
// window's turn is over.
type waker struct {
	f      *fixture
	guest  GuestID
	inst   InstanceID
	ticket uint64
}

// turnEnds ends the window's turn, which leaves a new command waiting.
func (f *fixture) turnEnds(guest string, inst InstanceID) *waker {
	f.t.Helper()
	w := &waker{f: f, guest: GuestID(guest), inst: inst}
	if got := w.asks(); got != "waiting" && got != "none" {
		f.t.Fatalf("a new command was answered with %q before it had a ticket", got)
	}
	return w
}

// asks asks once and describes the answer: "waiting", "none", or what is free,
// such as "a.go b.go, c.go" for a claim of two files and one of a third.
func (w *waker) asks() string {
	w.f.t.Helper()
	res, err := w.f.s.Wake(w.f.now, w.guest, w.inst, w.ticket)
	if err != nil {
		w.f.t.Fatalf("Wake: %v", err)
	}
	if msg := invariantViolation(w.f.s, w.f.now); msg != "" {
		w.f.t.Fatal(msg)
	}
	w.ticket = res.Ticket
	if res.State != WakeReady {
		return string(res.State)
	}
	var claims []string
	for _, freed := range res.Freed {
		var files []string
		for _, p := range freed.Files {
			files = append(files, p.Display())
		}
		claims = append(claims, strings.Join(files, " "))
	}
	return strings.Join(claims, ", ")
}

func (w *waker) wants(why, want string) {
	w.f.t.Helper()
	if got := w.asks(); got != want {
		w.f.t.Fatalf("%s: %q, want %q", why, got, want)
	}
}

func TestWakeState(t *testing.T) {
	// Bob's window holds a.go, and alice's first window was denied it.
	denied := func(t *testing.T) *fixture {
		f := newMessageFixture(t)
		f.agentTake("bob", bob1, "a.go")
		f.tick(time.Second)
		if res := f.agentClaim(alice1, "the discount field", "a.go"); res.Granted {
			t.Fatal("a.go isn't held")
		}
		return f
	}

	t.Run("T-WAKESTATE-01: a new command gets its ticket and nothing else", func(t *testing.T) {
		f := denied(t)
		w := f.turnEnds("alice", alice1)
		if w.ticket == 0 {
			t.Fatal("no ticket")
		}
		w.wants("nothing has changed", "waiting")
		f.release("bob", "done", "a.go")
		if late := f.turnEnds("alice", alice1); late.ticket == 0 {
			t.Fatal("the file was free before the turn ended, and its command got no ticket")
		} else {
			late.wants("its first real question", "a.go")
		}
	})

	t.Run("T-WAKESTATE-02: the file is free", func(t *testing.T) {
		for name, free := range map[string]func(f *fixture){
			"released":  func(f *fixture) { f.agentRelease("bob", bob1, "done", "a.go") },
			"unlocked":  func(f *fixture) { f.s.Release(f.now, ReleaseRequest{Guest: "alice", Paths: refs("a.go"), Force: true}) },
			"kicked":    func(f *fixture) { f.s.RemoveGuest(f.now, "bob", "kicked") },
			"idle":      func(f *fixture) { f.tick(f.s.cfg.ActiveTTL - time.Minute) },
			"committed": func(f *fixture) { f.commit("bob", "abc1234", "a.go") },
			"reverted": func(f *fixture) {
				f.s.ReportSnapshot(f.now, Snapshot{Guest: "bob", Complete: true})
			},
		} {
			t.Run(name, func(t *testing.T) {
				f := denied(t)
				if name == "committed" || name == "reverted" { // changed by a window that is gone since
					f.edit("bob", "b1", "main", "a.go")
					f.closeWindow("bob", "b1")
					f.tick(f.s.cfg.Grace)
				}
				w := f.turnEnds("alice", alice1)
				f.tick(time.Minute)
				w.wants("bob has it", "waiting")
				free(f)
				res, err := f.s.Wake(f.now, "alice", alice1, w.ticket)
				if err != nil || res.State != WakeReady || len(res.Freed) != 1 {
					t.Fatalf("%+v, %v", res, err)
				}
				if got := res.Freed[0]; got.Files[0].Display() != "a.go" || got.Why != "the discount field" || got.Waited < time.Minute {
					t.Fatalf("freed = %+v", got)
				}
			})
		}
	})

	t.Run("T-WAKESTATE-03: one denial starts its agent once", func(t *testing.T) {
		f := denied(t)
		w := f.turnEnds("alice", alice1)
		f.release("bob", "done", "a.go")
		w.wants("free", "a.go")
		f.tick(2 * time.Second)
		w.wants("the answer was lost, so it asks again", "a.go")
		f.s.EndWake("alice", alice1) // it did start
		w.wants("its agent is at work", "none")
		f.turnEnds("alice", alice1).wants("the agent didn't take the file after all", "none")
	})

	t.Run("T-WAKESTATE-04: a newer command takes an older one's place", func(t *testing.T) {
		f := denied(t)
		older := f.turnEnds("alice", alice1)
		newer := f.turnEnds("alice", alice1)
		older.wants("the older", "none")
		newer.wants("the newer", "waiting")
		f.s.EndWake("alice", alice1) // the user prompts the agent
		f.release("bob", "done", "a.go")
		newer.wants("its agent is at work", "none")
	})

	t.Run("T-WAKESTATE-05: somebody else was faster", func(t *testing.T) {
		f := denied(t)
		w := f.turnEnds("alice", alice1)
		f.wanted("bob", string(bob1))
		f.release("bob", "done", "a.go")
		f.agentClaim(alice2, "the header", "a.go")
		w.wants("taken again", "waiting")
		if got, want := f.wanted("alice", string(alice2)), []string{"a.go alice (claude 1): the discount field"}; !slices.Equal(got, want) {
			t.Fatalf("the new holder hears %q, want %q", got, want)
		}
		f.agentRelease("alice", alice2, "done", "a.go")
		w.wants("free at last", "a.go")

		f.s.EndWake("alice", alice1)
		f.agentTake("bob", bob1, "a.go")
		f.agentClaim(alice1, "the discount field", "a.go")
		if got := f.messages(EventFileWanted); len(got) != 2 {
			t.Fatalf("it was started and denied the file again, and mora watch shows %q", got)
		}
		w = f.turnEnds("alice", alice1)
		w.wants("denied again", "waiting")
		f.release("bob", "done", "a.go")
		w.wants("a new denial, a new start", "a.go")
	})

	t.Run("T-WAKESTATE-06: the wait is over", func(t *testing.T) {
		for name, end := range map[string]func(f *fixture){
			"it took the file":              func(f *fixture) { f.agentClaim(alice1, "the discount field", "a.go") },
			"its conversation was replaced": func(f *fixture) { f.s.EndWaits("alice", alice1) },
			"it may change no files now": func(f *fixture) {
				if _, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: alice1, Name: "reviewer", ReadOnly: true}); err != nil {
					f.t.Fatal(err)
				}
			},
			"its last conversation closed": func(f *fixture) {
				f.closeWindow("alice", "a1")
				f.tick(f.s.cfg.Grace)
			},
		} {
			t.Run(name, func(t *testing.T) {
				f := denied(t)
				w := f.turnEnds("alice", alice1)
				f.release("bob", "done", "a.go")
				end(f)
				w.wants("nothing to wait for", "none")
				f.turnEnds("alice", alice1).wants("a new command", "none")
			})
		}
		f := denied(t)
		f.turnEnds("alice", alice1)
		f.closeWindow("alice", "a1")
		f.s.EndWake("alice", alice1)
		f.s.EndWake("alice", "claude:9:9") // never heard of
		f.tick(f.s.cfg.Grace)
		f.s.Advance(f.now)
		if len(f.s.wakers) != 0 {
			t.Fatalf("closed windows leave %v behind", f.s.wakers)
		}
	})

	t.Run("T-WAKESTATE-07: mora agent wait does it already", func(t *testing.T) {
		for since, want := range map[time.Duration]string{2 * time.Second: "waiting", 10 * time.Second: "a.go", time.Minute: "a.go"} {
			f := denied(t)
			w := f.turnEnds("alice", alice1)
			ask := ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Paths: refs("a.go"), DryRun: true, Wait: true}
			f.claim(ask)
			f.release("bob", "done", "a.go")
			f.tick(since)
			w.wants(since.String()+" after that command last asked", want)
			if want == "waiting" {
				if res := f.claim(ask); !res.Granted {
					t.Fatalf("mora agent wait = %+v", res)
				}
				w.wants("that command has told the agent", "none")
			}
		}

		f := denied(t)
		f.agentClaim(alice2, "the header", "b.go")
		f.agentClaim(alice1, "one change", "a.go", "b.go")
		f.tick(time.Second)
		f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Paths: refs("b.go"), DryRun: true, Wait: true})
		w := f.turnEnds("alice", alice1)
		f.release("bob", "done", "a.go")
		f.tick(time.Minute)
		w.wants("that command was stopped, and b.go is still held", "waiting")
	})

	t.Run("T-WAKESTATE-08: a person isn't started", func(t *testing.T) {
		f := newMessageFixture(t)
		f.agentTake("bob", bob1, "a.go")
		f.take("alice", "main", "a.go")
		f.turnEnds("alice", "").wants("a terminal", "none")
		f.release("bob", "done", "a.go")
		if len(f.s.waiters) != 0 {
			t.Fatalf("the person's wait outlived the file's holder: %v", f.s.waiters)
		}
	})

	t.Run("T-WAKESTATE-09: waiting keeps no files", func(t *testing.T) {
		f := denied(t)
		f.agentClaim(alice1, "the discount field", "own.go")
		w := f.turnEnds("alice", alice1)
		for range 8 {
			f.tick(2 * time.Minute)
			f.agentTake("bob", bob1, "a.go")
			w.wants("bob goes on", "waiting")
		}
		f.wantHeld("its agent did nothing for 16 minutes", "free", "own.go")
	})

	t.Run("T-WAKESTATE-10: how long a wait lasts", func(t *testing.T) {
		f := denied(t)
		w := f.turnEnds("alice", alice1)
		for range 5 {
			f.pass(f.s.cfg.WaiterTTL-time.Minute, "", "")
			f.agentTake("bob", bob1, "a.go")
			w.wants("it keeps asking", "waiting")
		}
		f.s.EndWake("alice", alice1)
		f.turnEnds("alice", alice1).wants("the user's prompt didn't get it the file", "waiting")

		w = f.turnEnds("alice", alice1)
		f.tick(8 * time.Hour)
		w.wants("the machine slept, and so did the command", "a.go")
		f.agentTake("bob", bob1, "a.go")
		f.agentClaim(alice1, "the discount field", "a.go")
		f.pass(f.s.cfg.WaiterTTL, "", "")
		f.turnEnds("alice", alice1).wants("nobody asked for 15 minutes", "none")

		if err := f.s.RemoveGuest(f.now, "alice", "left"); err != nil || len(f.s.wakers) != 0 {
			t.Fatalf("%v; left behind: %v", err, f.s.wakers)
		}
		if _, err := f.s.Wake(f.now, "alice", alice1, w.ticket); err != ErrUnknownGuest {
			t.Fatalf("a guest who left: %v", err)
		}
	})

	t.Run("T-WAKESTATE-11: files denied together", func(t *testing.T) {
		f := newMessageFixture(t)
		f.agentTake("bob", bob1, "a.go", "c.go")
		f.agentClaim(alice2, "the header", "b.go")
		f.tick(time.Second)
		f.agentClaim(alice1, "one change", "a.go", "b.go", "free.go")
		f.tick(time.Second)
		f.agentClaim(alice1, "another", "c.go")
		w := f.turnEnds("alice", alice1)
		f.agentRelease("bob", bob1, "done", "a.go")
		w.wants("b.go is still held", "waiting")
		f.agentRelease("bob", bob1, "done", "c.go")
		w.wants("the second claim doesn't wait for the first", "c.go")
		f.turnEnds("alice", alice1)

		w = f.turnEnds("alice", alice1)
		f.agentRelease("alice", alice2, "done", "b.go")
		w.wants("both are free", "a.go b.go")

		f = newMessageFixture(t)
		f.agentTake("bob", bob1, "z.go", "a.go")
		f.agentClaim(alice1, "one change", "z.go")
		f.tick(time.Second)
		f.agentClaim(alice1, "another", "a.go")
		w = f.turnEnds("alice", alice1)
		f.release("bob", "done", "a.go", "z.go")
		w.wants("one start for both, the longest wait first", "z.go, a.go")
	})

	t.Run("T-WAKESTATE-12: an agent at work hears it in a notice", func(t *testing.T) {
		reads := func(f *fixture, limit int) {
			t.Helper()
			if _, err := f.s.Notices(f.now, NoticeQuery{Guest: "alice", Instance: alice1, Channel: "a1", Limit: limit}); err != nil {
				t.Fatal(err)
			}
		}
		f := denied(t)
		reads(f, 0)
		f.release("bob", "done", "a.go")
		reads(f, 0)
		f.turnEnds("alice", alice1).wants("it knows", "none")

		f = denied(t)
		reads(f, 0)
		f.release("bob", "done", "a.go") // two events: the release, and that the file is free
		reads(f, 1)
		f.turnEnds("alice", alice1).wants("the notice was left out for lack of room", "a.go")

		f = denied(t)
		reads(f, 0)
		f.release("bob", "done", "a.go")
		f.agentTake("bob", bob1, "a.go")
		reads(f, 0)
		w := f.turnEnds("alice", alice1)
		w.wants("it was free for a moment only", "waiting")
		f.release("bob", "done", "a.go")
		w.wants("free again", "a.go")
	})

	t.Run("T-WAKESTATE-13: one after another", func(t *testing.T) {
		start := func() (*fixture, *waker, *waker) {
			f := denied(t)
			f.agentClaim(alice2, "the header", "a.go")
			one, two := f.turnEnds("alice", alice1), f.turnEnds("alice", alice2)
			f.release("bob", "done", "a.go")
			one.wants("the first to ask", "a.go")
			two.wants("the other one", "waiting")
			f.s.EndWake("alice", alice1)
			return f, one, two
		}
		f, _, two := start()
		f.tick(time.Minute)
		f.agentClaim(alice1, "the discount field", "a.go")
		for range 10 {
			f.tick(10 * time.Minute)
			f.active(alice1, "a1")
			two.wants("the first one has the file", "waiting")
		}

		f, _, two = start()
		f.agentClaim(alice1, "the discount field", "a.go")
		two.wants("the first one has the file", "waiting")
		f.agentRelease("alice", alice1, "done", "a.go")
		two.wants("its turn", "a.go")

		f, _, two = start()
		f.turnEnds("alice", alice1)
		two.wants("the first one doesn't need it any more", "a.go")

		f, _, two = start()
		f.s.cursors[cursorKey{"alice", "a1"}] = 0
		if b, err := f.s.Notices(f.now, NoticeQuery{Guest: "alice", Instance: alice1, Channel: "a1"}); err != nil || !slices.Contains(types(b.Events), EventFileAvailable) {
			t.Fatalf("the first one's notices: %+v, %v", b, err)
		}
		f.tick(f.s.cfg.HeadStart - time.Second)
		two.wants("the first one may still take it", "waiting")
		f.tick(time.Second)
		two.wants("the first one had long enough", "a.go")
	})

	t.Run("T-WAKESTATE-14: a turn that goes on for hours", func(t *testing.T) {
		f := denied(t)
		if _, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: alice1, Name: "test runner"}); err != nil {
			t.Fatal(err)
		}
		for range 12 {
			f.pass(10*time.Minute, "", "")
			f.active(alice1, "a1")
		}
		f.turnEnds("alice", alice1).wants("bob let go of it hours ago, and its role lets it change files", "a.go")
	})

	t.Run("T-WAKESTATE-15: a conversation that moves to another window", func(t *testing.T) {
		f := denied(t)
		old := f.turnEnds("alice", alice1)
		const alice4 = InstanceID("claude:4:4")
		f.closeWindow("alice", "a1")
		f.window("alice", "a1", alice4)
		f.release("bob", "done", "a.go")
		old.wants("the closed window", "none")
		f.turnEnds("alice", alice4).wants("the one it goes on in", "a.go")
	})

	t.Run("T-WAKESTATE-16: the hub is started anew", func(t *testing.T) {
		f := denied(t)
		w := f.turnEnds("alice", alice1)
		f.agentClaim(alice2, "the header", "a.go")
		other := f.turnEnds("alice", alice2)
		f.restart(20 * time.Second)
		w.wants("the command goes on with its ticket", "waiting")
		f.release("bob", "done", "a.go")
		w.wants("free", "a.go")
		f.restart(20 * time.Second)
		other.wants("the first one still goes first", "waiting")
		f.turnEnds("alice", alice1).wants("it was started for that already", "none")
		other.wants("the first one doesn't need it any more", "a.go")
	})
}

// agentTake is a claim by one of a guest's running agents.
func (f *fixture) agentTake(guest string, inst InstanceID, paths ...string) {
	f.t.Helper()
	res := f.claim(ClaimRequest{Guest: GuestID(guest), Instance: inst, Branch: "main", Intent: guest + "'s task", Paths: refs(paths...)})
	if !res.Granted {
		f.t.Fatalf("%s doesn't get %v: %v", guest, paths, outcomes(res.Paths))
	}
}

func TestAWaitSavedByAnOlderMora(t *testing.T) {
	f := newMessageFixture(t)
	f.agentTake("bob", bob1, "Src/A.go")
	f.agentClaim(alice1, "the discount field", "Src/A.go")
	data, err := f.s.Save()
	if err != nil {
		t.Fatal(err)
	}
	older := strings.Replace(string(data), `"key":"src/a.go","path":"Src/A.go"`, `"key":"src/a.go"`, 1)
	older = strings.Replace(older, `"denied":"2026-10-22T09:00:00Z",`, ``, 1)
	if len(older) > len(data)-40 {
		t.Fatalf("the test changed nothing:\n%s", data)
	}
	f.tick(time.Minute)
	if f.s, err = Load(f.s.cfg, []byte(older), f.now); err != nil {
		t.Fatal(err)
	}
	w := f.turnEnds("alice", alice1)
	f.release("bob", "done", "src/a.go")
	w.wants("all an older mora kept is the folded name", "src/a.go")
}
