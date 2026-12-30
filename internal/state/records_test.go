package state

import (
	"slices"
	"testing"
	"time"

	"mora/internal/pathkey"
)

func TestCommitDeduplicatesFiles(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")

	f.commit("alice", "abc1234", "a.go", "A.go")

	if recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0); len(recs) != 1 {
		t.Fatalf("records = %+v, want one record for a file listed twice", recs)
	}
}

func TestCommitWithoutLeaseStillRecords(t *testing.T) {
	f := newFixture(t)

	f.commit("bob", "abc1234", "a.go")

	recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)
	if len(recs) != 1 || recs[0].Commit != "abc1234" || recs[0].Summary != "" {
		t.Fatalf("records = %+v, want a bare commit record", recs)
	}
}

func TestCommitCompletesTheRecordOfEverySession(t *testing.T) {
	f := newFixture(t)
	for _, inst := range []InstanceID{window1, window2} {
		f.agentEdit(inst, "s-"+string(inst), "a.go")
		f.agentRelease("alice", inst, "by "+string(inst), "a.go")
		f.tick(time.Minute)
	}
	f.commit("alice", "abc1234", "a.go")
	recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)
	if len(recs) != 2 || recs[0].Commit != "abc1234" || recs[1].Commit != "abc1234" {
		t.Fatalf("records = %+v, want both in the commit", recs)
	}
}

func TestCommitTakesSummaryFromDeclaredIntent(t *testing.T) {
	f := newFixture(t)
	f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("a.go"), Intent: "add refresh tokens", Edit: true})
	f.claim(ClaimRequest{Guest: "alice", Session: "s1", Paths: refs("b.go"), Edit: true}) // auto-claim

	f.commit("alice", "abc1234", "a.go", "b.go")

	a := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)[0]
	b := f.s.Records(f.now, pathkey.MustParse("b.go"), 0)[0]
	if a.Summary != "add refresh tokens" || b.Summary != "" {
		t.Fatalf("summaries = %q, %q; want the declared intent, and nothing for an auto-claim", a.Summary, b.Summary)
	}
}

func TestReleaseCarriesTheDiffstat(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")
	a := pathkey.MustParse("a.go")
	if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Dirty: []pathkey.Ref{a}, Diffstat: map[string]string{a.Key(): "+4 -1"}, Complete: true}); err != nil {
		t.Fatal(err)
	}

	f.release("alice", "", "a.go")

	if recs := f.s.Records(f.now, a, 0); len(recs) != 1 || recs[0].Diffstat != "+4 -1" || recs[0].Summary != "alice's task" {
		t.Fatalf("records = %+v, want the diffstat and the intent as fallback summary", recs)
	}
}

func TestSecondLateReleaseUpdatesTheSameRecord(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.release("alice", "first try", "a.go")

	f.release("alice", "final summary", "a.go")

	recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)
	if len(recs) != 1 || recs[0].Summary != "final summary" {
		t.Fatalf("records = %+v, want one record with the newer summary", recs)
	}
}

func TestRecordsPerPathAreCapped(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxRecordsPerPath = 2 })
	for _, who := range []string{"alice", "bob", "carol"} {
		f.edit(who, "s1", "main", "a.go")
		f.release(who, who+"'s change", "a.go")
		f.tick(time.Minute)
	}

	recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)

	var names []string
	for _, r := range recs {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{"carol", "bob"}) {
		t.Fatalf("records by %v, want the two newest, newest first", names)
	}
}

func TestRecordsLimitAndSessionWide(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.release("alice", "a", "a.go")
	f.tick(time.Minute)
	f.edit("alice", "s1", "main", "b.go")
	f.release("alice", "b", "b.go")

	all := f.s.Records(f.now, pathkey.Ref{}, 0)
	newest := f.s.Records(f.now, pathkey.Ref{}, 1)

	if len(all) != 2 || len(newest) != 1 || newest[0].Summary != "b" {
		t.Fatalf("all = %d, newest = %+v; want 2 and the b.go record", len(all), newest)
	}
}

func TestRecordKeepsTheNameOfAGuestWhoLeft(t *testing.T) {
	f := newFixture(t)
	f.edit("bob", "s1", "main", "a.go")
	f.release("bob", "done", "a.go")

	if err := f.s.RemoveGuest(f.now, "bob", "left"); err != nil {
		t.Fatal(err)
	}

	res := f.take("carol", "main", "a.go")
	if recs := res.Paths[0].Records; len(recs) != 1 || recs[0].Name != "bob" {
		t.Fatalf("records = %+v, want bob's name kept after he left", recs)
	}
}

func TestBoardReturnsCopies(t *testing.T) {
	f := newFixture(t)
	if _, err := f.s.BroadcastPlan(f.now, "alice", refs("a.go", "b.go"), "plan"); err != nil {
		t.Fatal(err)
	}

	b := f.s.Board(f.now, 0)
	b.Plans[0].Files[0] = pathkey.MustParse("tampered.go")

	if got := f.s.Board(f.now, 0).Plans[0].Files[0].Display(); got != "a.go" {
		t.Fatalf("plan file = %q, want state unaffected by edits to the board", got)
	}
}

func TestFeedLimitAndGap(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.EventBuffer = 4 })
	for i := range 6 {
		f.take("alice", "main", string(rune('a'+i))+".go")
	}

	events, gap, err := f.s.Feed(f.now, "bob", 0, 2)

	if err != nil || len(events) != 2 || !gap {
		t.Fatalf("feed = %d events, gap %v, %v; want 2 events and a gap", len(events), gap, err)
	}
	if events[0].Seq >= events[1].Seq {
		t.Fatal("feed events are not oldest first")
	}
}
