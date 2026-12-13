package state

import (
	"errors"
	"strings"
	"testing"

	"mora/internal/pathkey"
)

// TestEveryMethodRejectsBadInput checks the validation at the top of each
// exported method; none of these calls may change state.
func TestEveryMethodRejectsBadInput(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.MaxPathsPerCall = 2
		c.MaxLeasesPerGuest = 2
	})
	a := refs("a.go")
	three := refs("a.go", "b.go", "c.go")
	tests := []struct {
		name string
		call func() error
		want error
	}{
		{"ReportEdits unknown guest", func() error { _, err := f.s.ReportEdits(f.now, EditReport{Guest: "mallory", Paths: a}); return err }, ErrUnknownGuest},
		{"ReportEdits bad session", func() error {
			_, err := f.s.ReportEdits(f.now, EditReport{Guest: "alice", Session: "x/y", Paths: a})
			return err
		}, ErrBadSessionID},
		{"ReportEdits no paths", func() error { _, err := f.s.ReportEdits(f.now, EditReport{Guest: "alice"}); return err }, ErrNoPaths},
		{"Release unknown guest", func() error { _, err := f.s.Release(f.now, ReleaseRequest{Guest: "mallory", Paths: a}); return err }, ErrUnknownGuest},
		{"Release no paths", func() error { _, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice"}); return err }, ErrNoPaths},
		{"Release too many", func() error { _, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", Paths: three}); return err }, ErrTooManyPaths},
		{"Commit unknown guest", func() error {
			_, err := f.s.Commit(f.now, CommitRequest{Guest: "mallory", Sha: "abc1234", Files: []CommitFile{{Path: a[0]}}})
			return err
		}, ErrUnknownGuest},
		{"Commit too many files", func() error {
			_, err := f.s.Commit(f.now, CommitRequest{Guest: "alice", Sha: "abc1234", Files: []CommitFile{{Path: a[0]}, {Path: a[0]}, {Path: a[0]}}})
			return err
		}, ErrTooManyPaths},
		{"Commit zero path", func() error {
			_, err := f.s.Commit(f.now, CommitRequest{Guest: "alice", Sha: "abc1234", Files: []CommitFile{{}}})
			return err
		}, ErrInvalidRequest},
		{"MarkPushed unknown guest", func() error { _, err := f.s.MarkPushed(f.now, "mallory", []string{"abc1234"}); return err }, ErrUnknownGuest},
		{"MarkPushed bad sha", func() error { _, err := f.s.MarkPushed(f.now, "alice", []string{"ABC"}); return err }, ErrBadObjectID},
		{"Settle unknown guest", func() error { _, err := f.s.Settle(f.now, "mallory", []uint64{1}); return err }, ErrUnknownGuest},
		{"ReportSnapshot unknown guest", func() error { return f.s.ReportSnapshot(f.now, Snapshot{Guest: "mallory"}) }, ErrUnknownGuest},
		{"ReportSnapshot too many", func() error { return f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Dirty: three}) }, ErrTooManyPaths},
		{"StartSession unknown guest", func() error { return f.s.StartSession(f.now, "mallory", "s1", "", "", "") }, ErrUnknownGuest},
		{"StartSession empty id", func() error { return f.s.StartSession(f.now, "alice", "", "", "", "") }, ErrBadSessionID},
		{"StartSession long id", func() error { return f.s.StartSession(f.now, "alice", SessionID(strings.Repeat("a", 129)), "", "", "") }, ErrBadSessionID},
		{"StartSession bad agent instance", func() error { return f.s.StartSession(f.now, "alice", "s1", "claude 1", "", "") }, ErrInvalidRequest},
		{"Claim bad agent instance", func() error {
			_, err := f.s.Claim(f.now, ClaimRequest{Guest: "alice", Instance: "a/b", Paths: refs("a.go")})
			return err
		}, ErrInvalidRequest},
		{"EndSession unknown guest", func() error { return f.s.EndSession(f.now, "mallory", "s1") }, ErrUnknownGuest},
		{"RemoveGuest unknown", func() error { return f.s.RemoveGuest(f.now, "mallory", "kick") }, ErrUnknownGuest},
		{"Guest unknown", func() error { _, err := f.s.Guest("mallory"); return err }, ErrUnknownGuest},
		{"BroadcastPlan unknown guest", func() error { _, err := f.s.BroadcastPlan(f.now, "mallory", a, "x"); return err }, ErrUnknownGuest},
		{"BroadcastPlan no files", func() error { _, err := f.s.BroadcastPlan(f.now, "alice", nil, "x"); return err }, ErrNoPaths},
		{"Notices unknown guest", func() error { _, err := f.s.Notices(f.now, NoticeQuery{Guest: "mallory"}); return err }, ErrUnknownGuest},
		{"Feed unknown guest", func() error { _, _, err := f.s.Feed(f.now, "mallory", 0, 0); return err }, ErrUnknownGuest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
	if b := f.s.Board(f.now, 0); len(b.Leases) != 0 || len(b.Plans) != 0 || len(b.Records) != 0 {
		t.Fatalf("rejected calls changed state: %+v", b)
	}
}

func TestSessionIDs(t *testing.T) {
	valid := []SessionID{"s1", "3f2a9c1e-77b0-4d4e-9a39-0b1c2d3e4f50", "thr_123", "conv:abc.def"}
	invalid := []SessionID{"", "has space", "a/b", "semi;colon", SessionID(strings.Repeat("x", 129))}
	for _, id := range valid {
		if !validSessionID(id) {
			t.Errorf("validSessionID(%q) = false, want true", id)
		}
	}
	for _, id := range invalid {
		if validSessionID(id) {
			t.Errorf("validSessionID(%q) = true, want false", id)
		}
	}
}

func TestObjectIDs(t *testing.T) {
	valid := []string{"abc1", "9b2c41d", strings.Repeat("a", 40), strings.Repeat("f", 64)}
	invalid := []string{"", "abc", "ABC1234", "xyz1234", strings.Repeat("a", 65), "abc 123"}
	for _, id := range valid {
		if !validObjectID(id) {
			t.Errorf("validObjectID(%q) = false, want true", id)
		}
	}
	for _, id := range invalid {
		if validObjectID(id) {
			t.Errorf("validObjectID(%q) = true, want false", id)
		}
	}
}

func TestAddGuestIsIdempotentForTheSameID(t *testing.T) {
	f := newFixture(t)

	g, err := f.s.AddGuest(f.now, "bob", "someone else", false)

	if err != nil || g.Name != "bob" {
		t.Fatalf("re-adding bob = %+v, %v; want the existing guest back", g, err)
	}
}

func TestReleaseAllWithNothingHeld(t *testing.T) {
	f := newFixture(t)

	res, err := f.s.Release(f.now, ReleaseRequest{Guest: "alice", All: true})

	if err != nil || len(res.Released) != 0 {
		t.Fatalf("release all = %+v, %v; want an empty no-op", res, err)
	}
}

func TestEndingAnUnknownSessionIsANoOp(t *testing.T) {
	f := newFixture(t)

	if err := f.s.EndSession(f.now, "alice", "never-started"); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

func TestStringers(t *testing.T) {
	tests := []struct{ got, want string }{
		{CrossBranchDeny.String(), "deny"},
		{CrossBranchWarn.String(), "warn"},
		{OutcomeGranted.String(), "granted"},
		{OutcomeSkipped.String(), "skipped"},
		{OutcomeConflict.String(), "conflict"},
		{pathkey.MustParse("src/A.go").String(), "src/A.go"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("got %q, want %q", tt.got, tt.want)
		}
	}
	if New(DefaultConfig()).Config().CrossBranch != CrossBranchDeny {
		t.Error("default cross-branch mode should be deny")
	}
}
