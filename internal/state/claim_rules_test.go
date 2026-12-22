package state

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDeniedClaimChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "first"})
	before := *f.lease("alice", "a.go")
	f.take("bob", "main", "b.go")
	f.tick(5 * time.Minute)

	res := f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go", "b.go"), Intent: "second", Edit: true})

	if res.Granted {
		t.Fatal("claim granted although b.go is held")
	}
	after := f.lease("alice", "a.go")
	if after.Deadline != before.Deadline || after.Intent != "first" || after.Edited {
		t.Fatalf("a.go = %+v, want it untouched by a denied claim", after)
	}
	if pr := res.Paths[0]; pr.Outcome != OutcomeSkipped || pr.LeaseID != 0 {
		t.Fatalf("a.go result = %+v, want skipped with no lease id", pr)
	}
}

func TestDryRunDoesNotRenew(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")
	before := f.lease("alice", "a.go").Deadline
	f.tick(5 * time.Minute)

	res := f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), DryRun: true, Edit: true})

	if res.Paths[0].Outcome != OutcomeRenewed {
		t.Fatalf("outcome = %v, want renewed", res.Paths[0].Outcome)
	}
	if l := f.lease("alice", "a.go"); l.Deadline != before || l.Edited {
		t.Fatalf("lease = %+v, want a dry run to leave it alone", l)
	}
}

func TestRenewalsDontCountAgainstLeaseLimit(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxLeasesPerGuest = 2 })
	f.take("alice", "main", "a.go", "b.go")

	res := f.take("alice", "main", "a.go", "b.go")

	if got := outcomes(res.Paths); !slices.Equal(got, []Outcome{OutcomeRenewed, OutcomeRenewed}) {
		t.Fatalf("outcomes = %v, want both renewed at the limit", got)
	}
	if _, err := f.s.Claim(f.now, ClaimRequest{Guest: "alice", Paths: refs("a.go", "c.go")}); err != ErrLeaseLimit {
		t.Fatalf("err = %v, want ErrLeaseLimit for one new path over the limit", err)
	}
	if f.lease("alice", "c.go") != nil {
		t.Fatal("a claim rejected for the lease limit still took c.go")
	}
	if res := f.claim(ClaimRequest{Guest: "alice", Paths: refs("c.go", "d.go"), DryRun: true}); !res.Granted {
		t.Fatal("a dry run takes nothing, so the lease limit must not apply")
	}
}

func TestIntentUpdates(t *testing.T) {
	t.Run("declared intent replaces an auto-claim", func(t *testing.T) {
		f := newFixture(t)
		f.edit("alice", "s1", "main", "a.go")

		f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "add refresh tokens"})

		if l := f.lease("alice", "a.go"); l.Auto || l.Intent != "add refresh tokens" {
			t.Fatalf("lease = %+v, want the declared intent", l)
		}
	})
	t.Run("renewal without intent keeps the declared one", func(t *testing.T) {
		f := newFixture(t)
		f.take("alice", "main", "a.go")

		f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("a.go"), Edit: true})

		if l := f.lease("alice", "a.go"); l.Auto || l.Intent != "alice's task" {
			t.Fatalf("lease = %+v, want the earlier intent kept", l)
		}
	})
	t.Run("new lease without intent is an auto-claim", func(t *testing.T) {
		f := newFixture(t)

		f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("a.go"), Edit: true})

		if l := f.lease("alice", "a.go"); !l.Auto || l.Intent != autoIntent {
			t.Fatalf("lease = %+v, want an auto-claim", l)
		}
	})
}

func TestAgentLabel(t *testing.T) {
	f := newFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Session: "s1", Agent: "claude-code", Paths: refs("a.go")})

	f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go")})

	if got := f.s.Board(f.now, 0).Leases[0].Agent; got != "claude-code" {
		t.Fatalf("agent = %q, want the label kept when a renewal gives none", got)
	}
}

func TestCLIClaims(t *testing.T) {
	t.Run("zero hold means the idle TTL", func(t *testing.T) {
		f := newFixture(t)

		f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "by hand", Source: SourceCLI})

		if l := f.lease("alice", "a.go"); l.Hold != f.s.cfg.ActiveTTL || l.Deadline != f.now.Add(f.s.cfg.ActiveTTL) {
			t.Fatalf("lease = %+v, want held for ActiveTTL", l)
		}
	})
	t.Run("re-running the claim renews the hold", func(t *testing.T) {
		f := newFixture(t)
		f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "by hand", Source: SourceCLI, Hold: time.Hour})
		f.tick(50 * time.Minute)

		f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "by hand", Source: SourceCLI, Hold: time.Hour})

		if l := f.lease("alice", "a.go"); l.Deadline != f.now.Add(time.Hour) {
			t.Fatalf("deadline = %v, want an hour from the re-claim", l.Deadline)
		}
	})
	t.Run("an agent edit keeps it a CLI lease", func(t *testing.T) {
		f := newFixture(t)
		f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "by hand", Source: SourceCLI, Hold: time.Hour})

		f.edit("alice", "s1", "main", "a.go")

		if l := f.lease("alice", "a.go"); l.Source != SourceCLI || l.Hold != time.Hour {
			t.Fatalf("lease = %+v, want the person's hold kept", l)
		}
	})
}

func TestWarnModeBranchSwitching(t *testing.T) {
	t.Run("moving onto the holder's branch is denied", func(t *testing.T) {
		f := newFixture(t, warnMode)
		f.take("alice", "feat-a", "a.go")
		f.take("bob", "feat-b", "a.go")

		res := f.take("bob", "feat-a", "a.go")

		if res.Paths[0].Outcome != OutcomeDenied {
			t.Fatalf("outcome = %v, want denied on alice's branch", res.Paths[0].Outcome)
		}
		if got := f.lease("bob", "a.go").Branch; got != "feat-b" {
			t.Fatalf("bob's branch = %q, want feat-b kept after the denial", got)
		}
	})
	t.Run("a waiter that gets a co-lease stops waiting", func(t *testing.T) {
		f := newFixture(t, warnMode)
		f.take("alice", "feat-a", "a.go")
		f.take("bob", "feat-a", "a.go") // denied: same branch

		f.take("bob", "feat-b", "a.go")

		for _, l := range f.s.Board(f.now, 0).Leases {
			if l.Waiting != 0 {
				t.Fatalf("%s shows %d waiting, want bob removed once he holds it", l.Name, l.Waiting)
			}
		}
	})
	t.Run("waiters hear nothing while another branch still holds", func(t *testing.T) {
		f := newFixture(t, warnMode)
		f.open("carol", "mcp")
		f.take("alice", "feat-a", "a.go")
		f.take("bob", "feat-b", "a.go")
		f.take("carol", "feat-a", "a.go") // denied: alice holds feat-a

		f.release("bob", "", "a.go")
		if got := types(f.notices("carol", "mcp")); slices.Contains(got, EventFileAvailable) {
			t.Fatal("carol was told a.go is free while alice still holds it")
		}
		f.release("alice", "", "a.go")
		if got := types(f.notices("carol", "mcp")); !slices.Contains(got, EventFileAvailable) {
			t.Fatalf("notices = %v, want FILE_AVAILABLE once nobody holds it", got)
		}
	})
}

func TestReportEditsIsPerPath(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "b.go")

	res := f.edit("bob", "s1", "main", "a.go", "b.go")

	if got := outcomes(res); !slices.Equal(got, []Outcome{OutcomeGranted, OutcomeConflict}) {
		t.Fatalf("outcomes = %v, want a.go taken and b.go a conflict", got)
	}
	if f.lease("bob", "a.go") == nil {
		t.Fatal("one conflicting path stopped bob's other edit from being recorded")
	}
}

func TestReportEditsCoLeasesInWarnMode(t *testing.T) {
	f := newFixture(t, warnMode)
	f.take("alice", "feat-a", "a.go")

	res := f.edit("bob", "s1", "feat-b", "a.go")

	if res[0].Outcome != OutcomeCoLeased || len(res[0].Warnings) == 0 {
		t.Fatalf("result = %+v, want a co-lease with an overlap warning", res[0])
	}
}

func TestReportEditsUnparksOwnLease(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.tick(f.s.cfg.ActiveTTL)

	res := f.edit("alice", "s1", "main", "a.go")

	if l := f.lease("alice", "a.go"); res[0].Outcome != OutcomeRenewed || l.Parked || l.GrantedAt != f.now {
		t.Fatalf("lease = %+v, want unparked with a fresh grant time", l)
	}
}

func TestReportEditsLeaseLimitIgnoresConflicts(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxLeasesPerGuest = 1 })
	f.take("bob", "main", "b.go")

	res := f.edit("alice", "s1", "main", "a.go", "b.go")

	if got := outcomes(res); !slices.Equal(got, []Outcome{OutcomeGranted, OutcomeConflict}) {
		t.Fatalf("outcomes = %v; a conflicting path needs no lease, so it must not count", got)
	}
	if _, err := f.s.ReportEdits(f.now, EditReport{Guest: "alice", Paths: refs("c.go")}); err != ErrLeaseLimit {
		t.Fatalf("err = %v, want ErrLeaseLimit", err)
	}
	if f.lease("alice", "c.go") != nil {
		t.Fatal("an edit report over the limit still took a lease")
	}
}

func TestConflictReachesOnlyThoseInvolved(t *testing.T) {
	f := newFixture(t)
	f.open("alice", "mcp")
	f.open("carol", "mcp")
	f.take("alice", "main", "a.go")

	f.edit("bob", "s1", "main", "a.go")

	if got := types(f.notices("alice", "mcp")); !slices.Contains(got, EventConflictDetected) {
		t.Fatalf("alice's notices = %v, want the conflict", got)
	}
	if got := types(f.notices("carol", "mcp")); slices.Contains(got, EventConflictDetected) {
		t.Fatal("carol got a conflict notice for a file she has nothing to do with")
	}
}

func TestStalemateTieBreak(t *testing.T) {
	t.Run("the newer lease yields", func(t *testing.T) {
		f := newFixture(t)
		f.take("bob", "main", "b.go")
		f.tick(time.Minute)
		f.take("alice", "main", "a.go") // alice's lease is newer
		f.take("bob", "main", "a.go")   // bob waits on alice

		res := f.take("alice", "main", "b.go")

		if w := res.Paths[0].Warnings; len(w) != 1 || !strings.Contains(w[0], "alice has the newer lease and should release a.go") {
			t.Fatalf("warnings = %v, want alice told to yield", w)
		}
	})
	t.Run("equal grant times fall back to the lease id", func(t *testing.T) {
		older := &Lease{ID: 1, GrantedAt: t0}
		younger := &Lease{ID: 2, GrantedAt: t0}
		if !newer(younger, older) || newer(older, younger) {
			t.Fatal("the higher lease id should count as newer on a tie")
		}
	})
	t.Run("no stalemate when the holder waits on someone else", func(t *testing.T) {
		f := newFixture(t)
		f.take("carol", "main", "c.go")
		f.take("bob", "main", "b.go")
		f.take("bob", "main", "c.go") // bob waits on carol, not alice

		res := f.take("alice", "main", "b.go")

		if w := res.Paths[0].Warnings; len(w) != 0 {
			t.Fatalf("warnings = %v, want none: there is no cycle", w)
		}
	})
}

func TestSessionEndDoesNotReparkAParkedLease(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.tick(f.s.cfg.ActiveTTL)
	parked := f.lease("alice", "a.go")
	if !parked.Parked {
		t.Fatal("setup: lease should be parked")
	}
	deadline := parked.Deadline

	if err := f.s.EndSession(f.now, "alice", "s1"); err != nil {
		t.Fatal(err)
	}
	f.tick(f.s.cfg.Grace)

	if l := f.lease("alice", "a.go"); l == nil || l.Deadline != deadline {
		t.Fatalf("lease = %+v, want the parked deadline unchanged", l)
	}
}

func TestResumeThroughAHookKeepsTheLease(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	if err := f.s.EndSession(f.now, "alice", "s1"); err != nil {
		t.Fatal(err)
	}
	f.tick(time.Minute)

	f.edit("alice", "s1", "main", "a.go")
	f.tick(f.s.cfg.Grace)

	if l := f.lease("alice", "a.go"); l == nil || l.Parked {
		t.Fatalf("lease = %+v, want it held by the resumed session", l)
	}
}

func TestEndingASessionTwiceKeepsTheFirstEnd(t *testing.T) {
	f := newFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("a.go")})
	if err := f.s.EndSession(f.now, "alice", "s1"); err != nil {
		t.Fatal(err)
	}
	f.tick(time.Minute)
	if err := f.s.EndSession(f.now, "alice", "s1"); err != nil {
		t.Fatal(err)
	}

	f.tick(f.s.cfg.Grace - time.Minute)

	if f.lease("alice", "a.go") != nil {
		t.Fatal("a second SessionEnd restarted the grace period")
	}
}

func TestAdvanceEmitsExpiryOnItsOwn(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")
	f.tick(f.s.cfg.ActiveTTL)

	f.s.Advance(f.now)

	events, _, err := f.s.Feed(f.now, "bob", 0, 0)
	if err != nil || !slices.Contains(types(events), EventLeaseExpired) {
		t.Fatalf("feed = %v, %v; want the sweeper's LEASE_EXPIRED", types(events), err)
	}
}

func TestAWaiterHearsAsSoonAsNothingBlocksIt(t *testing.T) {
	f := newFixture(t, warnMode)
	f.take("alice", "main", "a.go")
	f.take("carol", "feat", "a.go") // co-leased on another branch
	f.open("bob", "mcp")
	if res := f.take("bob", "main", "a.go"); res.Granted {
		t.Fatal("bob got a file alice holds on his branch")
	}

	f.release("carol", "", "a.go")
	if got := types(f.notices("bob", "mcp")); slices.Contains(got, EventFileAvailable) {
		t.Fatalf("notices = %v; alice still blocks bob", got)
	}
	f.take("carol", "feat", "a.go")
	f.release("alice", "", "a.go")
	if got := types(f.notices("bob", "mcp")); !slices.Contains(got, EventFileAvailable) {
		t.Fatalf("notices = %v; only a co-lease on another branch is left, which doesn't block bob", got)
	}
	if res := f.take("bob", "main", "a.go"); !res.Granted {
		t.Fatalf("bob's claim after the notice: %v", outcomes(res.Paths))
	}
}
