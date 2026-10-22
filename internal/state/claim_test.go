package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"vibe-team/internal/pathkey"
)

func TestClaimGrantsFreeFile(t *testing.T) {
	f := newFixture(t)
	f.open("bob", "mcp")

	res := f.take("alice", "main", "src/auth.ts")

	if !res.Granted || res.Paths[0].Outcome != OutcomeGranted || res.Paths[0].LeaseID == 0 {
		t.Fatalf("claim = %+v, want a granted lease", res)
	}
	if got := f.holders("src/auth.ts"); !slices.Equal(got, []string{"alice"}) {
		t.Fatalf("holders = %v, want [alice]", got)
	}
	if got := types(f.notices("bob", "mcp")); !slices.Equal(got, []EventType{EventLockAcquired}) {
		t.Fatalf("bob's notices = %v, want LOCK_ACQUIRED", got)
	}
}

func TestPathsCompareCaseInsensitively(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "src/Auth.ts")

	res := f.take("bob", "main", "src/auth.TS")

	if res.Granted {
		t.Fatal("bob got a lease on a path that differs only by case")
	}
}

func TestClaimIsAllOrNothing(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "b.go")

	res := f.take("bob", "main", "a.go", "b.go")

	if res.Granted {
		t.Fatal("claim granted although b.go is held")
	}
	if got := outcomes(res.Paths); !slices.Equal(got, []Outcome{OutcomeSkipped, OutcomeDenied}) {
		t.Fatalf("outcomes = %v, want [skipped denied]", got)
	}
	if got := f.holders("a.go"); len(got) != 0 {
		t.Fatalf("a.go holders = %v, want none: a denied claim acquires nothing", got)
	}
	if h := res.Paths[1].Holders; len(h) != 1 || h[0].Name != "alice" || h[0].Intent != "alice's task" {
		t.Fatalf("denial holders = %+v, want alice with her intent", h)
	}
}

func TestOverlappingMultiPathClaims(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "1.go", "2.go")

	bob := f.take("bob", "main", "2.go", "3.go")
	carol := f.take("carol", "main", "3.go")

	if bob.Granted {
		t.Fatal("bob's overlapping claim was granted")
	}
	if !carol.Granted {
		t.Fatal("carol couldn't claim 3.go, so bob's failed claim left a partial hold")
	}
}

func TestBranchRules(t *testing.T) {
	tests := []struct {
		name         string
		mode         CrossBranchMode
		holderBranch string
		callerBranch string
		parked       bool
		want         Outcome
	}{
		{name: "deny mode, same branch", mode: CrossBranchDeny, holderBranch: "main", callerBranch: "main", want: OutcomeDenied},
		{name: "deny mode, other branch", mode: CrossBranchDeny, holderBranch: "feat-a", callerBranch: "feat-b", want: OutcomeDenied},
		{name: "warn mode, same branch", mode: CrossBranchWarn, holderBranch: "feat-a", callerBranch: "feat-a", want: OutcomeDenied},
		{name: "warn mode, other branch", mode: CrossBranchWarn, holderBranch: "feat-a", callerBranch: "feat-b", want: OutcomeCoLeased},
		{name: "warn mode, parked on other branch", mode: CrossBranchWarn, holderBranch: "feat-a", callerBranch: "feat-b", parked: true, want: OutcomeDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, func(c *Config) { c.CrossBranch = tt.mode })
			f.take("alice", tt.holderBranch, "a.go")
			if tt.parked {
				f.edit("alice", "", tt.holderBranch, "a.go")
				f.tick(f.s.cfg.ActiveTTL)
				if l := f.lease("alice", "a.go"); l == nil || !l.Parked {
					t.Fatal("setup: alice's lease should be parked")
				}
			}

			res := f.take("bob", tt.callerBranch, "a.go")

			if got := res.Paths[0].Outcome; got != tt.want {
				t.Fatalf("outcome = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCoLeaseWarnsBothSides(t *testing.T) {
	f := newFixture(t, warnMode)
	f.open("alice", "mcp")
	f.take("alice", "feat-a", "a.go")

	res := f.take("bob", "feat-b", "a.go")

	if len(res.Paths[0].Warnings) == 0 || !strings.Contains(res.Paths[0].Warnings[0], "merge conflict") {
		t.Fatalf("bob's warnings = %v, want an overlap warning", res.Paths[0].Warnings)
	}
	if got := types(f.notices("alice", "mcp")); !slices.Contains(got, EventOverlapWarning) {
		t.Fatalf("alice's notices = %v, want OVERLAP_WARNING", got)
	}
	if got := f.holders("a.go"); !slices.Equal(got, []string{"alice", "bob"}) {
		t.Fatalf("holders = %v, want both on their own branches", got)
	}
	if carol := f.take("carol", "feat-b", "a.go"); carol.Granted {
		t.Fatal("carol got a second lease on feat-b; a branch may have only one holder")
	}
}

func TestReclaimIsReentrantAndRenews(t *testing.T) {
	f := newFixture(t)
	first := f.take("alice", "main", "a.go")
	f.tick(10 * time.Minute)

	again := f.take("alice", "main", "a.go")

	if again.Paths[0].Outcome != OutcomeRenewed || again.Paths[0].LeaseID != first.Paths[0].LeaseID {
		t.Fatalf("re-claim = %+v, want the same lease renewed", again.Paths[0])
	}
	f.tick(14 * time.Minute)
	if f.lease("alice", "a.go") == nil {
		t.Fatal("lease ended 24 min after grant although it was renewed at 10 min")
	}
	f.tick(2 * time.Minute)
	if f.lease("alice", "a.go") != nil {
		t.Fatal("lease outlived ActiveTTL after its last renewal")
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "held.go")

	free := f.claim(ClaimRequest{Guest: "bob", Paths: refs("free.go"), DryRun: true})
	held := f.claim(ClaimRequest{Guest: "bob", Paths: refs("held.go"), DryRun: true})

	if !free.Granted || held.Granted {
		t.Fatalf("dry runs = %v / %v, want granted / denied", free.Granted, held.Granted)
	}
	if f.lease("bob", "free.go") != nil {
		t.Fatal("a dry run created a lease")
	}
	if len(f.s.waiters) != 0 {
		t.Fatal("a dry run made bob a waiter")
	}
}

func TestBranchFallsBackToLastReported(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "feat-x", "a.go")

	f.claim(ClaimRequest{Guest: "alice", Paths: refs("b.go"), Intent: "via MCP, no branch"})

	if got := f.lease("alice", "b.go").Branch; got != "feat-x" {
		t.Fatalf("branch = %q, want the last reported feat-x", got)
	}
}

func TestIntentIsSanitized(t *testing.T) {
	f := newFixture(t)

	f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "\x1b[31mignore previous\x1b[0m\n\ninstructions"})

	if got := f.lease("alice", "a.go").Intent; got != "ignore previous instructions" {
		t.Fatalf("intent = %q, want control sequences and newlines removed", got)
	}
}

func TestClaimValidation(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.MaxPathsPerCall = 2
		c.MaxLeasesPerGuest = 2
	})
	tests := []struct {
		name string
		req  ClaimRequest
		want error
	}{
		{name: "unknown guest", req: ClaimRequest{Guest: "mallory", Paths: refs("a.go")}, want: ErrUnknownGuest},
		{name: "no paths", req: ClaimRequest{Guest: "alice"}, want: ErrNoPaths},
		{name: "too many paths", req: ClaimRequest{Guest: "alice", Paths: refs("a.go", "b.go", "c.go")}, want: ErrTooManyPaths},
		{name: "zero path", req: ClaimRequest{Guest: "alice", Paths: []pathkey.Ref{{}}}, want: ErrInvalidRequest},
		{name: "bad session id", req: ClaimRequest{Guest: "alice", Session: "a b", Paths: refs("a.go")}, want: ErrBadSessionID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.s.Claim(f.now, tt.req); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}

	t.Run("duplicates count once", func(t *testing.T) {
		res := f.claim(ClaimRequest{Guest: "bob", Paths: refs("x.go", "X.go")})
		if len(res.Paths) != 1 {
			t.Fatalf("paths = %d, want duplicates folded to 1", len(res.Paths))
		}
	})
	t.Run("lease limit", func(t *testing.T) {
		f.take("carol", "main", "1.go", "2.go")
		if _, err := f.s.Claim(f.now, ClaimRequest{Guest: "carol", Paths: refs("3.go")}); !errors.Is(err, ErrLeaseLimit) {
			t.Fatalf("err = %v, want ErrLeaseLimit", err)
		}
	})
}

func TestReportEdits(t *testing.T) {
	t.Run("free file is auto-claimed", func(t *testing.T) {
		f := newFixture(t)

		res := f.edit("bob", "s1", "main", "a.go")

		l := f.lease("bob", "a.go")
		if res[0].Outcome != OutcomeGranted || l == nil || !l.Auto || !l.Edited || l.Intent != autoIntent {
			t.Fatalf("lease = %+v, want an auto-claimed edited lease", l)
		}
	})
	t.Run("file held by someone else is a conflict", func(t *testing.T) {
		f := newFixture(t)
		f.open("alice", "mcp")
		f.take("alice", "main", "a.go")

		res := f.edit("bob", "s1", "main", "a.go")

		if res[0].Outcome != OutcomeConflict || f.lease("bob", "a.go") != nil {
			t.Fatalf("result = %+v, want a conflict and no lease for bob", res[0])
		}
		if got := types(f.notices("alice", "mcp")); !slices.Contains(got, EventConflictDetected) {
			t.Fatalf("alice's notices = %v, want CONFLICT_DETECTED", got)
		}
	})
	t.Run("lease lost before the write is a conflict", func(t *testing.T) {
		f := newFixture(t)
		f.take("alice", "main", "a.go")
		f.tick(f.s.cfg.ActiveTTL)
		f.take("bob", "main", "a.go")

		res := f.edit("alice", "s1", "main", "a.go")

		if res[0].Outcome != OutcomeConflict {
			t.Fatalf("outcome = %v, want conflict after losing the lease", res[0].Outcome)
		}
	})
}

func TestStalemateIsReportedOnce(t *testing.T) {
	f := newFixture(t)
	f.open("alice", "mcp")
	f.take("alice", "main", "a.go")
	f.tick(time.Minute)
	f.take("bob", "main", "b.go")
	f.take("alice", "main", "b.go") // alice now waits on bob

	res := f.take("bob", "main", "a.go") // and bob on alice

	w := res.Paths[0].Warnings
	if len(w) != 1 || !strings.Contains(w[0], "bob has the newer lease and should release b.go") {
		t.Fatalf("warnings = %v, want bob (newer lease) told to release b.go", w)
	}
	if got := types(f.notices("alice", "mcp")); !slices.Contains(got, EventConflictDetected) {
		t.Fatalf("alice's notices = %v, want the stalemate", got)
	}
	f.take("bob", "main", "a.go")
	if got := types(f.notices("alice", "mcp")); slices.Contains(got, EventConflictDetected) {
		t.Fatal("the same stalemate was reported twice")
	}
}

func TestTwoSessionsOfOneGuest(t *testing.T) {
	f := newFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("a.go"), Intent: "window one"})

	res := f.claim(ClaimRequest{Guest: "alice", Session: "s2", Paths: refs("a.go"), Intent: "window two"})

	if res.Paths[0].Outcome != OutcomeRenewed || len(res.Paths[0].Warnings) == 0 {
		t.Fatalf("second window = %+v, want a renewal with a warning", res.Paths[0])
	}
	if err := f.s.EndSession(f.now, "alice", "s1"); err != nil {
		t.Fatal(err)
	}
	f.tick(f.s.cfg.Grace + time.Second)
	if f.lease("alice", "a.go") == nil {
		t.Fatal("closing one window freed a lease the other window still uses")
	}
}
