package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The windows most of these tests open: two of alice's and one of bob's.
// Carol is in the session with no agent running.
const (
	alice1 = InstanceID("claude:1:1")
	alice2 = InstanceID("claude:2:2")
	bob1   = InstanceID("codex:3:3")
)

func newMessageFixture(t *testing.T, tweaks ...func(*Config)) *fixture {
	t.Helper()
	f := newFixture(t, tweaks...)
	f.window("alice", "a1", alice1)
	f.window("alice", "a2", alice2)
	f.window("bob", "b1", bob1)
	return f
}

func (f *fixture) window(guest, session string, inst InstanceID) {
	f.t.Helper()
	if err := f.s.ResumeSession(f.now, GuestID(guest), SessionID(session), inst); err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.StartSession(f.now, GuestID(guest), SessionID(session), inst, "", "main"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) closeWindow(guest, session string) {
	f.t.Helper()
	if err := f.s.EndSession(f.now, GuestID(guest), SessionID(session)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) message(guest string, inst InstanceID, to, text string) []Recipient {
	f.t.Helper()
	sent, err := f.s.SendMessage(f.now, MessageRequest{Guest: GuestID(guest), Instance: inst, To: to, Text: text})
	if err != nil {
		f.t.Fatalf("message to %s: %v", to, err)
	}
	return sent
}

// reads lists what an agent finds in its inbox, as "sender: text", with the
// agent it was meant for when that is another one.
func (f *fixture) reads(guest string, inst InstanceID) []string {
	f.t.Helper()
	msgs, _ := f.s.TakeMessages(f.now, GuestID(guest), inst)
	var out []string
	for _, m := range msgs {
		line := m.From
		if m.For != "" {
			line += " for " + m.For
		}
		out = append(out, line+": "+m.Text)
	}
	return out
}

func (f *fixture) wantInbox(guest string, inst InstanceID, want ...string) {
	f.t.Helper()
	if got := f.reads(guest, inst); !slices.Equal(got, want) {
		f.t.Fatalf("%s (%s) reads %q, want %q", guest, inst, got, want)
	}
}

func TestAMessageReachesTheSessionItNamesOnce(t *testing.T) {
	f := newMessageFixture(t)
	sent := f.message("bob", bob1, "ALICE (Claude 2)", "login() is now signIn()")
	if want := []Recipient{{Name: "alice (claude 2)", Open: true}}; !slices.Equal(sent, want) {
		t.Fatalf("sent = %+v, want %+v", sent, want)
	}
	f.wantInbox("alice", alice1)
	f.wantInbox("alice", "")
	f.wantInbox("bob", bob1)
	f.wantInbox("carol", "")
	f.tick(12 * time.Minute)
	msgs, _ := f.s.TakeMessages(f.now, "alice", alice2)
	if want := []Message{{From: "bob (codex 1)", Text: "login() is now signIn()", Age: 12 * time.Minute}}; !slices.Equal(msgs, want) {
		t.Fatalf("alice's second window reads %+v, want %+v", msgs, want)
	}
	f.wantInbox("alice", alice2)
}

func TestWhoAMessageIsFor(t *testing.T) {
	const none = "can't tell who this message is for: "
	tests := map[string]struct {
		guest   string
		inst    InstanceID
		to      string
		want    Recipient
		wantErr string
	}{
		"a person with one session":      {"alice", alice1, "bob", Recipient{Name: "bob (codex 1)", Open: true}, ""},
		"a person with none":             {"alice", alice1, "Carol", Recipient{Name: "carol"}, ""},
		"another of your own agents":     {"alice", alice1, "claude 2", Recipient{Name: "alice (claude 2)", Open: true, Own: true}, ""},
		"your one other agent, by name":  {"alice", alice1, "alice", Recipient{Name: "alice (claude 2)", Open: true, Own: true}, ""},
		"from someone without an agent":  {"carol", "", "bob (codex 1)", Recipient{Name: "bob (codex 1)", Open: true}, ""},
		"spaces and escapes around it":   {"alice", alice1, " \x1b[31mbob\n", Recipient{Name: "bob (codex 1)", Open: true}, ""},
		"a person with several sessions": {"bob", bob1, "alice", Recipient{}, none + `alice has several sessions open. Name one: alice (claude 1), working on "bid validation"; alice (claude 2)`},
		"your own label from elsewhere":  {"bob", bob1, "claude 2", Recipient{}, none + `no other session here is called "claude 2". There is: alice (claude 1), working on "bid validation"; alice (claude 2); carol`},
		"nobody of that name":            {"alice", alice1, "dave", Recipient{}, none + `no other session here is called "dave". There is: alice (claude 2); bob (codex 1); carol`},
		"yourself":                       {"alice", alice1, "alice (claude 1)", Recipient{}, none + `no other session here is called "alice (claude 1)"`},
		"yourself, by your only session": {"bob", bob1, "bob", Recipient{}, none + `no other session here is called "bob"`},
		"only spaces":                    {"alice", alice1, "  ", Recipient{}, none},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newMessageFixture(t)
			if _, err := f.s.StartTask(f.now, "alice", alice1, "bid validation"); err != nil {
				t.Fatal(err)
			}
			sent, err := f.s.SendMessage(f.now, MessageRequest{Guest: GuestID(tt.guest), Instance: tt.inst, To: tt.to, Text: "hello"})
			if tt.wantErr != "" {
				if !errors.Is(err, ErrNoRecipient) || !strings.HasPrefix(err.Error(), tt.wantErr) || len(f.s.inbox) != 0 {
					t.Fatalf("err = %v, inbox %v; want %q and nothing sent", err, f.s.inbox, tt.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(sent, []Recipient{tt.want}) {
				t.Fatalf("sent = %+v, %v; want %+v", sent, err, tt.want)
			}
		})
	}
}

func TestAMessageToWhoeverHoldsTheFile(t *testing.T) {
	f := newMessageFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Instance: alice2, Session: "a2", Branch: "main", Paths: refs("api.ts"), Edit: true})
	f.claim(ClaimRequest{Guest: "alice", Branch: "main", Paths: refs("own.ts"), Intent: "by the developer"})
	send := func(guest string, inst InstanceID, file string) ([]Recipient, error) {
		return f.s.SendMessage(f.now, MessageRequest{Guest: GuestID(guest), Instance: inst, HolderOf: refs(file)[0], Text: "done with it?"})
	}

	if sent, err := send("bob", bob1, "API.ts"); err != nil || !slices.Equal(sent, []Recipient{{Name: "alice (claude 2)", Open: true}}) {
		t.Fatalf("to the holder: %+v, %v", sent, err)
	}
	f.wantInbox("alice", alice1)
	if msgs, _ := f.s.TakeMessages(f.now, "alice", alice2); len(msgs) != 1 || msgs[0].Path != "API.ts" {
		t.Fatalf("the holder reads %+v, want the file named", msgs)
	}
	if sent, err := send("alice", alice1, "api.ts"); err != nil || !slices.Equal(sent, []Recipient{{Name: "alice (claude 2)", Open: true, Own: true}}) {
		t.Fatalf("to your other window: %+v, %v", sent, err)
	}

	// No agent is named on a file the developer holds, so any of theirs may answer.
	if sent, err := send("bob", bob1, "own.ts"); err != nil || !slices.Equal(sent, []Recipient{{Name: "alice", Open: true}}) {
		t.Fatalf("to the developer: %+v, %v", sent, err)
	}
	f.wantInbox("alice", alice1, "bob (codex 1): done with it?")

	for file, want := range map[string]string{"free.ts": "nobody holds free.ts", "go.sum": "go.sum is a shared file", "api.ts": "you hold api.ts yourself"} {
		if _, err := send("alice", alice2, file); !errors.Is(err, ErrNoRecipient) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", file, err, want)
		}
	}

	f.closeWindow("alice", "a2")
	f.tick(f.s.cfg.Grace)
	if l := f.lease("alice", "api.ts"); l == nil || !l.Parked {
		t.Fatalf("lease = %+v, want it parked", l)
	}
	if sent, err := send("bob", bob1, "api.ts"); err != nil || !slices.Equal(sent, []Recipient{{Name: "alice", Open: true}}) {
		t.Fatalf("a parked file: %+v, %v; want any of alice's sessions told", sent, err)
	}
}

func TestEveryHolderOfAFileGetsTheMessage(t *testing.T) {
	f := newMessageFixture(t, warnMode)
	f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Paths: refs("api.ts"), Intent: "x"})
	f.claim(ClaimRequest{Guest: "bob", Instance: bob1, Branch: "feat", Paths: refs("api.ts"), Intent: "y"})
	req := MessageRequest{Guest: "carol", HolderOf: refs("api.ts")[0], Text: "I'm renaming this file"}
	if sent, err := f.s.SendMessage(f.now, req); err != nil || len(sent) != 2 {
		t.Fatalf("sent = %+v, %v", sent, err)
	}
	f.wantInbox("alice", alice1, "carol: I'm renaming this file")

	// All or nobody: bob's inbox is full, so alice doesn't get it either.
	for i := range f.s.cfg.MaxInboxPerSender - 1 {
		f.message("carol", "", "bob", fmt.Sprint("note ", i))
	}
	if _, err := f.s.SendMessage(f.now, req); !errors.Is(err, ErrMessageLimit) {
		t.Fatalf("err = %v, want bob's full inbox to refuse it", err)
	}
	f.wantInbox("alice", alice1)
}

func TestAMessageIsNotLostWithItsSession(t *testing.T) {
	const text = "bob (codex 1): use v2"
	t.Run("nobody there: the next session reads it", func(t *testing.T) {
		f := newMessageFixture(t)
		f.message("bob", bob1, "carol", "use v2")
		f.tick(20 * time.Hour)
		f.window("carol", "c1", "cursor:4:4")
		f.wantInbox("carol", "cursor:4:4", text)
	})
	t.Run("the window closed: another one of theirs reads it", func(t *testing.T) {
		f := newMessageFixture(t)
		f.message("bob", bob1, "alice (claude 1)", "use v2")
		f.closeWindow("alice", "a1")
		f.wantInbox("alice", alice2) // it may come back within the grace period
		f.tick(f.s.cfg.Grace)
		f.wantInbox("alice", alice2, "bob (codex 1) for claude 1: use v2")
	})
	t.Run("sent to a window that is already closed", func(t *testing.T) {
		f := newMessageFixture(t)
		f.closeWindow("alice", "a1")
		f.tick(f.s.cfg.Grace)
		if sent := f.message("bob", bob1, "alice (claude 1)", "use v2"); sent[0].Open {
			t.Fatalf("sent = %+v; the sender should hear that window is closed", sent)
		}
		f.wantInbox("alice", alice2, "bob (codex 1) for claude 1: use v2")
	})
	t.Run("the conversation resumed in another process", func(t *testing.T) {
		f := newMessageFixture(t)
		f.message("bob", bob1, "alice (claude 1)", "use v2")
		f.closeWindow("alice", "a1")
		f.window("alice", "a1", "claude:9:9")
		f.wantInbox("alice", alice2)
		f.wantInbox("alice", "claude:9:9", text)
	})
	t.Run("the conversation resumed in the window that wrote to it", func(t *testing.T) {
		f := newMessageFixture(t)
		f.message("alice", alice2, "claude 1", "use v2")
		f.closeWindow("alice", "a1")
		f.closeWindow("alice", "a2")
		f.window("alice", "a1", alice2)
		f.wantInbox("alice", alice2, "alice (claude 2): use v2")
	})
	t.Run("left unread: a window that crashed never says it is gone", func(t *testing.T) {
		f := newMessageFixture(t)
		f.message("bob", bob1, "alice (claude 1)", "use v2")
		f.tick(f.s.cfg.MessageWait - time.Second)
		f.wantInbox("alice", alice2)
		f.tick(time.Second)
		f.wantInbox("alice", alice2, "bob (codex 1) for claude 1: use v2")
		f.wantInbox("alice", alice1)
	})
	t.Run("an agent known through MCP only", func(t *testing.T) {
		f := newMessageFixture(t)
		const mcpOnly = InstanceID("codex:7:7")
		if _, err := f.s.StartTask(f.now, "carol", mcpOnly, "docs"); err != nil {
			t.Fatal(err)
		}
		f.message("bob", bob1, "carol (codex 1)", "use v2")
		f.wantInbox("carol", mcpOnly, text)
	})
}

func TestAMessageForYourClosedWindowIsNotReadBackToYou(t *testing.T) {
	f := newMessageFixture(t)
	f.closeWindow("alice", "a2")
	f.tick(f.s.cfg.Grace)
	f.message("alice", alice1, "claude 2", "take the listing page")
	f.wantInbox("alice", alice1)
	f.window("alice", "a3", "claude:5:5")
	f.wantInbox("alice", "claude:5:5", "alice (claude 1) for claude 2: take the listing page")
}

// A resumed conversation is still the one that wrote the message.
func TestAResumedSenderDoesNotGetItsOwnMessage(t *testing.T) {
	f := newMessageFixture(t)
	f.message("alice", alice1, "claude 2", "leave main.go to me")
	f.message("alice", alice1, "bob", "main.go is mine")
	f.closeWindow("alice", "a1")
	resumed := InstanceID("claude:9:9")
	f.window("alice", "a1", resumed)
	f.tick(f.s.cfg.MessageWait)
	f.wantInbox("alice", resumed)
	f.wantInbox("alice", alice2, "alice (claude 1): leave main.go to me")
	f.wantInbox("bob", bob1, "alice (claude 1): main.go is mine")
}

func TestMessageLimits(t *testing.T) {
	send := func(f *fixture, guest string, inst InstanceID, to string) error {
		_, err := f.s.SendMessage(f.now, MessageRequest{Guest: GuestID(guest), Instance: inst, To: to, Text: "ping"})
		return err
	}
	refused := func(t *testing.T, err error, want string) {
		t.Helper()
		if !errors.Is(err, ErrMessageLimit) || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want one saying %q", err, want)
		}
	}
	t.Run("unread from one sender", func(t *testing.T) {
		f := newMessageFixture(t)
		for range f.s.cfg.MaxInboxPerSender {
			f.message("bob", bob1, "alice (claude 1)", "ping")
		}
		seq := f.s.feed.lastSeq()
		refused(t, send(f, "bob", bob1, "alice (claude 1)"), "alice (claude 1) has 5 unread messages, 5 of them from you")
		if f.s.feed.lastSeq() != seq {
			t.Fatal("a refused message was announced")
		}
		if err := send(f, "carol", "", "alice (claude 1)"); err != nil {
			t.Fatalf("bob's messages keep carol's out: %v", err)
		}
		if err := send(f, "bob", bob1, "alice (claude 2)"); err != nil {
			t.Fatalf("a full inbox closes alice's other window too: %v", err)
		}
		f.reads("alice", alice1)
		if err := send(f, "bob", bob1, "alice (claude 1)"); err != nil {
			t.Fatalf("after they were read: %v", err)
		}
	})
	t.Run("unread in all", func(t *testing.T) {
		f := newMessageFixture(t, func(c *Config) { c.MaxInbox = 6 })
		for range 3 {
			f.message("bob", bob1, "alice (claude 1)", "ping")
			f.message("carol", "", "alice (claude 1)", "ping")
		}
		refused(t, send(f, "bob", bob1, "alice (claude 1)"), "alice (claude 1) has 6 unread messages, 3 of them from you")
	})
	t.Run("none on how many are sent", func(t *testing.T) {
		f := newMessageFixture(t)
		for range 200 {
			f.message("bob", bob1, "alice (claude 1)", "ping")
			f.reads("alice", alice1)
			f.message("alice", alice1, "bob", "ping")
			f.reads("bob", bob1)
			f.tick(time.Second)
		}
	})
	t.Run("one person's five sessions working together", func(t *testing.T) {
		f := newMessageFixture(t)
		windows := []InstanceID{alice1, alice2, "claude:6:6", "claude:7:7", "claude:8:8"}
		for i, w := range windows[2:] {
			f.window("alice", fmt.Sprint("a", i+3), w)
		}
		for range 3 { // 60 messages, none of them read yet
			for from, w := range windows {
				for to := range windows {
					if from != to {
						f.message("alice", w, fmt.Sprint("claude ", to+1), "done with my part")
					}
				}
			}
		}
	})
}

func TestMessageText(t *testing.T) {
	f := newMessageFixture(t)
	tests := map[string]struct {
		text, want string // want "" means refused
	}{
		"several lines become one":   {"renamed it\n\n  - see  auth.ts\t", "renamed it - see auth.ts"},
		"escapes and invisible ones": {"\x1b[2Jdone\xe2\x80\xae \x07now", "done now"},
		"as long as allowed":         {strings.Repeat("\xc3\xa9", 2000), strings.Repeat("\xc3\xa9", 2000)},
		"too long":                   {strings.Repeat("a", 2001), ""},
		"empty":                      {"", ""},
		"nothing left once cleaned":  {" \n\x1b[0m\xe2\x80\x8b", ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := f.s.SendMessage(f.now, MessageRequest{Guest: "bob", Instance: bob1, To: "alice (claude 1)", Text: tt.text})
			if tt.want == "" {
				if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "1 to 2000 characters") {
					t.Fatalf("err = %v, want it refused with the limit", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.wantInbox("alice", alice1, "bob (codex 1): "+tt.want)
		})
	}
}

func TestAMessageNeedsOneAddress(t *testing.T) {
	f := newMessageFixture(t)
	f.take("alice", "main", "api.ts")
	for name, req := range map[string]MessageRequest{
		"none":       {Guest: "bob", Text: "hello"},
		"both":       {Guest: "bob", To: "alice", HolderOf: refs("api.ts")[0], Text: "hello"},
		"a bad id":   {Guest: "bob", Instance: "not an id", To: "alice (claude 1)", Text: "hello"},
		"not a user": {Guest: "mallory", To: "alice (claude 1)", Text: "hello"},
	} {
		if _, err := f.s.SendMessage(f.now, req); !errors.Is(err, ErrInvalidRequest) && !errors.Is(err, ErrUnknownGuest) || len(f.s.inbox) != 0 {
			t.Errorf("%s: err = %v, inbox %v", name, err, f.s.inbox)
		}
	}
}

func TestMessagesComeAFewAtATime(t *testing.T) {
	f := newMessageFixture(t)
	for i := range 7 {
		from := []string{"bob", "carol"}[i%2]
		f.message(from, "", "alice (claude 1)", fmt.Sprint(i))
		f.tick(time.Second)
	}
	msgs, left := f.s.TakeMessages(f.now, "alice", alice1)
	if len(msgs) != 5 || msgs[0].Text != "0" || msgs[4].Text != "4" || left != 2 {
		t.Fatalf("first reply: %+v and %d left, want the five oldest and 2 left", msgs, left)
	}
	f.wantInbox("alice", alice1, "carol: 5", "bob: 6")
}

func TestMessagesShowInBothPeoplesFeedOnly(t *testing.T) {
	f := newMessageFixture(t)
	f.open("alice", "session:a1")
	f.open("alice", "session:a2")
	f.message("bob", bob1, "alice (claude 1)", "use v2")
	seen := func(guest string) (out []string) {
		events, _, err := f.s.Feed(f.now, GuestID(guest), 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Type == EventMessageSent {
				out = append(out, e.Message)
			}
		}
		return out
	}
	want := []string{"bob (codex 1) to alice (claude 1): use v2"}
	if !slices.Equal(seen("alice"), want) || !slices.Equal(seen("bob"), want) || len(seen("carol")) != 0 {
		t.Fatalf("feeds: alice %q, bob %q, carol %q", seen("alice"), seen("bob"), seen("carol"))
	}
	for _, channel := range []string{"session:a1", "session:a2"} {
		if got := types(f.notices("alice", channel)); slices.Contains(got, EventMessageSent) {
			t.Fatalf("notices on %s = %v; the inbox delivers messages, so they'd be told twice", channel, got)
		}
	}
}

func TestLeavingAndMessages(t *testing.T) {
	f := newMessageFixture(t)
	f.message("bob", bob1, "carol", "pushed my part")
	f.message("alice", alice1, "bob", "thanks")
	if err := f.s.RemoveGuest(f.now, "bob", "left the session"); err != nil {
		t.Fatal(err)
	}
	f.wantInbox("carol", "", "bob (codex 1): pushed my part")
	f.join("bob", false)
	f.wantInbox("bob", "")
}
