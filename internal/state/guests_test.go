package state

import (
	"errors"
	"slices"
	"testing"
	"time"

	"vibe-team/internal/pathkey"
)

func TestAddGuestRules(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxGuests = 4 })
	tests := []struct {
		name string
		id   GuestID
		disp string
		want error
	}{
		{name: "name taken ignoring case", id: "g4", disp: "ALICE", want: ErrNameTaken},
		{name: "empty after cleaning", id: "g4", disp: "\x1b[0m \n", want: ErrBadName},
		{name: "empty id", id: "", disp: "dave", want: ErrInvalidRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.s.AddGuest(f.now, tt.id, tt.disp, false); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
	f.join("dave", false)
	if _, err := f.s.AddGuest(f.now, "erin", "erin", false); !errors.Is(err, ErrGuestLimit) {
		t.Fatalf("err = %v, want ErrGuestLimit", err)
	}
}

func TestRemoveGuestReleasesEverything(t *testing.T) {
	f := newFixture(t)
	f.open("alice", "mcp")
	f.edit("bob", "s1", "main", "edited.go")
	f.take("bob", "main", "clean.go")
	f.take("carol", "main", "clean.go") // carol waits on bob

	if err := f.s.RemoveGuest(f.now, "bob", "kicked by host"); err != nil {
		t.Fatal(err)
	}

	if f.holders("edited.go") != nil || f.holders("clean.go") != nil {
		t.Fatal("a removed guest still holds files")
	}
	recs := f.s.Records(f.now, pathkey.MustParse("edited.go"), 0)
	if len(recs) != 1 || recs[0].Commit != "" || recs[0].Name != "bob" {
		t.Fatalf("records = %+v, want bob's uncommitted work recorded", recs)
	}
	if got := types(f.notices("alice", "mcp")); !slices.Contains(got, EventGuestLeft) {
		t.Fatalf("notices = %v, want GUEST_LEFT", got)
	}
	if _, err := f.s.Guest("bob"); !errors.Is(err, ErrUnknownGuest) {
		t.Fatalf("bob still registered: %v", err)
	}
	if res := f.take("carol", "main", "clean.go"); !res.Granted {
		t.Fatal("carol couldn't take the freed file")
	}
}

func TestGuestsSortedByName(t *testing.T) {
	f := newFixture(t)
	f.join("Zed", false)
	f.join("dave", false)

	var names []string
	for _, g := range f.s.Guests() {
		names = append(names, g.Name)
	}

	if want := []string{"alice", "bob", "carol", "dave", "Zed"}; !slices.Equal(names, want) {
		t.Fatalf("guests = %v, want %v", names, want)
	}
}

func TestPlanOverlaps(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")
	if _, err := f.s.BroadcastPlan(f.now, "carol", refs("b.go"), "refactor b"); err != nil {
		t.Fatal(err)
	}

	overlaps, err := f.s.BroadcastPlan(f.now, "bob", refs("a.go", "b.go", "c.go"), "touch everything")

	if err != nil || len(overlaps) != 2 {
		t.Fatalf("overlaps = %+v, %v; want a.go and b.go", overlaps, err)
	}
	if overlaps[0].Holders[0].Name != "alice" || !slices.Equal(overlaps[1].Planners, []string{"carol"}) {
		t.Fatalf("overlaps = %+v, want alice holding a.go and carol planning b.go", overlaps)
	}
	f.tick(f.s.cfg.PlanTTL)
	if plans := f.s.Board(f.now, 0).Plans; len(plans) != 0 {
		t.Fatalf("plans = %+v, want none after PlanTTL", plans)
	}
}

func TestBoard(t *testing.T) {
	f := newFixture(t)
	f.take("bob", "feat-b", "z.go")
	f.take("alice", "main", "a.go")
	f.take("carol", "main", "a.go") // carol waits
	f.tick(5 * time.Minute)

	b := f.s.Board(f.now, 10)

	if len(b.Leases) != 2 || b.Leases[0].Path.Display() != "a.go" || b.Leases[1].Path.Display() != "z.go" {
		t.Fatalf("leases = %+v, want a.go then z.go", b.Leases)
	}
	a := b.Leases[0]
	if a.Name != "alice" || a.Waiting != 1 || a.HeldFor != 5*time.Minute || a.Left != 10*time.Minute {
		t.Fatalf("a.go = %+v, want alice, 1 waiting, held 5m, 10m left", a)
	}
}
