package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/pathkey"
)

func TestReleaseRecordsAndNotifiesWaiters(t *testing.T) {
	f := newFixture(t)
	f.open("bob", "mcp")
	f.open("carol", "mcp")
	f.take("alice", "main", "a.go")
	f.take("bob", "main", "a.go") // denied; bob now waits

	res := f.release("alice", "rotated refresh tokens", "a.go")

	if len(res.Released) != 1 {
		t.Fatalf("released = %v, want a.go", res.Released)
	}
	if got := types(f.notices("bob", "mcp")); !slices.Contains(got, EventFileAvailable) {
		t.Fatalf("bob's notices = %v, want FILE_AVAILABLE as a waiter", got)
	}
	if got := types(f.notices("carol", "mcp")); slices.Contains(got, EventFileAvailable) {
		t.Fatal("carol wasn't waiting but got FILE_AVAILABLE")
	}
	claim := f.take("bob", "main", "a.go")
	recs := claim.Paths[0].Records
	if !claim.Granted || len(recs) != 1 || recs[0].Summary != "rotated refresh tokens" || recs[0].Name != "alice" {
		t.Fatalf("bob's claim = %+v, want alice's change record attached", claim.Paths[0])
	}
}

func TestReleaseSaysWhatTeammatesCantGetYet(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "dirty.go")
	f.edit("alice", "s1", "main", "committed.go")
	f.commit("alice", "abc1234", "committed.go")
	f.edit("alice", "s1", "main", "pushed.go")
	f.commit("alice", "def5678", "pushed.go")
	if _, err := f.s.MarkPushed(f.now, "alice", []string{"def5678"}); err != nil {
		t.Fatal(err)
	}
	f.take("alice", "main", "untouched.go")

	res := f.release("alice", "done", "dirty.go", "committed.go", "pushed.go", "untouched.go")

	if len(res.Released) != 4 {
		t.Fatalf("released = %v", res.Released)
	}
	if len(res.Uncommitted) != 1 || res.Uncommitted[0].Display() != "dirty.go" {
		t.Fatalf("uncommitted = %v, want dirty.go", res.Uncommitted)
	}
	if len(res.Unpushed) != 1 || res.Unpushed[0].Display() != "committed.go" {
		t.Fatalf("unpushed = %v, want committed.go", res.Unpushed)
	}
}

func TestReleaseWithoutEditOrSummaryLeavesNoRecord(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")

	f.release("alice", "", "a.go")

	if recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0); len(recs) != 0 {
		t.Fatalf("records = %+v, want none for an untouched file", recs)
	}
}

func TestReleaseIsIdempotent(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")
	f.release("alice", "", "a.go")

	again := f.release("alice", "", "a.go")

	if len(again.Released) != 0 || len(again.Recorded) != 0 {
		t.Fatalf("second release = %+v, want a no-op", again)
	}
}

func TestLateReleaseKeepsNewHoldersLease(t *testing.T) {
	f := newFixture(t)
	f.open("bob", "mcp")
	f.take("alice", "main", "a.go")
	f.tick(f.s.cfg.ActiveTTL)
	f.take("bob", "main", "a.go")

	res := f.release("alice", "fixed the nil check", "a.go")

	if len(res.Released) != 0 || len(res.Recorded) != 1 {
		t.Fatalf("late release = %+v, want only a record", res)
	}
	if got := f.holders("a.go"); !slices.Equal(got, []string{"bob"}) {
		t.Fatalf("holders = %v, want bob's lease untouched", got)
	}
	if got := types(f.notices("bob", "mcp")); !slices.Contains(got, EventChangeRecorded) {
		t.Fatalf("bob's notices = %v, want CHANGE_RECORDED", got)
	}
}

// A prompt shows ten events, so one per file would push everything else out.
func TestFilesThatEndTogetherMakeOneEvent(t *testing.T) {
	files := []string{"a.go", "b.go", "c.go"}
	for name, tt := range map[string]struct {
		end  func(*fixture) error
		want string
	}{
		"release": {func(f *fixture) error {
			_, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Summary: "done", Paths: refs(files...)})
			return err
		}, "alice released a.go, b.go and c.go: done"},
		"commit": {func(f *fixture) error { f.commit("alice", "abc1234", files...); return nil },
			"alice committed abc1234, which frees a.go, b.go and c.go"},
		"revert": {func(f *fixture) error {
			return f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Complete: true})
		}, "alice's uncommitted changes in a.go, b.go and c.go no longer block anyone: they were undone or committed"},
		"unlock": {func(f *fixture) error {
			_, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Force: true, Paths: refs(files...)})
			return err
		}, "host alice force-released a.go, b.go and c.go from alice"},
		"kick": {func(f *fixture) error { return f.s.RemoveGuest(f.now, "alice", "kicked") },
			"alice released a.go, b.go and c.go (kicked)"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.parked("alice", files...)
			f.open("bob", "b")
			if err := tt.end(f); err != nil {
				t.Fatal(err)
			}
			if held := f.s.Board(f.now, 0).Leases; len(held) != 0 {
				t.Fatalf("still held: %+v", held)
			}
			var got []string
			for _, e := range f.notices("bob", "b") {
				if e.Type == EventLockReleased {
					got = append(got, e.Message)
				}
			}
			if !slices.Equal(got, []string{tt.want}) {
				t.Fatalf("bob hears %q, want %q", got, tt.want)
			}
		})
	}
}

// Files of several agents that end in one call are one event for each agent, and
// a commit names the one that made it.
func TestTheOtherWindowHearsOfAnAgentsCommit(t *testing.T) {
	f := newMessageFixture(t)
	hears := func(inst InstanceID) []string {
		t.Helper()
		b, err := f.s.Notices(f.now, NoticeQuery{Guest: "alice", Instance: inst, Channel: string(inst)})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range b.Events {
			out = append(out, e.Message)
		}
		return out
	}
	hears(alice1)
	hears(alice2)

	f.agentCommit("alice", alice1, "abc1234", "a.go")
	if own := hears(alice1); len(own) != 0 {
		t.Fatalf("the window that committed is told of it: %q", own)
	}
	if got := hears(alice2); !slices.Equal(got, []string{"alice (claude 1) committed abc1234 on main (1 file)"}) {
		t.Fatalf("alice's other window hears %q", got)
	}

	f.agentTake("bob", bob1, "a.go", "b.go")
	f.take("bob", "main", "c.go")
	if _, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Instance: alice1, Force: true, Paths: refs("a.go", "b.go", "c.go")}); err != nil {
		t.Fatal(err)
	}
	got := slices.DeleteFunc(hears(alice2), func(msg string) bool { return !strings.Contains(msg, "force-released") })
	if want := []string{"host alice force-released c.go from bob", "host alice force-released a.go and b.go from bob (codex 1)"}; !slices.Equal(got, want) {
		t.Fatalf("alice's other window hears %q, want %q", got, want)
	}
}

func TestForceRelease(t *testing.T) {
	f := newFixture(t)
	f.take("bob", "main", "a.go")

	if _, err := f.s.Release(f.now, ReleaseRequest{Guest: "carol", Paths: refs("a.go"), Force: true}); !errors.Is(err, ErrNotAdmin) {
		t.Fatalf("carol's force-release err = %v, want ErrNotAdmin", err)
	}
	res, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Paths: refs("a.go"), Force: true})
	if err != nil || len(res.Released) != 1 || f.lease("bob", "a.go") != nil {
		t.Fatalf("host force-release = %+v, %v; want bob's lease gone", res, err)
	}
}

func TestReleaseAll(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go", "b.go")

	res, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", All: true})

	if err != nil || len(res.Released) != 2 {
		t.Fatalf("release all = %+v, %v; want 2 released", res, err)
	}
}

func TestCommit(t *testing.T) {
	const sha = "9b2c41d0a1"
	tests := []struct {
		name     string
		setup    func(f *fixture)
		wantHeld bool
	}{
		{
			name:     "agent lease with no session ends",
			setup:    func(f *fixture) { f.take("alice", "main", "a.go"); f.edit("alice", "", "main", "a.go") },
			wantHeld: false,
		},
		{
			name:     "agent lease with a live session stays",
			setup:    func(f *fixture) { f.edit("alice", "s1", "main", "a.go") },
			wantHeld: true,
		},
		{
			name: "CLI lease stays",
			setup: func(f *fixture) {
				f.claim(ClaimRequest{Guest: "alice", Paths: refs("a.go"), Intent: "by hand", Source: SourceCLI, Hold: time.Hour})
			},
			wantHeld: true,
		},
		{
			name: "parked lease ends",
			setup: func(f *fixture) {
				f.edit("alice", "s1", "main", "a.go")
				f.tick(f.s.cfg.ActiveTTL)
			},
			wantHeld: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			tt.setup(f)

			f.commit("alice", sha, "a.go")

			l := f.lease("alice", "a.go")
			if (l != nil) != tt.wantHeld {
				t.Fatalf("held = %v, want %v", l != nil, tt.wantHeld)
			}
			if l != nil && l.Edited {
				t.Fatal("a committed file is no longer uncommitted work")
			}
			recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)
			if len(recs) != 1 || recs[0].Commit != sha || recs[0].Blob != "b10b" {
				t.Fatalf("records = %+v, want one record carrying the commit and blob", recs)
			}
		})
	}
}

func TestCommitThenReleaseKeepsTheCommit(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.commit("alice", "abc1234", "a.go")

	f.release("alice", "token rotation", "a.go")

	recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)
	if len(recs) != 1 || recs[0].Commit != "abc1234" || recs[0].Summary != "token rotation" {
		t.Fatalf("records = %+v, want the commit's record with the summary added", recs)
	}
}

func TestReleaseThenCommitAttachesTheCommit(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.release("alice", "token rotation", "a.go")

	f.commit("alice", "abc1234", "a.go")

	recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)
	if len(recs) != 1 || recs[0].Commit != "abc1234" || recs[0].Summary != "token rotation" {
		t.Fatalf("records = %+v, want the release record updated with the commit", recs)
	}
}

func TestEditsAfterACommitGetANewRecord(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.commit("alice", "abc1234", "a.go")
	f.edit("alice", "s1", "main", "a.go")

	f.release("alice", "more work", "a.go")

	recs := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)
	if len(recs) != 2 || recs[0].Commit != "" || recs[1].Commit != "abc1234" {
		t.Fatalf("records = %+v, want a new uncommitted record on top of the commit's", recs)
	}
}

func TestCommitValidation(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name string
		req  CommitRequest
		want error
	}{
		{name: "bad sha", req: CommitRequest{Guest: "alice", Sha: "not-hex", Files: []CommitFile{{Path: pathkey.MustParse("a.go")}}}, want: ErrBadObjectID},
		{name: "bad blob", req: CommitRequest{Guest: "alice", Sha: "abc1234", Files: []CommitFile{{Path: pathkey.MustParse("a.go"), Blob: "XYZ"}}}, want: ErrBadObjectID},
		{name: "no files", req: CommitRequest{Guest: "alice", Sha: "abc1234"}, want: ErrNoPaths},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.s.Commit(f.now, tt.req); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestMarkPushedAndSettle(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.commit("alice", "abc1234", "a.go")

	n, err := f.s.MarkPushed(f.now, "alice", []string{"abc1234"})
	if err != nil || n != 1 {
		t.Fatalf("MarkPushed = %d, %v; want 1 record", n, err)
	}
	rec := f.s.Records(f.now, pathkey.MustParse("a.go"), 0)[0]
	if !rec.Pushed {
		t.Fatal("record not marked pushed")
	}

	if n, err := f.s.Settle(f.now, "bob", []uint64{rec.ID}); err != nil || n != 1 {
		t.Fatalf("Settle = %d, %v; want 1 record", n, err)
	}
	if res := f.take("bob", "main", "a.go"); len(res.Paths[0].Records) != 0 {
		t.Fatal("a settled record still drives stale-base warnings")
	}
}

// T-STATE-06
func TestSettleTakesManyRecordsInOneCall(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxPathsPerCall = 3 })
	f.edit("alice", "s1", "main", "a.go", "b.go")
	f.release("alice", "done", "a.go", "b.go")
	recs := f.s.Records(f.now, pathkey.Ref{}, 0)
	if len(recs) != 2 {
		t.Fatalf("records = %d, want 2", len(recs))
	}

	if n, err := f.s.Settle(f.now, "bob", nil); err != nil || n != 0 {
		t.Fatalf("Settle(nothing) = %d, %v", n, err)
	}
	if _, err := f.s.Settle(f.now, "bob", []uint64{recs[0].ID, recs[1].ID, 9998, 9999}); !errors.Is(err, ErrTooManyPaths) {
		t.Fatalf("err = %v, want ErrTooManyPaths for more ids than one call may carry", err)
	}
	if left := f.s.OthersRecords(f.now, pathkey.MustParse("a.go"), "bob"); len(left) != 1 {
		t.Fatal("a refused call settled something")
	}
	// A repeated id and one whose record is long gone are both harmless.
	if n, err := f.s.Settle(f.now, "bob", []uint64{recs[0].ID, recs[0].ID, 9999}); err != nil || n != 1 {
		t.Fatalf("Settle = %d, %v; want exactly the one known record", n, err)
	}
	if n, _ := f.s.Settle(f.now, "bob", []uint64{recs[0].ID}); n != 0 {
		t.Fatal("settling twice counted twice")
	}
}

// T-STATE-01
func TestReleaseAllIsNotBoundByThePerCallLimit(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxPathsPerCall, c.MaxLeasesPerGuest = 2, 5 })
	f.take("alice", "main", "a.go", "b.go")
	f.take("alice", "main", "c.go", "d.go")
	f.take("alice", "main", "e.go")

	res, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", All: true})

	if err != nil || len(res.Released) != 5 {
		t.Fatalf("released %d of 5, %v; --all must free every lease up to the lease limit", len(res.Released), err)
	}
	if _, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Paths: refs("a.go", "b.go", "c.go")}); !errors.Is(err, ErrTooManyPaths) {
		t.Fatalf("err = %v; a caller's own list is still capped", err)
	}
}

func TestSnapshot(t *testing.T) {
	t.Run("revert frees a parked lease", func(t *testing.T) {
		f := newFixture(t)
		f.edit("alice", "s1", "main", "a.go")
		f.tick(f.s.cfg.ActiveTTL)

		err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Complete: true})

		if err != nil || f.lease("alice", "a.go") != nil {
			t.Fatalf("err = %v, lease = %+v; want the reverted file freed", err, f.lease("alice", "a.go"))
		}
		if res := f.take("bob", "main", "a.go"); len(res.Paths[0].Records) != 0 {
			t.Fatal("bob is still warned about uncommitted work that was reverted")
		}
	})
	t.Run("incomplete snapshot marks nothing clean", func(t *testing.T) {
		f := newFixture(t)
		f.edit("alice", "s1", "main", "a.go")

		if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Complete: false}); err != nil {
			t.Fatal(err)
		}

		if !f.lease("alice", "a.go").Edited {
			t.Fatal("a truncated snapshot marked a file clean")
		}
	})
	t.Run("more dirty files than leases is fine", func(t *testing.T) {
		f := newFixture(t, func(c *Config) { c.MaxLeasesPerGuest = 1 })
		f.edit("alice", "s1", "main", "a.go")

		err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Dirty: refs("a.go", "b.go", "c.go"), Complete: true})

		if err != nil || !f.lease("alice", "a.go").Edited {
			t.Fatalf("err = %v; a clone may have many modified files it holds no lease on", err)
		}
	})
	t.Run("dirty file gets its diffstat", func(t *testing.T) {
		f := newFixture(t)
		f.take("alice", "main", "a.go")
		a := pathkey.MustParse("a.go")

		err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Dirty: []pathkey.Ref{a}, Diffstat: map[string]string{a.Key(): "+12 -3"}, Complete: true})

		if l := f.lease("alice", "a.go"); err != nil || !l.Edited || l.Diffstat != "+12 -3" {
			t.Fatalf("lease = %+v, %v; want edited with diffstat", l, err)
		}
	})
}

func TestRecordsExpire(t *testing.T) {
	f := newFixture(t)
	f.edit("alice", "s1", "main", "a.go")
	f.release("alice", "done", "a.go")

	f.tick(f.s.cfg.RecordTTL)

	if recs := f.s.Records(f.now, pathkey.Ref{}, 0); len(recs) != 0 {
		t.Fatalf("records = %+v, want none after RecordTTL", recs)
	}
}
