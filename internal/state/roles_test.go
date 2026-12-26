// Spec: docs/design/session-roles.tests.md
package state

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/pathkey"
)

func (f *fixture) setRole(req RoleRequest) []pathkey.Ref {
	f.t.Helper()
	holding, err := f.s.SetRole(f.now, req)
	if err != nil {
		f.t.Fatalf("SetRole(%+v): %v", req, err)
	}
	return holding
}

// roles lists every role as the board shows it.
func (f *fixture) roles() []string {
	var out []string
	for _, r := range f.s.Board(f.now, 0).Roles {
		line := r.Name + " (" + r.Instance + "): " + r.Role
		for _, flag := range []struct {
			on   bool
			word string
		}{{r.ReadOnly, "read-only"}, {r.Watch, "watching"}, {r.Listening, "listening"}, {r.Paused, "paused"}} {
			if flag.on {
				line += ", " + flag.word
			}
		}
		out = append(out, line)
	}
	return out
}

func (f *fixture) wantRoles(want ...string) {
	f.t.Helper()
	if got := f.roles(); !slices.Equal(got, want) {
		f.t.Fatalf("roles = %q, want %q", got, want)
	}
}

// heard lists the notices one of a guest's agents has not read yet.
func (f *fixture) heard(guest string, inst InstanceID) []string {
	f.t.Helper()
	b, err := f.s.Notices(f.now, NoticeQuery{Guest: GuestID(guest), Instance: inst, Channel: "of " + string(inst)})
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, e := range b.Events {
		out = append(out, e.Message)
	}
	return out
}

func TestRoles(t *testing.T) {
	// alice2 is "claude 2", the session that gets the role in most of these.
	start := func(t *testing.T) *fixture {
		f := newMessageFixture(t)
		for guest, insts := range map[string][]InstanceID{"alice": {alice1, alice2}, "bob": {bob1}} {
			for _, inst := range insts {
				f.heard(guest, inst)
			}
		}
		return f
	}
	tester := RoleRequest{Guest: "alice", Instance: alice2, Name: "test runner"}
	locked := RoleRequest{Guest: "alice", Instance: alice2, Name: "reviewer", ReadOnly: true}

	t.Run("T-ROLES-01: a session gets a role, and the others hear of it once", func(t *testing.T) {
		f := start(t)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: " test\nrunner ", About: "runs go test"})
		f.wantRoles("alice (claude 2): test runner")
		want := []string{`alice (claude 2) is the "test runner" now: runs go test`}
		if a, b := f.heard("alice", alice1), f.heard("bob", bob1); !slices.Equal(a, want) || !slices.Equal(b, want) {
			t.Fatalf("alice's other window heard %q, bob %q, want %q", a, b, want)
		}
		if got := f.heard("alice", alice2); len(got) != 0 {
			t.Fatalf("the session itself heard %q", got)
		}
	})

	t.Run("T-ROLES-02: another role replaces it, the same one changes nothing", func(t *testing.T) {
		f := start(t)
		f.setRole(tester)
		f.heard("bob", bob1)
		since := f.s.Board(f.now, 0).Roles[0].For
		f.tick(time.Hour)
		f.setRole(tester)
		if got := f.heard("bob", bob1); len(got) != 0 {
			t.Fatalf("bob heard %q about the same role again", got)
		}
		if got := f.s.Board(f.now, 0).Roles[0].For; got != since+time.Hour {
			t.Fatalf("the same role counts from anew: %v", got)
		}
		for _, next := range []RoleRequest{
			{Guest: "alice", Instance: alice2, Name: "test runner", About: "unit tests only"},
			{Guest: "alice", Instance: alice2, Name: "researcher"},
			{Guest: "alice", Instance: alice2, Name: "researcher", Watch: true},
		} {
			f.setRole(next)
			if got, _ := f.s.RoleOf(f.now, "alice", alice2); got.Role != next.Name || got.About != next.About || got.Watch != next.Watch {
				t.Fatalf("role = %+v, want %+v", got, next)
			}
			if got := f.heard("bob", bob1); len(got) != 1 {
				t.Fatalf("bob heard %q, want one line about %+v", got, next)
			}
		}
	})

	t.Run("T-ROLES-03: a name nobody could address is refused", func(t *testing.T) {
		f := start(t)
		f.setRole(tester)
		for _, name := range []string{
			"", " \x1b[31m\x1b[0m\n", strings.Repeat("x", 41), // empty, or cut short it would be another name
			"Bob", "carol", "CLAUDE 2", "claude 9", "codex 1", "bob (codex 1)", // a person or a window
		} {
			if _, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: alice2, Name: name}); !errors.Is(err, ErrInvalidRequest) {
				t.Errorf("%q: err = %v, want ErrInvalidRequest", name, err)
			}
		}
		f.wantRoles("alice (claude 2): test runner")
		for _, name := range []string{strings.Repeat("\xc3\xa9", 40), "tester 2", "claude", "bob's helper"} {
			f.setRole(RoleRequest{Guest: "alice", Instance: alice2, Name: name})
		}
	})

	t.Run("T-ROLES-04: a role belongs to an agent's window", func(t *testing.T) {
		f := start(t)
		for _, inst := range []InstanceID{"", "claude:99:99", "not an id"} {
			_, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: inst, Name: "test runner"})
			if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "belongs to an agent's session") {
				t.Errorf("%q: err = %v", inst, err)
			}
		}
		f.wantRoles()
	})

	t.Run("T-ROLES-05: its session drops it", func(t *testing.T) {
		f := start(t)
		f.setRole(tester)
		f.heard("bob", bob1)
		was, err := f.s.DropRole(f.now, "alice", alice2, "")
		if err != nil || was.Role != "test runner" || was.Name != "alice" || was.Instance != "claude 2" {
			t.Fatalf("dropped %+v, %v", was, err)
		}
		f.wantRoles()
		if got, want := f.heard("bob", bob1), []string{`alice (claude 2) is no longer the "test runner"`}; !slices.Equal(got, want) {
			t.Fatalf("bob heard %q, want %q", got, want)
		}
		if _, err := f.s.DropRole(f.now, "alice", alice2, ""); !errors.Is(err, ErrUnknownRecord) {
			t.Fatalf("dropping none: %v", err)
		}
	})

	t.Run("T-ROLES-06: no agent changes or drops a read-only role", func(t *testing.T) {
		f := start(t)
		f.setRole(locked)
		f.setRole(locked) // the same one again is no change
		for name, req := range map[string]RoleRequest{
			"another name":       {Guest: "alice", Instance: alice2, Name: "coder", ReadOnly: true},
			"no longer locked":   {Guest: "alice", Instance: alice2, Name: "reviewer"},
			"another line on it": {Guest: "alice", Instance: alice2, Name: "reviewer", About: "may edit", ReadOnly: true},
		} {
			if _, err := f.s.SetRole(f.now, req); !errors.Is(err, ErrRoleLocked) {
				t.Errorf("%s: err = %v, want ErrRoleLocked", name, err)
			}
		}
		for _, session := range []string{"", "claude 2", "reviewer"} {
			if _, err := f.s.DropRole(f.now, "alice", alice2, session); !errors.Is(err, ErrRoleLocked) {
				t.Errorf("the session drops %q: err = %v, want ErrRoleLocked", session, err)
			}
			if _, err := f.s.DropRole(f.now, "alice", alice1, cmp.Or(session, "claude 2")); !errors.Is(err, ErrNotYourRole) {
				t.Errorf("another window drops %q: err = %v, want ErrNotYourRole", session, err)
			}
		}
		f.wantRoles("alice (claude 2): reviewer, read-only")
	})

	t.Run("T-ROLES-07: its user drops it from a terminal", func(t *testing.T) {
		for _, session := range []string{"claude 2", "ALICE (Claude 2)", " reviewer "} {
			f := start(t)
			f.setRole(locked)
			f.heard("alice", alice2)
			if _, err := f.s.DropRole(f.now, "alice", "", session); err != nil {
				t.Fatalf("%q: %v", session, err)
			}
			f.wantRoles()
			// The session has to hear it too, or it goes on refusing to edit.
			if got, want := f.heard("alice", alice2), []string{`alice (claude 2) is no longer the "reviewer": its user dropped it`}; !slices.Equal(got, want) {
				t.Fatalf("the session heard %q, want %q", got, want)
			}
		}
		f := start(t)
		f.setRole(tester)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice1, Name: "Test Runner"})
		for session, want := range map[string]string{
			"":            "name the session",
			"test runner": `Name one: alice (claude 1), the "Test Runner"; alice (claude 2), the "test runner"`,
			"claude 7":    `no session with a role is called "claude 7"`,
		} {
			if _, err := f.s.DropRole(f.now, "alice", "", session); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%q: err = %v, want %q", session, err, want)
			}
		}
		if len(f.roles()) != 2 {
			t.Fatalf("roles = %q, want both kept", f.roles())
		}
	})

	t.Run("T-ROLES-08: no other agent of the clone drops it", func(t *testing.T) {
		f := start(t)
		f.setRole(tester)
		if _, err := f.s.DropRole(f.now, "alice", alice1, "claude 2"); !errors.Is(err, ErrNotYourRole) {
			t.Fatalf("err = %v, want ErrNotYourRole", err)
		}
		f.setRole(RoleRequest{Guest: "alice", Instance: alice1, Name: "reviewer"}) // its own, whatever the other has
		f.wantRoles("alice (claude 1): reviewer", "alice (claude 2): test runner")
	})

	t.Run("T-ROLES-09: nobody else drops it, not even the host", func(t *testing.T) {
		f := start(t)
		f.setRole(RoleRequest{Guest: "bob", Instance: bob1, Name: "reviewer", ReadOnly: true})
		for _, by := range []struct {
			guest GuestID
			inst  InstanceID
		}{{"carol", ""}, {"alice", ""}, {"alice", alice1}} {
			if _, err := f.s.DropRole(f.now, by.guest, by.inst, "bob (codex 1)"); !errors.Is(err, ErrNotYourRole) {
				t.Errorf("%+v: err = %v, want ErrNotYourRole", by, err)
			}
		}
		if _, err := f.s.DropRole(f.now, "mallory", "", "bob (codex 1)"); !errors.Is(err, ErrUnknownGuest) {
			t.Errorf("a stranger: %v", err)
		}
		f.wantRoles("bob (codex 1): reviewer, read-only")
	})

	t.Run("T-ROLES-10: a role ends with its conversation", func(t *testing.T) {
		const kept = "alice (claude 2): reviewer, read-only"
		tests := map[string]struct {
			session SessionID // the conversation that starts; the role was given in a2
			source  string
			inst    InstanceID
			want    []string
		}{
			"cleared":                              {"a3", "clear", alice2, nil},
			"cleared, under the same id":           {"a2", "clear", alice2, nil},
			"a new one":                            {"a3", "startup", alice2, nil},
			"a new one, and the agent doesn't say": {"a3", "", alice2, nil},
			"another one, resumed there":           {"a1", "resume", alice2, nil},
			"resumed":                              {"a2", "resume", alice2, []string{kept}},
			"compacted":                            {"a2", "compact", alice2, []string{kept}},
			"compacted, under a new id":            {"a3", "compact", alice2, []string{kept}},
			"its start reported late":              {"a2", "startup", alice2, []string{kept}},
			"resumed in another window":            {"a2", "resume", "claude:9:9", []string{"alice (claude 3): reviewer, read-only"}},
			"a new one in another window":          {"a3", "startup", "claude:9:9", []string{kept}},
		}
		for name, tt := range tests {
			t.Run(name, func(t *testing.T) {
				f := start(t)
				f.setRole(locked)
				if err := f.s.AgentActive(f.now, "alice", alice2, "a2"); err != nil { // any hook of that conversation
					t.Fatal(err)
				}
				if tt.session != "a2" || tt.inst != alice2 {
					f.closeWindow("alice", "a2")
				}
				f.window("alice", string(tt.session), tt.inst)
				f.s.StartConversation(f.now, "alice", tt.inst, tt.session, tt.source)
				f.wantRoles(tt.want...)
			})
		}
		t.Run("no hook had said which conversation it was", func(t *testing.T) {
			for source, want := range map[string]int{"resume": 1, "compact": 1, "clear": 0, "startup": 0} {
				f := start(t)
				f.setRole(tester)
				f.s.StartConversation(f.now, "alice", alice2, "a2", source)
				if got := f.roles(); len(got) != want {
					t.Errorf("%s: roles = %q, want %d", source, got, want)
				}
			}
		})
		t.Run("a role stays behind when another conversation moves on", func(t *testing.T) {
			f := start(t)
			f.setRole(tester)
			if err := f.s.AgentActive(f.now, "alice", alice2, "a2"); err != nil {
				t.Fatal(err)
			}
			f.window("alice", "a3", alice2) // an earlier conversation of that window
			f.closeWindow("alice", "a2")
			f.closeWindow("alice", "a3")
			f.window("alice", "a3", "claude:9:9")
			f.wantRoles("alice (claude 2): test runner")
			f.tick(f.s.cfg.Grace)
			f.wantRoles()
		})
	})

	t.Run("T-ROLES-11: a role ends with its window or its person", func(t *testing.T) {
		for _, role := range []RoleRequest{tester, locked} {
			f := start(t)
			f.setRole(role)
			f.closeWindow("alice", "a2")
			f.tick(f.s.cfg.Grace - time.Second)
			if len(f.roles()) != 1 {
				t.Fatalf("%s: gone within the grace period", role.Name)
			}
			f.heard("bob", bob1)
			f.tick(time.Second)
			f.wantRoles()
			if got := f.heard("bob", bob1); len(got) != 1 || !strings.Contains(got[0], "no longer") {
				t.Fatalf("bob heard %q", got)
			}

			f = start(t)
			f.setRole(role)
			if err := f.s.RemoveGuest(f.now, "alice", "left"); err != nil {
				t.Fatal(err)
			}
			f.wantRoles()
		}
	})

	t.Run("T-ROLES-12: a silent session loses its role after 4 hours, unless it is read-only or listening", func(t *testing.T) {
		f := start(t)
		f.setRole(locked)
		f.setRole(RoleRequest{Guest: "alice", Instance: alice1, Name: "test runner"})
		f.setRole(RoleRequest{Guest: "bob", Instance: bob1, Name: "researcher"})
		f.tick(4*time.Hour - time.Second)
		if res, err := f.s.Listen(f.now, "bob", bob1, 0); err != nil || res.State != ListenWaiting {
			t.Fatalf("bob's session listens: %+v, %v", res, err)
		}
		if len(f.roles()) != 3 {
			t.Fatalf("roles = %q, want all three just before the limit", f.roles())
		}
		f.tick(10 * time.Second)
		f.wantRoles("alice (claude 2): reviewer, read-only", "bob (codex 1): researcher")
	})

	t.Run("A12: turning read-only names the files the session holds", func(t *testing.T) {
		f := start(t)
		f.claim(ClaimRequest{Guest: "alice", Instance: alice2, Branch: "main", Intent: "x", Paths: refs("mine.go")})
		f.claim(ClaimRequest{Guest: "alice", Instance: alice1, Branch: "main", Intent: "x", Paths: refs("other.go")})
		if got := f.setRole(locked); len(got) != 1 || got[0].Display() != "mine.go" {
			t.Fatalf("holding = %v, want mine.go", got)
		}
	})
}
