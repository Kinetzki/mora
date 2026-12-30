// Spec: docs/design/session-roles.tests.md
package state

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// listener is the command that waits for work in one window's background.
type listeningWindow struct {
	f      *fixture
	guest  GuestID
	inst   InstanceID
	ticket uint64
}

func (f *fixture) listener(guest string, inst InstanceID) *listeningWindow {
	return &listeningWindow{f: f, guest: GuestID(guest), inst: inst}
}

func (l *listeningWindow) poll() ListenResult {
	l.f.t.Helper()
	res, err := l.f.s.Listen(l.f.now, l.guest, l.inst, l.ticket)
	if err != nil {
		l.f.t.Fatalf("Listen: %v", err)
	}
	l.ticket = res.Ticket
	return res
}

// waits polls and fails unless there is nothing to do.
func (l *listeningWindow) waits(why string) {
	l.f.t.Helper()
	if res := l.poll(); res.State != ListenWaiting || res.Ticket == 0 || len(res.Messages)+len(res.Finished) != 0 {
		l.f.t.Fatalf("%s: %+v, want it to go on waiting", why, res)
	}
}

// works polls and returns what there is to do. The next poll is a new command's.
func (l *listeningWindow) works(why string) ListenResult {
	l.f.t.Helper()
	res := l.poll()
	if res.State != ListenWork {
		l.f.t.Fatalf("%s: %+v, want work", why, res)
	}
	l.ticket = 0
	return res
}

// done describes finished work as "who: files, summary or commit".
func done(res ListenResult) []string {
	var out []string
	for _, f := range res.Finished {
		out = append(out, f.By+": "+strings.Join(f.Files, " ")+", "+f.Summary+f.Commit)
	}
	return out
}

func texts(msgs []Message) []string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.From+": "+m.Text)
	}
	return out
}

func (f *fixture) agentRelease(guest string, inst InstanceID, summary string, paths ...string) {
	f.t.Helper()
	if _, err := f.s.Release(f.now, ReleaseRequest{Guest: GuestID(guest), Instance: inst, Summary: summary, Paths: refs(paths...)}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) agentCommit(guest string, inst InstanceID, sha string, paths ...string) {
	f.t.Helper()
	files := make([]CommitFile, len(paths))
	for i, p := range refs(paths...) {
		files[i] = CommitFile{Path: p, Blob: "b10b"}
	}
	if _, err := f.s.Commit(f.now, CommitRequest{Guest: GuestID(guest), Instance: inst, Sha: sha, Branch: "main", Files: files}); err != nil {
		f.t.Fatal(err)
	}
}

func TestListen(t *testing.T) {
	const quiet = 30 * time.Second
	// alice's second window is a test runner; her first and bob's have no role.
	start := func(t *testing.T, watch bool) (*fixture, *listeningWindow) {
		f := newMessageFixture(t)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "test runner", Watch: watch})
		return f, f.listener("alice", alice2)
	}
	// job has a window claim files and release them again.
	job := func(f *fixture, guest string, inst InstanceID, summary string, paths ...string) {
		f.t.Helper()
		f.claim(ClaimRequest{Guest: GuestID(guest), Instance: inst, Branch: "main", Intent: "x", Paths: refs(paths...)})
		f.agentRelease(guest, inst, summary, paths...)
	}

	t.Run("T-STARTRULES-01: a message from its user's other session starts it, once", func(t *testing.T) {
		for _, to := range []string{"claude 2", "Test Runner"} {
			f, tester := start(t, false)
			tester.waits("nothing yet")
			f.message("alice", alice1, to, "run the tests")
			f.tick(2 * time.Second)
			if res := tester.works("a message"); !slices.Equal(texts(res.Messages), []string{"alice (claude 1): run the tests"}) || !res.Messages[0].Own {
				t.Fatalf("to %q: %+v", to, res)
			}
			tester.waits("it has been read")
			f.wantInbox("alice", alice2)
		}
	})

	t.Run("T-STARTRULES-01: a message that came while it was busy starts it at once", func(t *testing.T) {
		f, tester := start(t, false)
		f.message("alice", "", "test runner", "run the tests") // from alice's own terminal
		f.tick(time.Hour)
		tester.works("a message from before")
	})

	t.Run("T-STARTRULES-02: a teammate's message doesn't start it", func(t *testing.T) {
		f, tester := start(t, false)
		f.message("bob", bob1, "test runner", "run them for me")
		tester.waits("a teammate's message")
		f.message("alice", alice1, "test runner", "run the tests")
		if res := tester.works("her own message"); !slices.Equal(texts(res.Messages), []string{"alice (claude 1): run the tests"}) || res.More != 0 {
			t.Fatalf("%+v, want only her own", res)
		}
		f.wantInbox("alice", alice2, "bob (codex 1): run them for me")
	})

	t.Run("T-STARTRULES-03: finished work starts a watching session, with every file and the summary", func(t *testing.T) {
		f, tester := start(t, true)
		tester.waits("nothing yet")
		f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Intent: "x", Paths: refs("a.go", "b.go", "c.go")})
		f.agentRelease("alice", alice1, "renamed login", "a.go")
		f.tick(time.Minute)
		tester.waits("it still holds b.go and c.go")
		f.agentRelease("alice", alice1, "and its callers", "b.go", "c.go")
		f.tick(quiet - time.Second)
		tester.waits("the 30 s aren't over")
		f.tick(time.Second)
		res := tester.works("the last file was released")
		if want := []string{"alice (claude 1): a.go b.go c.go, and its callers"}; !slices.Equal(done(res), want) || res.Finished[0].Age != quiet {
			t.Fatalf("finished = %q (%v ago), want %q", done(res), res.Finished[0].Age, want)
		}
		tester.waits("it has been told")

		job(f, "alice", alice1, "typo", "d.go")
		f.tick(quiet)
		if got, want := done(tester.works("a second job")), []string{"alice (claude 1): d.go, typo"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q and not the files of the first job", got, want)
		}
	})

	t.Run("T-STARTRULES-03: files count for the session that held them", func(t *testing.T) {
		f, tester := start(t, true)
		f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Intent: "x", Paths: refs("a.go", "b.go")})
		f.agentRelease("alice", alice1, "", "a.go")
		f.agentRelease("alice", "", "by hand", "b.go") // alice, from her terminal
		f.tick(quiet)
		if got, want := done(tester.works("released by hand")), []string{"alice (claude 1): a.go b.go, by hand"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q", got, want)
		}

		// What it let go before its last file lapsed belongs to a job that never finished.
		f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Intent: "x", Paths: refs("a.go", "b.go")})
		f.agentRelease("alice", alice1, "", "a.go")
		f.tick(f.s.cfg.ActiveTTL)
		job(f, "alice", alice1, "next", "c.go")
		f.tick(quiet)
		if got, want := done(tester.works("the job after that")), []string{"alice (claude 1): c.go, next"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q", got, want)
		}
	})

	t.Run("T-STARTRULES-04: a session that still holds files isn't done", func(t *testing.T) {
		f, tester := start(t, true)
		f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Intent: "x", Paths: refs("a.go", "b.go")})
		f.agentRelease("alice", alice1, "half", "a.go")
		f.tick(quiet)
		tester.waits("one of two files")
		f.agentRelease("alice", "", "nothing", "never-held.go")
		f.tick(quiet)
		tester.waits("a release of nothing")
	})

	t.Run("T-STARTRULES-04: a file that the host takes away isn't finished work", func(t *testing.T) {
		f, tester := start(t, true)
		f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Intent: "x", Paths: refs("a.go")})
		if _, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Force: true, Paths: refs("a.go")}); err != nil {
			t.Fatal(err)
		}
		f.tick(quiet)
		tester.waits("mora unlock")
	})

	t.Run("T-STARTRULES-05: a commit starts it, its own work doesn't", func(t *testing.T) {
		f, tester := start(t, true)
		f.agentCommit("alice", alice1, "abc1234def", "a.go")
		f.tick(quiet)
		if got, want := done(tester.works("an agent's commit")), []string{"alice (claude 1): a.go, abc1234"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q", got, want)
		}
		f.agentCommit("alice", "", "bcd2345", "a.go", "b.go")
		f.tick(quiet)
		if got, want := done(tester.works("alice's own commit")), []string{"alice: a.go b.go, bcd2345"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q", got, want)
		}
		// A large commit comes in parts, with other work in between.
		f.agentCommit("alice", alice1, "def4567", "a.go", "b.go")
		job(f, "alice", alice1, "typo", "d.go")
		f.tick(quiet - time.Second)
		f.agentCommit("alice", alice1, "def4567", "c.go")
		f.tick(quiet - time.Second)
		tester.waits("its last part is 29 s old")
		f.tick(time.Second)
		if got, want := done(tester.works("a commit in parts")), []string{"alice (claude 1): d.go, typo", "alice (claude 1): a.go b.go c.go, def4567"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q", got, want)
		}
		f.agentCommit("alice", alice2, "cde3456", "report.md")
		job(f, "alice", alice2, "report", "report.md")
		f.tick(quiet)
		tester.waits("what it did itself")
	})

	t.Run("T-STARTRULES-06: a teammate's work doesn't start it", func(t *testing.T) {
		f, tester := start(t, true)
		job(f, "bob", bob1, "done", "a.go")
		f.agentCommit("bob", bob1, "abc1234", "a.go")
		f.tick(quiet)
		tester.waits("bob is done")
	})

	t.Run("T-STARTRULES-07: a role that doesn't watch hears of no finished work", func(t *testing.T) {
		f, tester := start(t, false)
		job(f, "alice", alice1, "done", "a.go")
		f.agentCommit("alice", alice1, "abc1234", "a.go")
		f.tick(quiet)
		tester.waits("another session is done")
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "test runner", Watch: true})
		tester.waits("it only watches from now on")
		job(f, "alice", alice1, "done", "a.go")
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "test runner"})
		f.tick(quiet)
		tester.waits("it doesn't watch any more")
	})

	t.Run("T-STARTRULES-08: work finished meanwhile comes in one start", func(t *testing.T) {
		f, tester := start(t, true)
		for i := range 3 {
			job(f, "alice", alice1, fmt.Sprint("job ", i), "a.go")
			f.tick(10 * time.Minute)
		}
		if got := done(tester.works("three jobs")); len(got) != 3 || got[0] != "alice (claude 1): a.go, job 0" {
			t.Fatalf("finished = %q, want all three, oldest first", got)
		}

		for i := range 25 {
			job(f, "alice", alice1, fmt.Sprint("job ", i), "a.go")
		}
		f.tick(quiet)
		if got := done(tester.works("25 jobs")); len(got) != 20 || got[0] != "alice (claude 1): a.go, job 5" || got[19] != "alice (claude 1): a.go, job 24" {
			t.Fatalf("finished = %q, want the newest 20", got)
		}

		job(f, "alice", alice1, "renamed login", "a.go")
		f.tick(10 * time.Second)
		tester.waits("the release is 10 s old")
		f.agentCommit("alice", alice1, "abc1234", "a.go")
		f.tick(25 * time.Second)
		tester.waits("the commit is 25 s old")
		f.tick(5 * time.Second)
		if got, want := done(tester.works("both")), []string{"alice (claude 1): a.go, renamed login", "alice (claude 1): a.go, abc1234"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q", got, want)
		}
		tester.waits("one start for both")
	})

	t.Run("T-STARTRULES-09: past the limit, finished work waits and messages don't", func(t *testing.T) {
		f, tester := start(t, true)
		first := f.now.Add(quiet)
		for i := range 10 {
			job(f, "alice", alice1, "", "a.go")
			f.tick(quiet)
			tester.works(fmt.Sprint("start ", i))
		}
		f.wantRoles("alice (claude 2): test runner, watching, paused")
		job(f, "alice", alice1, "the eleventh", "a.go")
		f.tick(quiet)
		tester.waits("the limit is reached")
		f.message("alice", alice1, "test runner", "run the tests")
		if res := tester.works("a message"); len(res.Messages) != 1 || len(res.Finished) != 0 {
			t.Fatalf("%+v, want the message and not the work", res)
		}

		f.now = first.Add(f.s.cfg.StartWindow - time.Second)
		tester.waits("the first start is almost 30 minutes ago")
		f.tick(time.Second)
		if got, want := done(tester.works("a start is allowed again")), []string{"alice (claude 1): a.go, the eleventh"}; !slices.Equal(got, want) {
			t.Fatalf("finished = %q, want %q", got, want)
		}
	})

	t.Run("T-STARTRULES-10: two that watch don't keep each other going", func(t *testing.T) {
		f, tester := start(t, true)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice1, Name: "fixer", Watch: true})
		windows := []*listeningWindow{tester, f.listener("alice", alice1)}
		job(f, "alice", "", "", "a.go") // alice sets them off
		starts := 0
		for range 20 * 60 / 2 { // 20 minutes, polling every 2 s
			f.tick(2 * time.Second)
			for _, w := range windows {
				if w.poll().State == ListenWork {
					w.ticket = 0
					starts++
					job(f, "alice", w.inst, "", "a.go")
				}
			}
		}
		if starts != 10 {
			t.Fatalf("they started %d times, want 10", starts)
		}
	})

	t.Run("T-STARTRULES-11: a newer listener takes over", func(t *testing.T) {
		f, older := start(t, false)
		older.waits("the first command")
		newer := f.listener("alice", alice2)
		newer.waits("the second")
		if res, err := f.s.Listen(f.now, "alice", alice2, older.ticket); err != nil || res.State != ListenSuperseded {
			t.Fatalf("the older is told %+v, %v", res, err)
		}
		f.message("alice", alice1, "test runner", "run the tests")
		if res, err := f.s.Listen(f.now, "alice", alice2, older.ticket); err != nil || res.State != ListenSuperseded || len(res.Messages) != 0 {
			t.Fatalf("the older gets %+v, %v; the message would be lost with it", res, err)
		}
		newer.works("the newer goes on")
	})

	t.Run("T-STARTRULES-12: it stops when the role is over", func(t *testing.T) {
		ends := map[string]func(f *fixture){
			"dropped by its session": func(f *fixture) {
				if _, err := f.s.DropRole(f.now, "alice", alice2, ""); err != nil {
					t.Fatal(err)
				}
			},
			"another conversation": func(f *fixture) { f.s.StartConversation(f.now, "alice", alice2, "a9", "clear") },
		}
		for name, end := range ends {
			t.Run(name, func(t *testing.T) {
				f, tester := start(t, true)
				tester.waits("nothing yet")
				end(f)
				f.message("alice", alice1, "claude 2", "hello")
				if res := tester.poll(); res.State != ListenStop || len(res.Messages) != 0 {
					t.Fatalf("%+v, want stop and nothing taken", res)
				}
				f.wantInbox("alice", alice2, "alice (claude 1): hello")
			})
		}
		t.Run("but another role goes on with it", func(t *testing.T) {
			f, tester := start(t, true)
			tester.waits("nothing yet")
			job(f, "alice", alice1, "", "a.go")
			f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "reviewer", Watch: true})
			f.tick(quiet)
			tester.works("work finished under the last role")
		})
	})

	t.Run("T-STARTRULES-13: it counts as listening for 10 s, and keeps no file by it", func(t *testing.T) {
		f, tester := start(t, false)
		f.claim(ClaimRequest{Guest: "alice", Instance: alice2, Branch: "main", Intent: "x", Paths: refs("report.md")})
		f.wantRoles("alice (claude 2): test runner")
		tester.waits("nothing yet")
		f.tick(9 * time.Second)
		f.wantRoles("alice (claude 2): test runner, listening")
		f.tick(time.Second)
		f.wantRoles("alice (claude 2): test runner")
		for f.now.Before(t0.Add(f.s.cfg.ActiveTTL)) {
			tester.waits("still nothing")
			f.tick(2 * time.Second)
		}
		if l := f.lease("alice", "report.md"); l != nil {
			t.Fatalf("lease = %+v; polling kept a file nobody works on", l)
		}
		f.message("alice", alice1, "test runner", "run the tests")
		tester.works("a message")
		f.wantRoles("alice (claude 2): test runner")
	})

	t.Run("T-STARTRULES-14: a message for another session doesn't start it", func(t *testing.T) {
		const alice3 = InstanceID("claude:4:4")
		setUp := func(t *testing.T) (*fixture, *listeningWindow) {
			f, tester := start(t, false)
			f.window("alice", "a3", alice3)
			f.message("alice", alice1, "claude 3", "take the listing page")
			return f, tester
		}
		t.Run("the other session is gone", func(t *testing.T) {
			f, tester := setUp(t)
			f.closeWindow("alice", "a3")
			f.tick(f.s.cfg.Grace)
			tester.waits("it was meant for claude 3")
			f.wantInbox("alice", alice2, "alice (claude 1) for claude 3: take the listing page")
		})
		t.Run("the other session leaves it unread", func(t *testing.T) {
			f, tester := setUp(t)
			f.tick(f.s.cfg.MessageWait)
			tester.waits("it was meant for claude 3")
			f.message("alice", alice1, "test runner", "run the tests")
			if got := texts(tester.works("a message of its own").Messages); len(got) != 2 {
				t.Fatalf("messages = %q, want the overdue one to come along", got)
			}
		})
	})

	t.Run("a stranger is refused", func(t *testing.T) {
		f, _ := start(t, false)
		if _, err := f.s.Listen(f.now, "mallory", alice2, 0); err == nil {
			t.Fatal("an unknown guest got an answer")
		}
		if res, err := f.s.Listen(f.now, "bob", alice2, 0); err != nil || res.State != ListenStop {
			t.Fatalf("bob asks for alice's session: %+v, %v", res, err)
		}
	})
}
