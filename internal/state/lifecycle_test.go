package state

import (
	"slices"
	"testing"
	"time"
)

func TestIdleExpiry(t *testing.T) {
	t.Run("untouched lease frees", func(t *testing.T) {
		f := newFixture(t)
		f.open("bob", "mcp")
		f.take("alice", "main", "a.go")

		f.tick(f.s.cfg.ActiveTTL)

		if f.lease("alice", "a.go") != nil {
			t.Fatal("idle lease did not expire")
		}
		if got := types(f.notices("bob", "mcp")); !slices.Contains(got, EventLeaseExpired) {
			t.Fatalf("notices = %v, want LEASE_EXPIRED", got)
		}
	})
	t.Run("edited lease parks, then expires", func(t *testing.T) {
		f := newFixture(t)
		f.take("alice", "main", "a.go")
		f.edit("alice", "", "main", "a.go")

		f.tick(f.s.cfg.ActiveTTL)

		l := f.lease("alice", "a.go")
		if l == nil || !l.Parked {
			t.Fatalf("lease = %+v, want parked: the edits exist only in alice's clone", l)
		}
		if res := f.take("bob", "main", "a.go"); res.Granted || !res.Paths[0].Holders[0].Parked {
			t.Fatal("a parked lease must still block others")
		}
		f.tick(f.s.cfg.ParkedTTL)
		if f.lease("alice", "a.go") != nil {
			t.Fatal("parked lease outlived ParkedTTL")
		}
	})
	t.Run("owner reclaiming a parked lease unparks it", func(t *testing.T) {
		f := newFixture(t)
		f.edit("alice", "", "main", "a.go")
		f.tick(f.s.cfg.ActiveTTL)

		res := f.take("alice", "main", "a.go")

		if l := f.lease("alice", "a.go"); res.Paths[0].Outcome != OutcomeRenewed || l.Parked {
			t.Fatalf("lease = %+v, want unparked and renewed", l)
		}
	})
}

func TestMaxAgeCapsRenewals(t *testing.T) {
	f := newFixture(t)
	first := f.take("alice", "main", "a.go")

	for elapsed := time.Duration(0); elapsed < f.s.cfg.MaxAge-10*time.Minute; elapsed += 10 * time.Minute {
		f.tick(10 * time.Minute)
		f.take("alice", "main", "a.go")
	}
	f.tick(10 * time.Minute)

	if f.lease("alice", "a.go") != nil {
		t.Fatal("renewals kept the lease past MaxAge")
	}
	if again := f.take("alice", "main", "a.go"); again.Paths[0].LeaseID == first.Paths[0].LeaseID {
		t.Fatal("re-claiming after MaxAge should start a new lease")
	}
}

func TestCLIHold(t *testing.T) {
	f := newFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "manual fix", Source: SourceCLI, Hold: time.Hour})
	f.claim(ClaimRequest{Guest: "bob", Paths: refs("b.go"), Intent: "long one", Source: SourceCLI, Hold: 10 * time.Hour})

	f.tick(59 * time.Minute)
	if f.lease("alice", "a.go") == nil {
		t.Fatal("--for 1h lease ended before an hour")
	}
	f.tick(time.Minute)
	if f.lease("alice", "a.go") != nil {
		t.Fatal("--for 1h lease outlived its hold")
	}
	if l := f.lease("bob", "b.go"); l.Deadline.Sub(t0) != f.s.cfg.MaxAge {
		t.Fatalf("hold = %v, want capped at MaxAge %v", l.Deadline.Sub(t0), f.s.cfg.MaxAge)
	}
}

func TestSessionEndGrace(t *testing.T) {
	tests := []struct {
		name       string
		edited     bool
		resume     bool
		wantHeld   bool
		wantParked bool
	}{
		{name: "untouched lease frees after grace", wantHeld: false},
		{name: "edited lease parks after grace", edited: true, wantHeld: true, wantParked: true},
		{name: "resume within grace keeps the lease", resume: true, wantHeld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("a.go"), Intent: "task", Edit: tt.edited})
			if err := f.s.EndSession(f.now, "alice", "s1"); err != nil {
				t.Fatal(err)
			}

			f.tick(f.s.cfg.Grace - time.Second)
			if f.lease("alice", "a.go") == nil {
				t.Fatal("lease ended inside the grace period")
			}
			if tt.resume {
				if err := f.s.StartSession(f.now, "alice", "s1", "", "claude-code", "main"); err != nil {
					t.Fatal(err)
				}
			}
			f.tick(2 * time.Second)

			l := f.lease("alice", "a.go")
			if (l != nil) != tt.wantHeld {
				t.Fatalf("held = %v, want %v", l != nil, tt.wantHeld)
			}
			if l != nil && l.Parked != tt.wantParked {
				t.Fatalf("parked = %v, want %v", l.Parked, tt.wantParked)
			}
		})
	}
}

func TestSessionEndLeavesCLIAndMCPLeasesAlone(t *testing.T) {
	f := newFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Paths: refs("cli.go"), Intent: "by hand", Source: SourceCLI, Hold: time.Hour})
	f.take("alice", "main", "mcp.go")
	f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("hook.go")})
	if err := f.s.EndSession(f.now, "alice", "s1"); err != nil {
		t.Fatal(err)
	}

	f.tick(f.s.cfg.Grace)

	if f.lease("alice", "cli.go") == nil || f.lease("alice", "mcp.go") == nil {
		t.Fatal("ending an agent session released leases it never touched")
	}
	if f.lease("alice", "hook.go") != nil {
		t.Fatal("the session's own lease should have ended")
	}
}
