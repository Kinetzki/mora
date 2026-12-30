package state

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// One developer often runs several agents in one clone, such as two Claude
// Code windows. They share the guest's token, so each lease also records
// which running agent (instance) holds it.

const (
	window1 InstanceID = "claude:4100:1"
	window2 InstanceID = "claude:4200:2"
)

// agentClaim is a claim_scope call from one of alice's running agents.
func (f *fixture) agentClaim(inst InstanceID, intent string, paths ...string) ClaimResult {
	f.t.Helper()
	return f.claim(ClaimRequest{Guest: "alice", Instance: inst, Agent: "mcp", Branch: "main", Intent: intent, Paths: refs(paths...)})
}

func TestAnAgentIsBlockedByTheSameDevelopersOtherAgent(t *testing.T) {
	f := newFixture(t)
	if res := f.agentClaim(window1, "backend", "package.json", "server.ts"); !res.Granted {
		t.Fatalf("first window: %+v", res)
	}

	res := f.agentClaim(window2, "frontend", "package.json", "app.tsx")
	if res.Granted || !slices.Equal(outcomes(res.Paths), []Outcome{OutcomeDenied, OutcomeSkipped}) {
		t.Fatalf("second window got %v, want package.json denied and nothing claimed", outcomes(res.Paths))
	}
	hd := res.Paths[0].Holders[0]
	if !hd.Self || hd.Name != "alice" || hd.Agent != "claude 1" || hd.Intent != "backend" {
		t.Fatalf("holder = %+v, want alice's own claude 1 with its intent", hd)
	}
	if got := f.lease("alice", "package.json").Intent; got != "backend" {
		t.Fatalf("intent = %q: the denied window overwrote the holder's intent", got)
	}

	// The pre-edit hook enforces the same thing.
	edit, err := f.s.Claim(f.now, ClaimRequest{Guest: "alice", Session: "conv-2", Instance: window2, Agent: "claude", Paths: refs("server.ts"), Edit: true})
	if err != nil || edit.Granted {
		t.Fatalf("second window editing the first's file: %+v, %v", edit, err)
	}
	// Its own files are its own.
	if res := f.agentClaim(window2, "frontend", "app.tsx"); !res.Granted {
		t.Fatalf("second window's own file: %+v", res)
	}
	if got := f.s.Board(f.now, 0).Leases; got[0].Instance != "claude 2" || got[1].Instance != "claude 1" {
		t.Fatalf("board labels = %q, %q; want app.tsx by claude 2 and package.json by claude 1", got[0].Instance, got[1].Instance)
	}
}

func TestTheDeveloperIsNotBlockedByTheirOwnAgents(t *testing.T) {
	f := newFixture(t)
	f.agentClaim(window1, "backend", "server.ts")

	// mora agent claim from a terminal and a git hook carry no instance: they
	// act for the developer, who owns every lease.
	if res := f.take("alice", "main", "server.ts"); !res.Granted || res.Paths[0].Outcome != OutcomeRenewed {
		t.Fatalf("developer's own claim: %v", outcomes(res.Paths))
	}
	if got := outcomes(f.found("", "", 0, "server.ts").Paths); !slices.Equal(got, []Outcome{OutcomeRenewed}) {
		t.Fatalf("joining again with an agent's file changed = %v, want renewed", got)
	}
	if l := f.lease("alice", "server.ts"); l.Instance != window1 {
		t.Fatalf("holder = %q; the developer's call must not take the file from the agent", l.Instance)
	}

	// A lease the developer took passes to the first agent that works on it, and
	// then blocks the others.
	f.take("alice", "main", "util.ts")
	if res := f.agentClaim(window2, "refactor", "util.ts"); !res.Granted {
		t.Fatalf("adopting a developer lease: %v", outcomes(res.Paths))
	}
	if res := f.agentClaim(window1, "backend", "util.ts"); res.Granted {
		t.Fatal("first window took a file the second window adopted")
	}
}

func TestAgentsReleaseOnlyTheirOwnFiles(t *testing.T) {
	f := newFixture(t)
	f.agentClaim(window1, "backend", "server.ts")
	f.agentClaim(window2, "frontend", "app.tsx")

	res, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Instance: window2, All: true, Summary: "done"})
	if err != nil || len(res.Released) != 1 || res.Released[0].Display() != "app.tsx" {
		t.Fatalf("release all from window 2 = %+v, %v; want only app.tsx", res, err)
	}
	res, _ = f.s.Release(f.now, ReleaseRequest{Guest: "alice", Instance: window2, Paths: refs("server.ts"), Summary: "not mine"})
	if len(res.Released)+len(res.Recorded) != 0 || f.lease("alice", "server.ts") == nil {
		t.Fatalf("window 2 released window 1's file: %+v", res)
	}
	if got := f.release("alice", "", "server.ts"); len(got.Released) != 1 {
		t.Fatalf("the developer releasing: %+v", got)
	}
}

func TestAWaitingAgentHearsWhenItsOtherAgentReleases(t *testing.T) {
	f := newFixture(t)
	f.open("alice", "session:conv-2")
	f.agentClaim(window1, "backend", "package.json")
	f.agentClaim(window2, "frontend", "package.json") // denied: waits
	f.agentClaim(window1, "backend", "package.json")  // a renewal by the holder doesn't end the wait

	f.s.Release(f.now, ReleaseRequest{Guest: "alice", Instance: window1, Paths: refs("package.json"), Summary: "added drizzle"})
	got := types(f.notices("alice", "session:conv-2"))
	if !slices.Contains(got, EventFileAvailable) {
		t.Fatalf("notices = %v, want FILE_AVAILABLE for the waiting window", got)
	}
	if res := f.agentClaim(window2, "frontend", "package.json"); !res.Granted {
		t.Fatalf("second window after the release: %v", outcomes(res.Paths))
	}
}

func TestAnAgentsFilesFreeUpWhenItsLastConversationEnds(t *testing.T) {
	f := newFixture(t)
	if err := f.s.StartSession(f.now, "alice", "conv-1", window1, "claude", "main"); err != nil {
		t.Fatal(err)
	}
	f.agentClaim(window1, "backend", "server.ts") // claimed through MCP, never edited: no session attached

	f.s.EndSession(f.now, "alice", "conv-1")
	f.tick(f.s.Config().Grace + time.Second)
	if l := f.lease("alice", "server.ts"); l != nil {
		t.Fatalf("lease outlived its agent: %+v", l)
	}
}

func TestParkedWorkPassesToTheDevelopersNextAgent(t *testing.T) {
	f := newFixture(t)
	if _, err := f.s.Claim(f.now, ClaimRequest{Guest: "alice", Session: "conv-1", Instance: window1, Agent: "claude", Paths: refs("server.ts"), Edit: true}); err != nil {
		t.Fatal(err)
	}
	f.s.EndSession(f.now, "alice", "conv-1")
	f.tick(f.s.Config().Grace + time.Second)
	if l := f.lease("alice", "server.ts"); l == nil || !l.Parked {
		t.Fatalf("edited lease after its agent ended = %+v, want parked", l)
	}
	// The uncommitted work is in this clone, so the developer's next window
	// may carry it on; teammates stay blocked.
	if res := f.agentClaim(window2, "carry on", "server.ts"); !res.Granted {
		t.Fatalf("next window: %v", outcomes(res.Paths))
	}
	if res := f.take("bob", "main", "server.ts"); res.Granted {
		t.Fatal("a teammate got the file while alice's work is uncommitted")
	}
}

func TestStalematesNeedTheSameTwoAgents(t *testing.T) {
	f := newFixture(t)
	bobAgent := InstanceID("claude:900:9")
	bobClaim := func(intent string, paths ...string) ClaimResult {
		return f.claim(ClaimRequest{Guest: "bob", Instance: bobAgent, Branch: "main", Intent: intent, Paths: refs(paths...)})
	}
	bobClaim("bob", "b.go")
	f.agentClaim(window2, "frontend", "b.go") // alice's window 2 now waits on bob's file
	f.agentClaim(window1, "backend", "a.go")  // while her window 1 holds a.go

	// bob wanting a.go is no cycle: the agent waiting on b.go doesn't hold a.go.
	res := bobClaim("bob", "a.go")
	if len(res.Paths[0].Warnings) != 0 {
		t.Fatalf("false stalemate: %q", res.Paths[0].Warnings)
	}
	// But when window 2 holds a file bob's agent wants, it is one.
	f.agentClaim(window2, "frontend", "c.go")
	res = bobClaim("bob", "c.go")
	// Labels follow first contact: window 2 called in first, so it is claude 1.
	if w := res.Paths[0].Warnings; len(w) != 1 || !strings.Contains(w[0], "alice (claude 1) holds c.go and wants b.go") {
		t.Fatalf("stalemate warnings = %q", w)
	}
}

func TestAnAgentHearsWhatItsOtherAgentsDo(t *testing.T) {
	f := newFixture(t)
	read := func(inst InstanceID) []string {
		b, err := f.s.Notices(f.now, NoticeQuery{Guest: "alice", Instance: inst, Channel: "mcp:" + string(inst)})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range b.Events {
			out = append(out, e.Message)
		}
		return out
	}
	read(window1)
	read(window2)
	f.agentClaim(window1, "backend", "a.go")
	f.take("alice", "main", "z.go") // the developer, from the terminal

	if got := read(window2); len(got) != 1 || !strings.HasPrefix(got[0], "alice (claude 1) took a.go") {
		t.Fatalf("window 2 heard %q; want window 1's claim and nothing the developer did", got)
	}
	if got := read(window1); len(got) != 0 {
		t.Fatalf("window 1 heard its own action: %q", got)
	}
}

func TestOneCallMakesOneEvent(t *testing.T) {
	f := newFixture(t)
	f.window("alice", "a1", window1)
	f.window("alice", "a2", window2)
	f.open("bob", "mcp")
	news := func() []string {
		t.Helper()
		var out []string
		for _, e := range f.notices("bob", "mcp") {
			out = append(out, e.Message)
		}
		return out
	}
	want := func(why string, want ...string) {
		t.Helper()
		if got := news(); !slices.Equal(got, want) {
			t.Fatalf("%s: bob reads\n%s\nwant\n%s", why, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	f.agentClaim(window1, "the API", "a.go", "b.go", "c.go", "d.go", "e.go")
	want("a claim of five files", "alice (claude 1) took 5 files (a.go, b.go, c.go and 2 more) on main: the API")
	f.agentClaim(window1, "the API and its docs", "d.go", "e.go", "docs.md")
	want("a claim that adds one", "alice (claude 1) took docs.md on main: the API and its docs")
	if _, err := f.s.ReportEdits(f.now, EditReport{Guest: "alice", Session: "a2", Instance: window2, Branch: "main", Paths: refs("x.go", "y.go")}); err != nil {
		t.Fatal(err)
	}
	want("edits of two files", "alice (claude 2) took x.go and y.go on main: "+autoIntent)

	// An event names a few files and stands for all, so whoever is about to edit one still finds it.
	f.open("carol", "session:c1")
	f.agentRelease("alice", window1, "new API", "a.go", "b.go", "c.go", "d.go")
	b, err := f.s.Notices(f.now, NoticeQuery{Guest: "carol", Channel: "session:c1", Paths: refs("d.go")})
	if err != nil || len(b.Events) != 1 || b.Events[0].Message != "alice (claude 1) released 4 files (a.go, b.go, c.go and 1 more): new API" {
		t.Fatalf("carol, before she edits d.go, reads %+v (%v)", b.Events, err)
	}
	news()

	// The developer releases what two agents hold.
	f.release("alice", "", "e.go", "docs.md", "x.go")
	want("a release by hand", "alice (claude 1) released e.go and docs.md", "alice (claude 2) released x.go")
}

func TestABusyAgentKeepsAllItsFiles(t *testing.T) {
	f := newFixture(t)
	edit := func(inst InstanceID, sess SessionID, path string) {
		t.Helper()
		if _, err := f.s.Claim(f.now, ClaimRequest{Guest: "alice", Session: sess, Instance: inst, Agent: "claude", Branch: "main", Paths: refs(path), Edit: true}); err != nil {
			t.Fatal(err)
		}
	}
	edit(window1, "conv-1", "early.tsx")
	edit("", "conv-x", "no-id.tsx") // an agent whose process couldn't be told, known by its session

	// Both agents keep working on other files for twice the idle time.
	for range 6 {
		f.tick(5 * time.Minute)
		if err := f.s.AgentActive(f.now, "alice", window1, "conv-1"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.AgentActive(f.now, "alice", "", "conv-x"); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"early.tsx", "no-id.tsx"} {
		if l := f.lease("alice", path); l == nil || l.Parked {
			t.Fatalf("%s = %+v; a busy agent's early file was let go", path, l)
		}
	}
	if res := f.agentClaim(window2, "x", "early.tsx"); res.Granted {
		t.Fatal("another window took a file the busy agent still holds")
	}

	// Once the agent really stops, its edited file parks, and the message says why.
	f.tick(f.s.Config().ActiveTTL + time.Second)
	if l := f.lease("alice", "early.tsx"); l == nil || !l.Parked {
		t.Fatalf("early.tsx = %+v after its agent went idle, want parked", l)
	}
	const says = "alice (claude 1) has been idle for 15m with uncommitted changes in early.tsx."
	if parked := f.messages(EventLeaseParked); !slices.ContainsFunc(parked, func(m string) bool { return strings.HasPrefix(m, says) }) {
		t.Fatalf("parked events = %q, want one that starts with %q", parked, says)
	}
}

func TestACommitLeavesALiveAgentsFiles(t *testing.T) {
	f := newFixture(t)
	if err := f.s.StartSession(f.now, "alice", "conv-2", window2, "claude", "main"); err != nil {
		t.Fatal(err)
	}
	f.agentClaim(window2, "bidding", "package.json") // through MCP: no session attached to the lease

	// Window 1 commits the file along with its own work.
	if released := f.commit("alice", "c0ffee1", "package.json"); len(released) != 0 {
		t.Fatalf("commit released %v while window 2 is still working", released)
	}
	if l := f.lease("alice", "package.json"); l == nil || l.Instance != window2 {
		t.Fatalf("lease = %+v, want it still with window 2", l)
	}

	// Once window 2's conversation is over, a commit does release its files.
	f.s.EndSession(f.now, "alice", "conv-2")
	f.tick(f.s.Config().Grace + time.Second) // its untouched lease also ends with the agent
	f.agentClaim(window1, "x", "package.json")
	f.s.EndSession(f.now, "alice", "conv-1")
	if released := f.commit("alice", "c0ffee2", "package.json"); len(released) != 1 {
		t.Fatalf("commit released %v; an agent with no conversation left should let go", released)
	}
}

func TestShortDur(t *testing.T) {
	for d, want := range map[time.Duration]string{15 * time.Minute: "15m", 4 * time.Hour: "4h", 90 * time.Minute: "1h30m", 29 * time.Second: "0m"} {
		if got := shortDur(d); got != want {
			t.Errorf("shortDur(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestAgentLabelsAndEventsNameTheWindow(t *testing.T) {
	f := newFixture(t)
	f.agentClaim(window1, "backend", "a.go")
	f.agentClaim(window2, "frontend", "b.go")
	f.claim(ClaimRequest{Guest: "bob", Instance: "codex:77:3", Intent: "x", Paths: refs("c.go")})

	board := f.s.Board(f.now, 0).Leases
	if got := []string{board[0].Instance, board[1].Instance, board[2].Instance}; !slices.Equal(got, []string{"claude 1", "claude 2", "codex 1"}) {
		t.Fatalf("labels = %v; each developer's agents are numbered per program", got)
	}
	var took []string
	for e := range f.s.feed.after(0) {
		if e.Type == EventLockAcquired {
			took = append(took, e.Message)
		}
	}
	if len(took) != 3 || !strings.HasPrefix(took[1], "alice (claude 2) took b.go") {
		t.Fatalf("events = %q", took)
	}
}

// T-STATE-02
func TestParkedLeasePickedUpByTheDeveloperForgetsTheAgentThatLeft(t *testing.T) {
	pickUps := map[string]func(f *fixture){
		"mora agent claim": func(f *fixture) {
			f.claim(ClaimRequest{Guest: "alice", Branch: "main", Intent: "by hand", Source: SourceCLI, Hold: 2 * time.Hour, Paths: refs("a.go")})
		},
		"joining again":   func(f *fixture) { f.found("", "", 0, "a.go") },
		"a shell command": func(f *fixture) { f.found(window2, "conv-9", time.Second, "a.go") },
	}
	for name, pickUp := range pickUps {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.claim(ClaimRequest{Guest: "alice", Session: "conv-1", Instance: window1, Agent: "claude", Branch: "main", Paths: refs("a.go"), Edit: true})
			if err := f.s.EndSession(f.now, "alice", "conv-1"); err != nil {
				t.Fatal(err)
			}
			f.tick(f.s.cfg.Grace)
			if l := f.lease("alice", "a.go"); l == nil || !l.Parked {
				t.Fatalf("lease = %+v, want it parked once its agent left", l)
			}

			pickUp(f)

			if res := f.agentClaim(window2, "next task", "a.go"); !res.Granted {
				t.Fatalf("the developer's next agent got %v: it is blocked by an agent that left", outcomes(res.Paths))
			}
			if l := f.lease("alice", "a.go"); l.Instance != window2 {
				t.Fatalf("holder = %q, want the agent that now works on it", l.Instance)
			}
		})
	}
}

// T-STATE-03
func TestAFileKnownOnlyByItsConversationIsRenewedByItsAgent(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "conv-1", "main", "gen.go") // the hook couldn't tell which agent it ran in

	for range 4 { // 20 minutes of steady work, past the idle time
		f.tick(5 * time.Minute)
		if err := f.s.AgentActive(f.now, "alice", window1, "conv-1"); err != nil {
			t.Fatal(err)
		}
	}

	if l := f.lease("alice", "gen.go"); l == nil || l.Parked {
		t.Fatalf("lease = %+v; a working agent lost the file it changed", l)
	}
}

func (f *fixture) resume(session SessionID, inst InstanceID) {
	f.t.Helper()
	if err := f.s.ResumeSession(f.now, "alice", session, inst); err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.StartSession(f.now, "alice", session, inst, "claude", "main"); err != nil {
		f.t.Fatal(err)
	}
}

func TestAResumedConversationTakesItsWorkAlong(t *testing.T) {
	f := newFixture(t)
	f.take("bob", "main", "wanted.go")
	f.resume("conv-1", window1)
	f.agentClaim(window1, "backend", "server.ts")
	f.agentClaim(window1, "backend", "wanted.go") // denied: waits
	f.agentClaim(window2, "frontend", "server.ts")
	if _, err := f.s.StartTask(f.now, "alice", window1, "bid validation"); err != nil {
		t.Fatal(err)
	}

	f.resume("conv-1", window2) // window 1 was closed; its conversation goes on in window 2

	if l := f.lease("alice", "server.ts"); l == nil || l.Instance != window2 {
		t.Fatalf("server.ts = %+v, want it with the window the conversation moved to", l)
	}
	if got := f.s.TaskOf("alice", window2); got != "bid validation" || f.s.TaskOf("alice", window1) != "" {
		t.Fatalf("task = %q, and the closed window's = %q", got, f.s.TaskOf("alice", window1))
	}
	if ws := f.s.waiters["wanted.go"]; len(ws) != 1 || ws[waiter{"alice", window2}].at.IsZero() {
		t.Fatalf("waiters on wanted.go = %v, want only window 2", ws)
	}
	if ws := f.s.waiters["server.ts"]; len(ws) != 0 {
		t.Fatalf("waiters on server.ts = %v; window 2 has it now", ws)
	}
}

func TestResumingLeavesAWorkingAgentsFilesAlone(t *testing.T) {
	f := newFixture(t)
	f.resume("conv-1", window1)
	f.resume("conv-2", window1) // /clear: the same window goes on with another conversation
	f.agentClaim(window1, "backend", "server.ts")

	f.resume("conv-1", window2)

	if l := f.lease("alice", "server.ts"); l == nil || l.Instance != window1 {
		t.Fatalf("server.ts = %+v; window 1 is still working on it", l)
	}
}

func TestAShellDiffDoesNotKeepAnotherAgentsFileHeld(t *testing.T) {
	f := newFixture(t)
	f.resume("conv-1", window1)
	f.resume("conv-2", window2)
	f.claim(ClaimRequest{Guest: "alice", Session: "conv-1", Instance: window1, Agent: "claude", Branch: "main", Paths: refs("server.ts"), Edit: true})
	f.found(window2, "conv-2", time.Second, "server.ts") // changed while window 2 ran a command

	f.s.EndSession(f.now, "alice", "conv-1")
	f.tick(f.s.Config().Grace + time.Second)
	if l := f.lease("alice", "server.ts"); l == nil || !l.Parked {
		t.Fatalf("server.ts = %+v, want it parked: the agent that held it is gone", l)
	}
}
