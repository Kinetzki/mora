// Spec: docs/design/session-roles.tests.md
package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMessagesAndRoles(t *testing.T) {
	refused := func(t *testing.T, f *fixture, req MessageRequest, want string) {
		t.Helper()
		if req.Text == "" {
			req.Text = "run the tests"
		}
		if _, err := f.s.SendMessage(f.now, req); !errors.Is(err, ErrNoRecipient) || !strings.HasSuffix(err.Error(), want) {
			t.Fatalf("err = %v, want one ending in %q", err, want)
		}
		if len(f.s.inbox) != 0 {
			t.Fatalf("inbox = %v, want nothing sent", f.s.inbox)
		}
	}

	t.Run("T-MESSAGES-11: a role is an address", func(t *testing.T) {
		f := newMessageFixture(t)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "test runner"})
		want := Recipient{Name: "alice (claude 2)", Open: true, Role: "test runner", Own: true}
		if got := f.message("alice", alice1, "TEST Runner", "run the tests"); !slices.Equal(got, []Recipient{want}) {
			t.Fatalf("sent = %+v, want %+v", got, want)
		}
		f.wantInbox("alice", alice2, "alice (claude 1): run the tests")

		f.listener("alice", alice2).waits("nothing left")
		want.Listening = true
		if got := f.message("alice", alice1, "claude 2", "again"); !slices.Equal(got, []Recipient{want}) {
			t.Fatalf("sent = %+v, want %+v", got, want)
		}
		want.Own = false
		if got := f.message("bob", bob1, "test runner", "for me too"); !slices.Equal(got, []Recipient{want}) {
			t.Fatalf("sent = %+v, want %+v", got, want)
		}
	})

	t.Run("T-MESSAGES-12: your own session goes before a teammate's", func(t *testing.T) {
		f := newMessageFixture(t)
		f.setRole(RoleRequest{Guest: "bob", Instance: bob1, Name: "test runner"})
		if got := f.message("alice", alice1, "test runner", "one"); got[0].Name != "bob (codex 1)" {
			t.Fatalf("sent = %+v, want bob's, the only one", got)
		}
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "test runner"})
		if got := f.message("alice", alice1, "test runner", "two"); got[0].Name != "alice (claude 2)" {
			t.Fatalf("sent = %+v, want alice's own", got)
		}
		if got := f.message("alice", alice2, "test runner", "three"); got[0].Name != "bob (codex 1)" {
			t.Fatalf("the test runner itself reached %+v, want the other one", got)
		}
		f.s.inbox = map[GuestID][]letter{}
		refused(t, f, MessageRequest{Guest: "carol", To: "test runner"}, `Name one: alice (claude 2), the "test runner"; bob (codex 1), the "test runner"`)
	})

	t.Run("T-MESSAGES-12: a person or a window of that name goes first", func(t *testing.T) {
		f := newMessageFixture(t)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "dave"})
		f.join("dave", false)
		if got := f.message("bob", bob1, "dave", "hello"); got[0].Name != "dave" {
			t.Fatalf("sent = %+v, want dave, who joined since", got)
		}
	})

	t.Run("T-MESSAGES-13: several with the same role", func(t *testing.T) {
		f := newMessageFixture(t)
		f.window("alice", "a3", "claude:4:4")
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "test runner"})
		f.setRole(RoleRequest{Guest: "alice", Instance: "claude:4:4", Name: "Test Runner"})
		refused(t, f, MessageRequest{Guest: "alice", Instance: alice1, To: "test runner"},
			`several sessions are the "test runner". Name one: alice (claude 2), the "test runner"; alice (claude 3), the "Test Runner"`)

		f.closeWindow("alice", "a2") // within the grace period it still has the role
		if got := f.message("alice", alice1, "test runner", "run them"); got[0].Name != "alice (claude 3)" {
			t.Fatalf("sent = %+v, want the one that is open", got)
		}
	})

	t.Run("T-MESSAGES-14: no session with that role", func(t *testing.T) {
		f := newMessageFixture(t)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: "researcher"})
		refused(t, f, MessageRequest{Guest: "alice", Instance: alice1, To: "test runner"},
			`no other session here is called "test runner". There is: alice (claude 2), the "researcher"; bob (codex 1); carol`)
		refused(t, f, MessageRequest{Guest: "alice", Instance: alice2, To: "researcher"},
			`no other session here is called "researcher". There is: alice (claude 1); bob (codex 1); carol`)
	})

	t.Run("T-MESSAGES-15: up to 2,000 characters, as one line", func(t *testing.T) {
		f := newMessageFixture(t)
		for _, n := range []int{500, 2000} {
			f.message("bob", bob1, "alice (claude 1)", strings.Repeat("\xc3\xa9", n))
		}
		f.message("bob", bob1, "alice (claude 1)", "2 tests fail:\n  - TestA\n  - TestB")
		if got := f.reads("alice", alice1); len(got) != 3 || got[2] != "bob (codex 1): 2 tests fail: - TestA - TestB" {
			t.Fatalf("read %q", got)
		}
		_, err := f.s.SendMessage(f.now, MessageRequest{Guest: "bob", Instance: bob1, To: "alice (claude 1)", Text: strings.Repeat("x", 2001)})
		if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "1 to 2000 characters, and this one has 2001") {
			t.Fatalf("err = %v, want it refused, not cut", err)
		}
	})

	t.Run("T-MESSAGES-15: mora watch shows the start of a long one", func(t *testing.T) {
		f := newMessageFixture(t)
		f.message("bob", bob1, "alice (claude 1)", strings.Repeat("x", 2000))
		events, _, err := f.s.Feed(f.now, "bob", 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := events[len(events)-1].Message, "bob (codex 1) to alice (claude 1): "+strings.Repeat("x", 199)+"…"; got != want {
			t.Fatalf("event = %q, want %q", got, want)
		}
	})

	t.Run("T-MESSAGES-16: a reply holds 5 messages and 6,000 characters", func(t *testing.T) {
		long := strings.Repeat("x", 2000)
		tests := map[string]struct {
			send []string
			want []int // how many each reply holds
		}{
			"exactly full":                     {[]string{long, long, long}, []int{3}},
			"one character over":               {[]string{long, long, long[:1999], "ab", "c"}, []int{3, 2}},
			"a long one, then short ones":      {[]string{long, "a", "b", "c", "d"}, []int{5}},
			"short ones don't overtake a long": {[]string{long, long, long[:1500], long, "a"}, []int{3, 2}},
		}
		for name, tt := range tests {
			t.Run(name, func(t *testing.T) {
				f := newMessageFixture(t)
				for _, text := range tt.send {
					f.message("bob", bob1, "alice (claude 1)", text)
				}
				var read []string
				for i, want := range tt.want {
					msgs, left := f.s.TakeMessages(f.now, "alice", alice1)
					for _, m := range msgs {
						read = append(read, m.Text)
					}
					if len(msgs) != want || left != len(tt.send)-len(read) {
						t.Fatalf("reply %d has %d messages with %d left, want %d", i+1, len(msgs), left, want)
					}
				}
				if !slices.Equal(read, tt.send) {
					t.Fatal("they came out of order")
				}
			})
		}
		t.Run("one that is too long by itself still comes", func(t *testing.T) {
			f := newMessageFixture(t, func(c *Config) { c.MaxReplyLen = 100 })
			f.message("bob", bob1, "alice (claude 1)", long)
			f.message("bob", bob1, "alice (claude 1)", "short")
			if msgs, left := f.s.TakeMessages(f.now, "alice", alice1); len(msgs) != 1 || left != 1 {
				t.Fatalf("%d messages, %d left; want the long one alone", len(msgs), left)
			}
		})
	})

	t.Run("T-MESSAGES-17: her own sessions' messages without the teammates'", func(t *testing.T) {
		f := newMessageFixture(t)
		for i := range 3 {
			f.message("bob", bob1, "alice (claude 2)", fmt.Sprint("bob ", i))
			f.message("alice", alice1, "claude 2", fmt.Sprint("own ", i))
			f.tick(time.Second)
		}
		msgs, left := f.s.TakeOwnMessages(f.now, "alice", alice2)
		if want := []string{"alice (claude 1): own 0", "alice (claude 1): own 1", "alice (claude 1): own 2"}; !slices.Equal(texts(msgs), want) || left != 0 {
			t.Fatalf("read %q with %d left, want %q", texts(msgs), left, want)
		}
		f.wantInbox("alice", alice2, "bob (codex 1): bob 0", "bob (codex 1): bob 1", "bob (codex 1): bob 2")
	})
}
