package state

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func (f *fixture) wanted(guest, inst string) []string {
	f.t.Helper()
	var out []string
	for _, w := range f.s.TakeWanted(f.now, GuestID(guest), InstanceID(inst)) {
		out = append(out, w.Path.Display()+" "+w.By+": "+w.Why)
	}
	return out
}

func TestTheHolderHearsWhoWaitsAndWhyOnce(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "api.ts", "db.ts")
	f.claim(ClaimRequest{Guest: "bob", Branch: "main", Paths: refs("api.ts"), Intent: "pagination"})
	if got, want := f.wanted("alice", ""), []string{"api.ts bob: pagination"}; !slices.Equal(got, want) {
		t.Fatalf("alice hears %q, want %q", got, want)
	}
	f.claim(ClaimRequest{Guest: "bob", Branch: "main", Paths: refs("api.ts"), Intent: "pagination, retried"})
	if got := f.wanted("alice", ""); got != nil {
		t.Fatalf("a retry was announced again: %q", got)
	}
	if got := f.wanted("bob", ""); got != nil {
		t.Fatalf("bob holds nothing, but hears %q", got)
	}

	for range 2 {
		f.pass(f.s.cfg.WaiterTTL/2, "", "")
		f.take("alice", "main", "api.ts")
	}
	f.claim(ClaimRequest{Guest: "bob", Branch: "main", Paths: refs("api.ts"), Intent: "pagination again"})
	if got := f.wanted("alice", ""); len(got) != 1 {
		t.Fatalf("bob's new wait, after the first lapsed, gave %q", got)
	}
}

func TestAWaitWithoutAnIntentGivesTheTask(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "api.ts")
	if _, err := f.s.StartTask(f.now, "bob", "", "filter bar"); err != nil {
		t.Fatal(err)
	}
	f.claim(ClaimRequest{Guest: "bob", Branch: "main", Paths: refs("api.ts"), Edit: true}) // as the edit hook does
	if got, want := f.wanted("alice", ""), []string{"api.ts bob: filter bar"}; !slices.Equal(got, want) {
		t.Fatalf("alice hears %q, want %q", got, want)
	}
}

func TestAReleasedFileIsNoLongerAskedFor(t *testing.T) {
	f := newFixture(t)
	f.open("alice", "s")
	f.take("alice", "main", "api.ts")
	f.take("bob", "main", "api.ts")
	f.release("alice", "done", "api.ts")
	if got := f.wanted("alice", ""); got != nil {
		t.Fatalf("alice let the file go and is still asked for it: %q", got)
	}
	if got := types(f.notices("alice", "s")); slices.Contains(got, EventFileWanted) {
		t.Fatalf("notices = %v; the request belongs in TakeWanted, which knows alice released the file", got)
	}
}

func TestOnlyTheAgentThatHoldsTheFileIsAskedForIt(t *testing.T) {
	f := newFixture(t)
	const w1, w2 = "claude:1:1", "claude:2:2"
	for sid, inst := range map[SessionID]InstanceID{"s1": w1, "s2": w2} {
		if err := f.s.StartSession(f.now, "alice", sid, inst, "claude", "main"); err != nil {
			t.Fatal(err)
		}
	}
	f.claim(ClaimRequest{Guest: "alice", Instance: w1, Branch: "main", Paths: refs("api.ts")})
	f.take("bob", "main", "api.ts")
	for _, other := range []string{w2, ""} {
		if got := f.wanted("alice", other); got != nil {
			t.Fatalf("agent %q was asked for the first window's file: %q", other, got)
		}
	}
	if got := f.wanted("alice", w1); len(got) != 1 {
		t.Fatalf("the window that holds it hears %q", got)
	}
}

func TestWaitingKeepsAPlaceInLineAndClaimsNothing(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "api.ts")
	wait := ClaimRequest{Guest: "bob", Branch: "main", Paths: refs("api.ts", "free.ts"), DryRun: true, Wait: true}
	f.claim(ClaimRequest{Guest: "bob", Branch: "main", Paths: refs("api.ts"), DryRun: true})
	if got := f.wanted("alice", ""); got != nil {
		t.Fatalf("a check alone counted as waiting: %q", got)
	}
	for range 4 { // well past WaiterTTL in all
		f.take("alice", "main", "api.ts")
		if res := f.claim(wait); res.Granted {
			t.Fatalf("wait = %+v", res)
		}
		f.tick(f.s.cfg.WaiterTTL - time.Minute)
	}
	if got := f.holders("free.ts"); len(got) != 0 {
		t.Fatalf("waiting claimed free.ts for %v", got)
	}
	f.open("bob", "s")
	f.release("alice", "done", "api.ts")
	if got := types(f.notices("bob", "s")); !slices.Contains(got, EventFileAvailable) {
		t.Fatalf("bob kept waiting but wasn't told the file is free: %v", got)
	}
	if res := f.claim(wait); !res.Granted {
		t.Fatalf("wait after the release = %+v", res)
	}
}

func TestAStalemateTellsTheRightAgentToYield(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")
	f.tick(time.Minute)
	f.take("bob", "main", "b.go")
	wait := func(guest, path string) PathResult {
		return f.claim(ClaimRequest{Guest: GuestID(guest), Branch: "main", Paths: refs(path), DryRun: true, Wait: true}).Paths[0]
	}
	if pr := wait("bob", "a.go"); pr.Yield || len(pr.Warnings) != 0 {
		t.Fatalf("nobody waits for bob yet: %+v", pr)
	}
	if pr := wait("alice", "b.go"); pr.Yield || len(pr.Warnings) != 1 {
		t.Fatalf("alice has the older lease, so she may go on waiting: %+v", pr)
	}
	if pr := wait("bob", "a.go"); !pr.Yield || !strings.Contains(pr.Warnings[0], "should release b.go") {
		t.Fatalf("bob has the newer lease and has to hear that waiting won't help: %+v", pr)
	}
}
