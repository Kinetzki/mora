package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// found reports files that changed in alice's clone while the agent inst ran a
// shell command for that long; with no session, files changed before mora looked.
func (f *fixture) found(inst InstanceID, session string, ran time.Duration, paths ...string) FoundResult {
	f.t.Helper()
	res, err := f.s.ReportFound(f.now, FoundReport{Guest: "alice", Session: SessionID(session), Instance: inst, Ran: ran, Agent: "claude", Branch: "main", Paths: refs(paths...)})
	if err != nil {
		f.t.Fatalf("ReportFound: %v", err)
	}
	return res
}

func (f *fixture) wantHolder(path string, inst InstanceID, parked bool) {
	f.t.Helper()
	if l := f.lease("alice", path); l == nil || l.Instance != inst || l.Parked != parked {
		f.t.Fatalf("%s = %+v, want it with agent %q, parked %v", path, l, inst, parked)
	}
}

func asked(res FoundResult) string {
	var out []string
	for _, p := range res.Ask {
		out = append(out, p.Display())
	}
	return strings.Join(out, " ")
}

func TestFilesChangedBeforeMoraLookedAreNobodys(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	f.open("bob", "mcp")
	res := f.found("", "", 0, "a.go", "b.go", "c.go", "d.go")

	if got := outcomes(res.Paths); !slices.Equal(got, slices.Repeat([]Outcome{OutcomeGranted}, 4)) || len(res.Ask) != 0 {
		t.Fatalf("result = %+v", res)
	}
	f.wantHolder("a.go", "", true)
	if got := f.take("bob", "feat", "a.go"); got.Granted {
		t.Fatal("a teammate got a file with uncommitted changes in alice's clone")
	}
	events := f.notices("bob", "mcp")
	if len(events) != 1 || events[0].Message != "alice's clone has uncommitted changes in 4 files (a.go, b.go, c.go and 1 more) that no session has claimed. Until they are committed, released or unlocked, only alice's sessions can take them" {
		t.Fatalf("a teammate hears %+v, want one line for all of them", events)
	}

	// Her agent says it is done with everything. That can't be what it never had.
	f.agentClaim(window1, "backend", "mine.go")
	rel, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Instance: window1, All: true, Summary: "done"})
	if err != nil || len(rel.Released) != 1 || rel.Released[0].Display() != "mine.go" {
		t.Fatalf("release of everything = %+v, %v; want only the file it held", rel, err)
	}

	if rel, err = f.s.Release(f.now, ReleaseRequest{Guest: "alice", All: true}); err != nil || len(rel.Released) != 0 {
		t.Fatalf("release of everything from a terminal = %+v, %v; nobody works on these files", rel, err)
	}

	claim := f.agentClaim(window1, "backend", "a.go")
	if !claim.Granted || len(claim.Paths[0].Warnings) != 1 || claim.Paths[0].Warnings[0] != "a.go has uncommitted changes that no session has claimed: read it before you change it, and keep them" {
		t.Fatalf("claim = %+v, want it with a warning about what is in the file", claim)
	}
	f.wantHolder("a.go", window1, false)
	if f.agentClaim(window2, "frontend", "a.go").Granted {
		t.Fatal("another window got the file too")
	}

	if got := f.commit("alice", "abc1234", "b.go"); len(got) != 1 {
		t.Fatalf("a commit freed %v, want b.go", got)
	}
	if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Dirty: refs("a.go", "d.go"), Complete: true}); err != nil {
		t.Fatal(err)
	}
	f.wantHeld("reverted, and still changed", "free left", "c.go", "d.go")
}

func TestAShellChangeIsTheAgentsWhenNobodyElseWasAtWork(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	res := f.found(window1, "a1", time.Second, "gen.go")

	if !res.Sure || len(res.Ask) != 0 || res.Paths[0].Outcome != OutcomeGranted {
		t.Fatalf("result = %+v", res)
	}
	f.wantHolder("gen.go", window1, false)
	if f.agentClaim(window2, "frontend", "gen.go").Granted {
		t.Fatal("another window got a file this agent's command had just changed")
	}
	if got := f.messages(EventLockAcquired); len(got) != 1 || !strings.HasPrefix(got[0], "alice (claude 1) took gen.go") {
		t.Fatalf("events = %q", got)
	}
}

func TestAShellChangeSomeoneElseMayHaveMade(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	f.resume("a2", window2)

	if res := f.found(window1, "a1", time.Second, "gen.go", "more.go"); res.Sure || asked(res) != "gen.go more.go" {
		t.Fatalf("result = %+v, want the conversation asked about both", res)
	}
	f.wantHolder("gen.go", "", true)
	if res := f.found(window1, "a1", time.Second, "gen.go"); asked(res) != "" || res.Paths[0].Outcome != OutcomeRenewed {
		t.Fatalf("result = %+v; it was asked about gen.go before", res)
	}
	if res := f.found(window2, "a2", time.Minute, "gen.go"); asked(res) != "gen.go" {
		t.Fatalf("result = %+v; the other conversation's command may have done it", res)
	}
	if got := f.messages(EventLockAcquired); len(got) != 0 {
		t.Fatalf("events = %q; nobody took anything", got)
	}

	// It was window 2's, and says so.
	if claim := f.agentClaim(window2, "codegen", "gen.go"); !claim.Granted || len(claim.Paths[0].Warnings) != 0 {
		t.Fatalf("claim = %+v, want it without a warning about its own changes", claim)
	}
	f.wantHolder("gen.go", window2, false)
	if res := f.found(window1, "a1", time.Second, "gen.go"); asked(res) != "" {
		t.Fatalf("result = %+v; the file has an owner now", res)
	}
	f.wantHolder("gen.go", window2, false)
	if f.agentClaim(window1, "backend", "gen.go").Granted {
		t.Fatal("window 1 got a file that window 2 holds")
	}
}

func TestWhoElseWasAtWork(t *testing.T) {
	const ran = 10 * time.Minute
	tests := map[string]struct {
		before func(f *fixture) // what happens up to the start of the command
		during func(f *fixture) // what happens five minutes into it
		sure   bool
	}{
		"nobody":                           {sure: true},
		"another window":                   {before: func(f *fixture) { f.resume("a2", window2) }},
		"one that starts meanwhile":        {during: func(f *fixture) { f.resume("a2", window2) }},
		"one that finished before":         {before: func(f *fixture) { f.resume("a2", window2); f.endTurn(window2, "a2") }, sure: true},
		"one that finishes meanwhile":      {before: func(f *fixture) { f.resume("a2", window2) }, during: func(f *fixture) { f.endTurn(window2, "a2") }},
		"one that finished and goes on":    {before: func(f *fixture) { f.resume("a2", window2); f.endTurn(window2, "a2") }, during: func(f *fixture) { f.active(window2, "") }},
		"one that closed before":           {before: func(f *fixture) { f.resume("a2", window2); f.s.EndSession(f.now, "alice", "a2") }, sure: true},
		"one silent for long":              {before: func(f *fixture) { f.resume("a2", window2); f.tick(16 * time.Minute); f.active(window1, "a1") }, sure: true},
		"another conversation in its own":  {before: func(f *fixture) { f.resume("a2", window1) }, sure: true},
		"one mora can't tell from others":  {before: func(f *fixture) { f.resume("a2", "") }},
		"a teammate, who has another copy": {before: func(f *fixture) { f.s.StartSession(f.now, "bob", "b1", "codex:3:3", "codex", "main") }, sure: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.resume("a1", window1)
			if tt.before != nil {
				tt.before(f)
			}
			f.tick(time.Second) // the command starts
			f.tick(ran / 2)
			if tt.during != nil {
				tt.during(f)
			}
			f.tick(ran / 2)
			if res := f.found(window1, "a1", ran, "gen.go"); res.Sure != tt.sure || (len(res.Ask) == 0) != tt.sure {
				t.Fatalf("sure %v, asked about %q; want sure %v", res.Sure, asked(res), tt.sure)
			}
			f.wantHeld("gen.go", map[bool]string{true: "held", false: "left"}[tt.sure], "gen.go")
		})
	}
}

func TestFoundFilesSomeoneAnswersFor(t *testing.T) {
	start := func(t *testing.T, tweaks ...func(*Config)) *fixture {
		f := newFixture(t, tweaks...)
		f.resume("a1", window1)
		f.resume("a2", window2)
		return f
	}
	t.Run("another window holds it", func(t *testing.T) {
		f := start(t)
		f.agentClaim(window2, "frontend", "app.tsx")
		if res := f.found(window1, "a1", time.Second, "app.tsx"); asked(res) != "" || res.Paths[0].Outcome != OutcomeRenewed {
			t.Fatalf("result = %+v", res)
		}
		f.wantHolder("app.tsx", window2, false)
		if l := f.lease("alice", "app.tsx"); !l.Edited {
			t.Fatal("the file isn't marked as changed")
		}
	})
	t.Run("it holds it itself", func(t *testing.T) {
		f := start(t)
		f.agentClaim(window1, "backend", "api.go")
		if res := f.found(window1, "a1", time.Second, "api.go"); asked(res) != "" {
			t.Fatalf("result = %+v", res)
		}
		f.wantHolder("api.go", window1, false)
	})
	t.Run("another window released it meanwhile", func(t *testing.T) {
		f := start(t)
		f.agentEdit(window2, "a2", "app.tsx")
		f.s.Release(f.now, ReleaseRequest{Guest: "alice", Instance: window2, Paths: refs("app.tsx"), Summary: "new layout"})
		f.tick(time.Minute)
		if res := f.found(window1, "a1", 5*time.Minute, "app.tsx"); asked(res) != "" {
			t.Fatalf("result = %+v", res)
		}
		f.wantHeld("released on purpose", "free", "app.tsx")

		// The next command finds it changed once more, which nobody answers for.
		f.tick(time.Minute)
		if res := f.found(window1, "a1", 30*time.Second, "app.tsx"); asked(res) != "app.tsx" {
			t.Fatalf("result = %+v", res)
		}
		f.wantHolder("app.tsx", "", true)
	})
	t.Run("a session that left it", func(t *testing.T) {
		f := start(t)
		f.agentEdit(window2, "a2", "app.tsx")
		f.endTurn(window2, "a2")
		f.tick(f.s.cfg.Grace)
		f.resume("a3", "claude:3:3")
		f.tick(3 * time.Hour)
		f.resume("a3", "claude:3:3")
		f.found(window1, "a1", time.Second, "app.tsx")
		f.wantHolder("app.tsx", window2, true)
		if left := f.lease("alice", "app.tsx").Deadline.Sub(f.now); left != f.s.cfg.ParkedTTL {
			t.Fatalf("it is protected for %v more, want the full time after a new change", left)
		}
	})
	t.Run("a teammate", func(t *testing.T) {
		f := start(t)
		f.take("bob", "main", "db.go")
		if res := f.found(window1, "a1", time.Second, "db.go"); asked(res) != "" || res.Paths[0].Outcome != OutcomeConflict {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("a teammate on another branch", func(t *testing.T) {
		f := start(t, warnMode)
		f.take("bob", "feat", "db.go")
		if res := f.found(window1, "a1", time.Second, "db.go"); res.Paths[0].Outcome != OutcomeCoLeased {
			t.Fatalf("result = %+v", res)
		}
		if got := f.take("bob", "feat", "db.go"); !got.Granted {
			t.Fatal("alice's shell took the file from bob, who was editing it on his branch")
		}
	})
	t.Run("a session that left it, with a teammate on another branch", func(t *testing.T) {
		f := start(t, warnMode)
		f.agentEdit(window2, "a2", "db.go")
		f.take("bob", "feat", "db.go")
		f.endTurn(window2, "a2")
		f.tick(f.s.cfg.Grace)
		f.found(window1, "a1", 3*time.Minute, "db.go")
		f.wantHolder("db.go", window2, true)
	})
	t.Run("a shared file", func(t *testing.T) {
		f := start(t)
		if res := f.found(window1, "a1", time.Second, "go.sum"); asked(res) != "" || res.Paths[0].Outcome != OutcomeShared {
			t.Fatalf("result = %+v", res)
		}
	})
}

func TestAReadOnlySessionIsNeverCredited(t *testing.T) {
	for _, alone := range []bool{true, false} {
		t.Run(fmt.Sprint("alone ", alone), func(t *testing.T) {
			f := newFixture(t)
			f.resume("a1", window1)
			if !alone {
				f.resume("a2", window2)
			}
			if _, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: window1, Name: "tester", ReadOnly: true}); err != nil {
				t.Fatal(err)
			}
			res := f.found(window1, "a1", time.Second, "snapshot.txt")
			if res.Sure != alone || len(res.Ask) != 0 {
				t.Fatalf("result = %+v", res)
			}
			f.wantHolder("snapshot.txt", "", true)
		})
	}
}

func TestFoundReportsAreChecked(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxLeasesPerGuest = 1 })
	f.take("bob", "main", "bobs.go")
	for name, tt := range map[string]struct {
		rep  FoundReport
		want error
	}{
		"unknown guest": {FoundReport{Guest: "mallory", Paths: refs("a.go")}, ErrUnknownGuest},
		"bad session":   {FoundReport{Guest: "alice", Session: "x/y", Paths: refs("a.go")}, ErrBadSessionID},
		"bad agent":     {FoundReport{Guest: "alice", Instance: "x/y", Paths: refs("a.go")}, ErrInvalidRequest},
		"no files":      {FoundReport{Guest: "alice"}, ErrNoPaths},
		"too many":      {FoundReport{Guest: "alice", Paths: refs("a.go", "b.go")}, ErrLeaseLimit},
	} {
		if _, err := f.s.ReportFound(f.now, tt.rep); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tt.want)
		}
	}
	if got := f.found("", "", 0, "a.go", "bobs.go"); got.Paths[0].Outcome != OutcomeGranted {
		t.Fatalf("result = %+v; a conflict needs no lease, so it must not count", got)
	}
}
