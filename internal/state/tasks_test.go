package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func (f *fixture) startTask(inst InstanceID, text string) TaskResult {
	f.t.Helper()
	res, err := f.s.StartTask(f.now, "alice", inst, text)
	if err != nil {
		f.t.Fatalf("StartTask(%q): %v", text, err)
	}
	return res
}

func (f *fixture) tasks() []string {
	var out []string
	for _, ti := range f.s.Board(f.now, 0).Tasks {
		who := ti.Name
		if ti.Instance != "" {
			who += " (" + ti.Instance + ")"
		}
		out = append(out, who+": "+ti.Text)
	}
	return out
}

func TestEachRunningAgentHasItsOwnTask(t *testing.T) {
	f := newFixture(t)
	f.open("bob", "mcp")
	window := func(inst InstanceID) []Event {
		b, err := f.s.Notices(f.now, NoticeQuery{Guest: "alice", Instance: inst, Channel: string(inst)})
		if err != nil {
			t.Fatal(err)
		}
		return b.Events
	}
	window(window1)
	window(window2)
	f.startTask(window1, "invite expiry")
	f.startTask(window2, "settings page")
	if _, err := f.s.StartTask(f.now, "bob", "", "docs"); err != nil {
		t.Fatal(err)
	}

	want := []string{"alice (claude 1): invite expiry", "alice (claude 2): settings page", "bob: docs"}
	if got := f.tasks(); !slices.Equal(got, want) {
		t.Fatalf("board tasks = %q, want %q", got, want)
	}
	if f.s.TaskOf("alice", window1) != "invite expiry" || f.s.TaskOf("alice", "") != "" {
		t.Fatalf("TaskOf mixes agents up: %q, %q", f.s.TaskOf("alice", window1), f.s.TaskOf("alice", ""))
	}
	heard := f.notices("bob", "mcp")
	if len(heard) != 2 || heard[0].Message != "alice (claude 1) is working on: invite expiry" {
		t.Fatalf("bob heard %+v, want alice's two tasks and not his own", heard)
	}
	var heardByWindow2 []string
	for _, e := range window(window2) {
		heardByWindow2 = append(heardByWindow2, e.Message)
	}
	if want := []string{"alice (claude 1) is working on: invite expiry", "bob is working on: docs"}; !slices.Equal(heardByWindow2, want) {
		t.Fatalf("window 2 heard %q, want the other window's task and bob's, not its own", heardByWindow2)
	}
}

func TestSomeKindsOfNewsCanBeReadApart(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.EventBuffer, c.EventQuotaPerGuest = 8, 8 })
	read := func(inst InstanceID, limit int) NoticeBatch {
		t.Helper()
		b, err := f.s.Notices(f.now, NoticeQuery{Guest: "alice", Instance: inst, Channel: "session:" + string(inst), Limit: limit, Except: []EventType{EventTaskStarted}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	read(window1, 1)
	read(window2, 1)

	f.agentClaim(window1, "the API", "a.go")
	f.startTask(window1, "invite expiry")
	f.agentClaim(window1, "the API too", "b.go")
	if b := read(window2, 1); !b.Except || len(b.Events) != 1 || b.More != 1 || !strings.Contains(b.Events[0].Message, "took a.go") {
		t.Fatalf("window 2 reads %+v; want the task told apart, however few updates fit", b)
	}
	if b := read(window1, 1); b.Except || len(b.Events) != 0 {
		t.Fatalf("window 1 reads its own task as news: %+v", b)
	}
	f.agentClaim(window1, "the API", "c.go")
	if b := read(window2, 1); b.Except || len(b.Events) != 1 {
		t.Fatalf("with no new task: %+v", b)
	}

	f.startTask(window1, "bid validation")
	for i := range 9 {
		f.agentClaim(window1, "a long list", fmt.Sprintf("f%d.go", i))
	}
	if b := read(window2, 1); !b.Gap || !b.Except {
		t.Fatalf("a task whose event was lost: %+v; the reader would go on with an old list", b)
	}
}

func TestATaskSaysHowLongItsAgentHasRested(t *testing.T) {
	f := newFixture(t)
	idle := func() time.Duration {
		t.Helper()
		return f.s.Board(f.now, 0).Tasks[0].Idle
	}
	f.window("alice", "a1", window1)
	f.startTask(window1, "invite expiry")
	f.tick(time.Minute)
	if got := idle(); got != 0 {
		t.Fatalf("at work, it has rested for %s", got)
	}
	f.endTurn(window1, "a1")
	f.tick(20 * time.Minute)
	if got := idle(); got != 20*time.Minute {
		t.Fatalf("twenty minutes after its turn: %s", got)
	}
	f.active(window1, "a1")
	if got := idle(); got != 0 {
		t.Fatalf("at its next prompt: %s", got)
	}
}

func TestANewTaskReplacesTheLastAndNamesFilesStillHeld(t *testing.T) {
	f := newFixture(t)
	if res := f.startTask(window1, "invite expiry"); res.Previous != "" || len(res.Holding) != 0 {
		t.Fatalf("first task = %+v, want nothing replaced", res)
	}
	f.agentClaim(window1, "expire invites", "invite.go")
	f.agentClaim(window2, "other window", "page.tsx")
	f.open("bob", "mcp")

	if res := f.startTask(window1, "invite expiry"); res.Previous != "" || len(res.Holding) != 0 {
		t.Fatalf("the same task again = %+v, want it kept quietly", res)
	}
	if heard := f.notices("bob", "mcp"); len(heard) != 0 {
		t.Fatalf("repeating a task told teammates again: %+v", heard)
	}

	res := f.startTask(window1, "rate limits")
	if res.Previous != "invite expiry" || len(res.Holding) != 1 || res.Holding[0].Display() != "invite.go" {
		t.Fatalf("second task = %+v, want the first named and its file, not the other window's", res)
	}
	if got := f.s.TaskOf("alice", window1); got != "rate limits" {
		t.Fatalf("task = %q", got)
	}
}

func TestATaskNeedsText(t *testing.T) {
	f := newFixture(t)
	for _, text := range []string{"", "   ", "\x1b[31m\x1b[0m"} {
		if _, err := f.s.StartTask(f.now, "alice", window1, text); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("StartTask(%q) = %v, want ErrInvalidRequest", text, err)
		}
	}
	if _, err := f.s.StartTask(f.now, "alice", "not an id", "x"); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("bad agent id: %v", err)
	}
	if _, err := f.s.StartTask(f.now, "nobody", window1, "x"); !errors.Is(err, ErrUnknownGuest) {
		t.Errorf("unknown guest: %v", err)
	}
	long := f.startTask(window1, strings.Repeat("x", 5000))
	if got := f.s.TaskOf("alice", window1); len([]rune(got)) > f.s.cfg.MaxTextLen || long.Previous != "" {
		t.Fatalf("an oversized task was kept at %d characters", len([]rune(got)))
	}
}

func TestATaskEndsWithItsAgent(t *testing.T) {
	ends := map[string]func(f *fixture){
		"its last conversation ended": func(f *fixture) {
			if err := f.s.EndSession(f.now, "alice", "conv-1"); err != nil {
				t.Fatal(err)
			}
			f.tick(f.s.cfg.Grace + time.Second)
		},
		"alice left": func(f *fixture) {
			if err := f.s.RemoveGuest(f.now, "alice", "left"); err != nil {
				t.Fatal(err)
			}
		},
		"a new conversation started in it": func(f *fixture) { f.s.EndTask(f.now, "alice", window1) },
		"nothing was heard from it":        func(f *fixture) { f.tick(f.s.cfg.MaxAge) },
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if err := f.s.StartSession(f.now, "alice", "conv-1", window1, "claude", "main"); err != nil {
				t.Fatal(err)
			}
			f.startTask(window1, "invite expiry")
			f.startTask(window2, "settings page")
			end(f)
			if slices.ContainsFunc(f.s.Board(f.now, 0).Tasks, func(ti TaskInfo) bool { return ti.Text == "invite expiry" }) {
				t.Fatalf("tasks = %q; window 1's should be gone", f.tasks())
			}
		})
	}
}

func TestAWorkingAgentKeepsItsTask(t *testing.T) {
	f := newFixture(t)
	f.startTask(window1, "invite expiry")
	f.startTask(window2, "settings page")
	for range 5 {
		f.tick(f.s.cfg.MaxAge / 4)
		if err := f.s.AgentActive(f.now, "alice", window1, ""); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.tasks(); !slices.Equal(got, []string{"alice (claude 1): invite expiry"}) {
		t.Fatalf("tasks = %q, want the busy window's kept and the silent one's dropped", got)
	}
}
