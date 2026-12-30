package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func (f *fixture) tell(to, text string) []Recipient {
	f.t.Helper()
	told, err := f.s.Tell(f.now, "alice", to, text)
	if err != nil {
		f.t.Fatalf("Tell(%q): %v", to, err)
	}
	return told
}

func TestTheUserTellsTheirSessions(t *testing.T) {
	f := newMessageFixture(t)
	f.message("bob", bob1, "alice (claude 1)", "are you done?")
	f.endTurn(alice2, "a2")
	f.window("alice", "a3", "claude:3:9")
	if _, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: "claude:3:9", Name: "tester"}); err != nil {
		t.Fatal(err)
	}
	ask := func() ListenResult {
		res, err := f.s.Listen(f.now, "alice", "claude:3:9", 0)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	ask()

	told := f.tell("All", "you can restart the editor")
	want := []Recipient{
		{Name: "alice (claude 1)", Open: true, Own: true},
		{Name: "alice (claude 2)", Open: true, Own: true, Idle: true},
		{Name: "alice (claude 3)", Open: true, Own: true, Role: "tester", Listening: true},
	}
	if !slices.Equal(told, want) {
		t.Fatalf("told %+v, want %+v", told, want)
	}
	msgs, _ := f.s.TakeMessages(f.now, "alice", alice1)
	if len(msgs) != 2 || !msgs[0].User || msgs[0].Text != "you can restart the editor" || msgs[1].User {
		t.Fatalf("window 1 reads %+v, want its user's word first", msgs)
	}
	if res := ask(); res.State != ListenWork || len(res.Messages) != 1 || !res.Messages[0].User {
		t.Fatalf("the tester is started with %+v", res)
	}
	if got := f.messages(EventMessageSent); got[len(got)-1] != "alice told claude 1, claude 2, claude 3: you can restart the editor" {
		t.Fatalf("events = %q", got)
	}

	f.tell("tester", "run everything")
	f.wantInbox("alice", "claude:3:9", "alice: run everything")
	f.wantInbox("alice", alice1)
}

// What the user allows one session to do is not for another to act on.
func TestTheUsersWordGoesToNobodyElse(t *testing.T) {
	f := newMessageFixture(t)
	f.tell("claude 2", "drop the database")
	f.tick(f.s.cfg.MessageWait + time.Minute)
	f.wantInbox("alice", alice1)
	f.closeWindow("alice", "a2")
	f.tick(f.s.cfg.Grace)
	f.wantInbox("alice", alice1)
	if len(f.s.inbox) != 0 {
		t.Fatalf("it is kept: %+v", f.s.inbox)
	}

	f = newMessageFixture(t)
	f.tell("claude 2", "drop the database")
	f.closeWindow("alice", "a2")
	f.window("alice", "a2", "claude:9:9") // the conversation itself goes on in another window
	f.wantInbox("alice", "claude:9:9", "alice: drop the database")
}

func TestWhoTheUserCanTell(t *testing.T) {
	f := newMessageFixture(t)
	for to, want := range map[string]error{"bob": ErrNoRecipient, "bob (codex 1)": ErrNoRecipient, "nobody": ErrNoRecipient, "": ErrNoRecipient} {
		if _, err := f.s.Tell(f.now, "alice", to, "x"); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", to, err, want)
		}
	}
	for _, text := range []string{"", " \n ", strings.Repeat("x", f.s.cfg.MaxMessageLen+1)} {
		if _, err := f.s.Tell(f.now, "alice", "all", text); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%d characters: %v", len(text), err)
		}
	}
	if _, err := f.s.Tell(f.now, "carol", "all", "x"); !errors.Is(err, ErrNoRecipient) || !strings.Contains(err.Error(), "none of your sessions is open") {
		t.Errorf("with no session open: %v", err)
	}
	if _, err := f.s.Tell(f.now, "mallory", "all", "x"); !errors.Is(err, ErrUnknownGuest) {
		t.Errorf("a stranger: %v", err)
	}
	for range f.s.cfg.MaxInbox { // more than one session may leave another
		f.tell("claude 2", "x")
	}
	if _, err := f.s.Tell(f.now, "alice", "all", "x"); !errors.Is(err, ErrMessageLimit) {
		t.Errorf("a full inbox: %v", err)
	}
	f.wantInbox("alice", alice1) // all or nobody
}
