package hub

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/state"
)

// change is an edit of path in the conversation, and what the agent hears.
func (c *client) change(session, path string) api.HookResponse {
	c.th.t.Helper()
	return c.hook("pre-edit", api.HookRequest{Session: session, Agent: "claude", Branch: "main", Paths: []string{path}})
}

func (c *client) typed(session string) string {
	c.th.t.Helper()
	return c.hook("prompt", api.HookRequest{Session: session, Agent: "claude", Branch: "main"}).Context
}

// endTurn reports the end of a turn that left the dirty files uncommitted.
func (c *client) endTurn(session, source string, dirty ...string) {
	c.th.t.Helper()
	c.hook("stop", api.HookRequest{Session: session, Agent: "claude", Source: source, Dirty: dirty, Complete: true})
}

// files describes every file on the board, such as "a.go held" or "a.go left".
func (th *testHub) files() string {
	th.t.Helper()
	var out []string
	for _, l := range th.alice.status().Leases {
		how := " held"
		if l.Parked {
			how = " left"
		}
		out = append(out, l.Path+how)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func TestAFinishedTurnLetsFilesGo(t *testing.T) {
	grace, idle := state.DefaultConfig().Grace, state.DefaultConfig().ActiveTTL
	// alice's first window changed two files, and undid what it did to one.
	start := func(t *testing.T) (th *testHub, one, two, bob *client) {
		th = newTestHub(t)
		one, two = windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
		bob = windowOf(th.join("bob", "/home/bob/repo"), "claude:3:3", "b1")
		one.change("a1", "changed.go")
		one.change("a1", "undone.go")
		return th, one, two, bob
	}
	want := func(t *testing.T, th *testHub, when, files string) {
		t.Helper()
		if got := th.files(); got != files {
			t.Fatalf("%s: %q, want %q", when, got, files)
		}
	}

	t.Run("what it left goes to the user's other sessions, and to teammates once committed", func(t *testing.T) {
		th, one, two, bob := start(t)
		one.endTurn("a1", api.SourceFinished, "changed.go")
		th.tick(grace - time.Second)
		want(t, th, "within the grace period", "changed.go held, undone.go held")
		th.tick(time.Second)
		want(t, th, "after it", "changed.go left")

		denied := bob.change("b1", "changed.go")
		if !denied.Deny {
			t.Fatalf("a teammate may write over alice's uncommitted work: %+v", denied)
		}
		wantText(t, "the teammate", denied.Reason, "uncommitted changes nobody is working on; a commit frees it) by alice (claude 1)")
		if got := bob.change("b1", "undone.go"); got.Deny {
			t.Fatalf("an unchanged file still blocks: %+v", got)
		}

		taken := two.change("a2", "changed.go")
		if taken.Deny {
			t.Fatalf("alice's other session is blocked: %+v", taken)
		}
		wantText(t, "alice's other session", taken.Context, "changed.go has uncommitted changes that alice (claude 1) left in it: read it before you change it, and keep them")
	})

	t.Run("a turn that isn't known to be finished keeps them", func(t *testing.T) {
		th, one, _, _ := start(t)
		one.endTurn("a1", "", "changed.go", "undone.go") // its own command still runs, or its mora is older
		th.tick(idle - time.Second)
		want(t, th, "while its own work may start it again", "changed.go held, undone.go held")
		th.tick(time.Second)
		want(t, th, "after the idle time", "changed.go left, undone.go left")
	})

	t.Run("a conversation that starts, resumes or compacts isn't at work", func(t *testing.T) {
		for _, source := range []string{"resume", "compact"} {
			th, one, _, _ := start(t)
			one.endTurn("a1", api.SourceFinished, "changed.go")
			th.tick(time.Minute)
			one.hook("session-start", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main", Source: source, Dirty: []string{"changed.go"}})
			th.tick(grace - time.Minute)
			want(t, th, source, "changed.go left")
		}
	})

	t.Run("the next prompt says what it lost, once", func(t *testing.T) {
		th, one, _, _ := start(t)
		one.endTurn("a1", api.SourceFinished, "changed.go")
		th.tick(time.Minute)
		wantNoText(t, "a prompt in time", one.typed("a1"), "no longer hold")
		one.endTurn("a1", api.SourceFinished, "changed.go")
		th.tick(grace)
		wantText(t, "a prompt after it", one.typed("a1"), "you no longer hold these files, and others may have changed them since: changed.go, undone.go.", "call claim_scope")
		wantNoText(t, "the prompt after that", one.typed("a1"), "no longer hold")
	})

	t.Run("a session that watches starts on it", func(t *testing.T) {
		th, one, two, _ := start(t)
		two.setRole(api.RoleRequest{Role: "test runner", Watch: true})
		one.endTurn("a1", api.SourceFinished, "changed.go")
		th.tick(grace)
		if got := two.listen(0); got.State != api.ListenWaiting {
			t.Fatalf("it started before the quiet time: %+v", got)
		}
		th.tick(state.DefaultConfig().StartQuiet)
		got := two.listen(0)
		if got.State != api.ListenWork {
			t.Fatalf("it doesn't start: %+v", got)
		}
		wantText(t, "the work", got.Text, "alice (claude 1) ended its turn and left uncommitted changes in changed.go")
	})
}

func TestWhoeverWaitsForAFileNobodyWorksOn(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:3:3", "b1")
	one.change("a1", "changed.go")
	two.change("a2", "held.go")
	bob.change("b1", "changed.go")
	wantText(t, "the session that works on it", one.typed("a1"), "others are waiting for files you hold:\n- bob (claude 1) needs changed.go")
	one.endTurn("a1", api.SourceFinished, "changed.go", "held.go")
	th.tick(state.DefaultConfig().Grace)
	bob.change("b1", "held.go")

	got := two.typed("a2")
	wantText(t, "a session of its owner", got,
		"others are waiting for files you hold:\n- bob (claude 1) needs held.go",
		"files with uncommitted changes in this clone that no session is working on:\n- bob (claude 1) needs changed.go",
		"Ask your user whether to make one")
	wantNoText(t, "the next prompt", two.typed("a2"), "waiting for files")
}

func TestBriefingListsWhatNobodyWorksOn(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:3:3", "b1")
	var many []string
	for i := range 25 {
		many = append(many, fmt.Sprintf("many%02d.go", i))
		one.change("a1", many[i])
	}
	two.change("a2", "mine.go")
	bob.change("b1", "bobs.go")
	one.endTurn("a1", api.SourceFinished, append(many, "mine.go")...)
	two.endTurn("a2", api.SourceFinished, append(many, "mine.go")...)
	bob.endTurn("b1", api.SourceFinished, "bobs.go")
	th.tick(state.DefaultConfig().Grace)

	brief := two.hook("session-start", api.HookRequest{Session: "a2", Agent: "claude", Branch: "main", Source: "compact"}).Context
	theirs, left, found := strings.Cut(brief, "\n\nUncommitted changes in this clone that no session is working on.")
	if !found {
		t.Fatalf("no list of the files left behind:\n%s", brief)
	}
	wantText(t, "files others hold", theirs, "Files others hold right now (don't edit these; to wait for one, claim it, and the denial says how you hear that it is free):\n- bob (claude 1) on main, \"(edited without declared intent)\" (parked: uncommitted changes nobody is working on): bobs.go")
	wantNoText(t, "files others hold", theirs, "many00.go", "Files you hold")
	wantText(t, "files left behind", left, "You can take these files", "many18.go, many19.go and 5 more (left by claude 1)", "- mine.go (left by you)")
	wantNoText(t, "files left behind", left, "many20.go", "bobs.go")
}

func TestWarningsStayShort(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	var all []string
	for i := range 40 {
		all = append(all, fmt.Sprintf("f%02d.go", i))
		one.change("a1", all[i])
	}
	one.endTurn("a1", api.SourceFinished, all...)
	th.tick(state.DefaultConfig().Grace)

	got := two.shell("a2", time.Second, all...)
	wantText(t, "a formatter over what another session left", got, "f09.go has uncommitted changes that alice (claude 1) left in it", "\n- and 30 more like these")
	wantNoText(t, "a formatter over what another session left", got, "f10.go")
}
