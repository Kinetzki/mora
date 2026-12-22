package state

import (
	"slices"
	"strings"
	"testing"

	"mora/internal/pathkey"
)

func TestNobodyIsEverDeniedASharedFile(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "go.sum", "a.go")
	res := f.take("bob", "main", "go.sum", "b.go")
	if !res.Granted || !slices.Equal(outcomes(res.Paths), []Outcome{OutcomeShared, OutcomeGranted}) {
		t.Fatalf("bob adding a dependency = %+v", res)
	}
	if got := f.holders("go.sum"); len(got) != 0 {
		t.Fatalf("go.sum is held by %v", got)
	}
	res = f.take("carol", "main", "a.go", "go.sum", "c.go")
	if res.Granted || !slices.Equal(outcomes(res.Paths), []Outcome{OutcomeDenied, OutcomeShared, OutcomeSkipped}) {
		t.Fatalf("a denied claim that names a shared file = %+v", outcomes(res.Paths))
	}
}

func TestTeammatesHearOfASharedFilesChangeOnce(t *testing.T) {
	f := newFixture(t)
	f.open("bob", "s")
	heard := func() int {
		n := 0
		for _, e := range f.notices("bob", "s") {
			if e.Type == EventChangeRecorded && strings.Contains(e.Message, "changed go.sum, a shared file") {
				n++
			}
		}
		return n
	}
	if got := f.edit("alice", "", "main", "go.sum"); got[0].Outcome != OutcomeShared {
		t.Fatalf("edit = %+v", got[0])
	}
	f.edit("alice", "", "main", "go.sum")
	if n := heard(); n != 1 {
		t.Fatalf("two edits to one uncommitted change were announced %d times", n)
	}

	bobs := f.edit("bob", "", "main", "go.sum")[0]
	if bobs.Outcome != OutcomeShared || len(bobs.Warnings) != 1 || !strings.Contains(bobs.Warnings[0], "alice has uncommitted changes to go.sum too") {
		t.Fatalf("bob changing it as well = %+v", bobs)
	}

	f.commit("alice", "abc1234", "go.sum")
	rs := f.s.records["go.sum"]
	if len(rs) != 2 || rs[0].Commit != "abc1234" || rs[1].Commit != "" {
		t.Fatalf("alice's commit belongs to her own change record: %+v", rs)
	}
	f.notices("bob", "s")
	f.edit("alice", "", "main", "go.sum")
	if n := heard(); n != 1 {
		t.Fatalf("a new change after the commit was announced %d times", n)
	}
}

func TestRevertingASharedFileEndsItsChange(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "", "main", "go.sum")
	report := func(complete bool) {
		if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Dirty: refs("other.go"), Complete: complete}); err != nil {
			t.Fatal(err)
		}
	}
	report(false)
	if got := f.edit("bob", "", "main", "go.sum")[0]; len(got.Records) != 1 {
		t.Fatalf("an incomplete list isn't proof of a revert: %+v", got)
	}
	report(true)
	if got := f.s.OthersRecords(f.now, pathkey.MustParse("go.sum"), "bob"); len(got) != 0 {
		t.Fatalf("alice's reverted change still counts: %+v", got)
	}
	if got := f.s.OthersRecords(f.now, pathkey.MustParse("go.sum"), "alice"); len(got) != 1 {
		t.Fatalf("alice's revert ended bob's change too: %+v", got)
	}
}

func TestTheTeamsPatternsDecideWhatIsShared(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.Shared = pathkey.MustParsePatterns(append(slices.Clone(DefaultShared), "docs/CHANGELOG.md", "!go.sum")...)
	})
	f.take("alice", "main", "docs/changelog.md", "go.sum")
	if res := f.take("bob", "main", "docs/CHANGELOG.md"); !res.Granted {
		t.Fatalf("docs/CHANGELOG.md = %+v", res)
	}
	if res := f.take("bob", "main", "go.sum"); res.Granted {
		t.Fatal("the team took go.sum out of the shared files, but bob wasn't denied")
	}
}

func TestPlansForASharedFileDoNotOverlap(t *testing.T) {
	f := newFixture(t)
	for _, guest := range []GuestID{"alice", "bob"} {
		overlaps, err := f.s.BroadcastPlan(f.now, guest, refs("go.sum"), "add a dependency")
		if err != nil || len(overlaps) != 0 {
			t.Fatalf("%s's plan: %+v, %v", guest, overlaps, err)
		}
	}
}
