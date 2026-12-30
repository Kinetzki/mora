package state

import (
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/pathkey"
)

// Alice's clone has a linked work tree inside it, on a branch of its own.
var feat = pathkey.MustParse(".claude/worktrees/feat")

// editIn is a pre-edit hook in the work tree, or in the clone itself.
func (f *fixture) editIn(tree pathkey.Ref, inst InstanceID, session string, paths ...string) ClaimResult {
	f.t.Helper()
	branch := "main"
	if tree == feat {
		branch = "feat"
	}
	return f.claim(ClaimRequest{Guest: "alice", Session: SessionID(session), Instance: inst, Agent: "claude", Branch: branch, Tree: tree, Paths: refs(paths...), Edit: true})
}

// A commit, or a list of modified files, is about the work tree it comes from.
func TestAnotherWorkTreeSaysNothingAboutAChange(t *testing.T) {
	clone := pathkey.Ref{}
	commit := func(f *fixture, tree pathkey.Ref) {
		f.t.Helper()
		if _, err := f.s.Commit(f.now, CommitRequest{Guest: "alice", Sha: "abc1234", Branch: "x", Tree: tree, Files: []CommitFile{{Path: refs("a.go")[0], Blob: "b10b"}}}); err != nil {
			f.t.Fatal(err)
		}
	}
	undone := func(f *fixture, tree pathkey.Ref) {
		f.t.Helper()
		if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Tree: tree, Complete: true}); err != nil {
			f.t.Fatal(err)
		}
	}
	uncommitted := func(f *fixture, tree pathkey.Ref) bool {
		return slices.ContainsFunc(f.s.OthersRecords(f.now, refs("a.go")[0], "bob"), func(r Record) bool { return r.Tree == tree && r.Commit == "" })
	}
	for name, tt := range map[string]struct {
		changed, other pathkey.Ref
		end            func(*fixture, pathkey.Ref)
	}{
		"changed in a work tree, committed":  {feat, clone, commit},
		"changed in a work tree, undone":     {feat, clone, undone},
		"changed in the clone, committed":    {clone, feat, commit},
		"changed in the clone, undone":       {clone, feat, undone},
		"changed in another tree, committed": {feat, pathkey.MustParse(".claude/worktrees/x"), commit},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.editIn(tt.changed, alice1, "a1", "a.go")
			tt.end(f, tt.other)
			if l := f.lease("alice", "a.go"); l == nil || !l.Edited || l.Tree != tt.changed {
				t.Fatalf("at work on it: %+v, want the change still there", l)
			}
			f.goneQuiet("alice", "a1", "a.go")
			f.restart(0)
			tt.end(f, tt.other)
			if res := f.take("bob", "main", "a.go"); res.Granted {
				t.Fatal("bob gets a file that alice has uncommitted changes in")
			}
			if !uncommitted(f, tt.changed) {
				t.Fatal("bob isn't told that she has an uncommitted change")
			}
			tt.end(f, tt.changed)
			if res := f.take("bob", "main", "a.go"); !res.Granted || uncommitted(f, tt.changed) {
				t.Fatalf("over in its own work tree, and bob gets %+v", res)
			}
		})
	}
}

// The change stays what the file is held for, until its new holder makes one.
func TestTakingAFileThatWasChangedInAnotherWorkTree(t *testing.T) {
	f := newMessageFixture(t)
	f.editIn(feat, alice1, "a1", "a.go", "b.go")
	f.goneQuiet("alice", "a1", "a.go", "b.go")

	res := f.agentClaim(alice2, "the discount field", "a.go")
	want := "a.go has uncommitted changes that alice (claude 1) left in it, in the work tree .claude/worktrees/feat. Your copy doesn't have them, and the two will have to be merged: look at them before you change it"
	if !res.Granted || !slices.Equal(res.Paths[0].Warnings, []string{want}) {
		t.Fatalf("claim = %+v, want the file and %q", res.Paths[0], want)
	}
	if l := f.lease("alice", "a.go"); l.Instance != alice2 || l.Tree != feat || l.Branch != "feat" {
		t.Fatalf("claimed and not changed: %+v, want it still about the change in feat", l)
	}
	f.editIn(pathkey.Ref{}, alice2, "a2", "a.go")
	if l := f.lease("alice", "a.go"); !l.Edited || !l.Tree.IsZero() || l.Branch != "main" {
		t.Fatalf("changed in the clone: %+v", l)
	}

	f.found("", "", 0, "c.go") // changed in the clone, by nobody knows whom
	for path, want := range map[string]string{
		"b.go": "", // the window that left it goes on
		"c.go": "c.go has uncommitted changes that no session has claimed, in the clone's own work tree. Your copy doesn't have them",
	} {
		got := strings.Join(f.editIn(feat, alice1, "a1", path).Paths[0].Warnings, "\n")
		if !strings.HasPrefix(got, want) || (want == "") != (got == "") {
			t.Errorf("%s: warned %q, want %q", path, got, want)
		}
	}
}

func TestAListOfModifiedFilesSaysWhereTheyAre(t *testing.T) {
	f := newMessageFixture(t)
	f.agentClaim(alice1, "the discount field", "a.go")
	if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Tree: feat, Dirty: refs("a.go"), Diffstat: map[string]string{"a.go": "+12 -3"}, Complete: true}); err != nil {
		t.Fatal(err)
	}
	if l := f.lease("alice", "a.go"); !l.Edited || l.Tree != feat || l.Diffstat != "+12 -3" {
		t.Fatalf("modified in feat: %+v", l)
	}
	f.editIn(pathkey.Ref{}, alice1, "a1", "a.go")
	if l := f.lease("alice", "a.go"); !l.Tree.IsZero() || l.Diffstat != "" {
		t.Fatalf("changed in the clone after that: %+v, want nothing in it of the change in feat", l)
	}
}

func TestChangesReportedFromAWorkTree(t *testing.T) {
	report := func(f *fixture, inst InstanceID, session string, paths ...string) FoundResult {
		f.t.Helper()
		res, err := f.s.ReportFound(f.now, FoundReport{Guest: "alice", Session: SessionID(session), Instance: inst, Ran: time.Minute, Branch: "feat", Tree: feat, Paths: refs(paths...)})
		if err != nil {
			f.t.Fatal(err)
		}
		return res
	}
	one := newFixture(t)
	report(one, alice1, "a1", "a.go") // nobody else can have changed it
	if _, err := one.s.ReportEdits(one.now, EditReport{Guest: "alice", Session: "a1", Instance: alice1, Branch: "feat", Tree: feat, Paths: refs("b.go")}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a.go", "b.go"} {
		if l := one.lease("alice", path); l == nil || l.Instance != alice1 || l.Tree != feat {
			t.Errorf("%s: %+v, want it changed by the session in feat", path, l)
		}
	}
	for tree, asks := range map[pathkey.Ref]int{feat: 0, {}: 1} { // the change in the clone is another one
		f := newMessageFixture(t)
		f.editIn(tree, alice1, "a1", "a.go")
		f.agentRelease("alice", alice1, "done", "a.go")
		if res := report(f, alice2, "a2", "a.go"); len(res.Ask) != asks {
			t.Errorf("changed and given up in %q while the command ran: asked about %v, want %d", tree, res.Ask, asks)
		}
	}

	f := newMessageFixture(t)
	f.agentClaim(alice1, "claimed", "a.go")
	f.editIn(pathkey.Ref{}, alice1, "a1", "b.go")
	report(f, alice2, "a2", "a.go", "b.go", "c.go")
	for path, want := range map[string]pathkey.Ref{"a.go": feat, "b.go": {}, "c.go": feat} { // b.go was changed in the clone already
		if l := f.lease("alice", path); l == nil || !l.Edited || l.Tree != want {
			t.Errorf("%s: %+v, want it changed in %q", path, l, want)
		}
	}
	report(f, alice1, "a1", "b.go") // its own holder's command
	if l := f.lease("alice", "b.go"); l.Tree != feat || l.Branch != "feat" {
		t.Errorf("b.go: %+v, want its holder's last change to count", l)
	}
}

func TestTheClonesBranchIsItsOwn(t *testing.T) {
	f := newFixture(t)
	f.editIn(pathkey.Ref{}, "", "a1", "a.go")
	f.editIn(feat, "", "a2", "b.go")
	if g, err := f.s.Guest("alice"); err != nil || g.LastBranch != "main" {
		t.Fatalf("alice is on %q, %v; only a work tree of hers is on feat", g.LastBranch, err)
	}
	if l := f.lease("alice", "b.go"); l.Branch != "feat" {
		t.Fatalf("b.go = %+v, want it on the work tree's branch", l)
	}
}

// Where other branches don't block, who does is a matter of the branch that the
// agent asked for. Started for a file it can't have, it would ask and be started
// for ever.
func TestWaitingInAWorkTree(t *testing.T) {
	f := newMessageFixture(t, warnMode)
	f.claim(ClaimRequest{Guest: "bob", Instance: bob1, Branch: "feat", Intent: "x", Paths: refs("a.go")})
	if res := f.editIn(feat, alice1, "a1", "a.go"); res.Granted {
		t.Fatal("bob holds a.go on that branch")
	}
	f.active(alice2, "a2")
	if err := f.s.StartSession(f.now, "alice", "a2", alice2, "claude", "main"); err != nil {
		t.Fatal(err)
	}
	if got := f.wanted("bob", string(bob1)); len(got) != 1 {
		t.Fatalf("bob is asked for %q", got)
	}
	f.restart(0)
	wake := f.turnEnds("alice", alice1)
	wake.wants("bob still has it on feat", "waiting")
	f.agentRelease("bob", bob1, "done", "a.go")
	wake.wants("bob let it go", "a.go")

	// The clone's own branch can change under who waits there.
	f.claim(ClaimRequest{Guest: "bob", Instance: bob1, Branch: "main", Intent: "x", Paths: refs("b.go")})
	if res := f.agentClaim(alice2, "y", "b.go"); res.Granted {
		t.Fatal("bob holds b.go on main")
	}
	wake = f.turnEnds("alice", alice2)
	wake.wants("both are on main", "waiting")
	if err := f.s.StartSession(f.now, "alice", "a1", alice1, "claude", "next"); err != nil {
		t.Fatal(err)
	}
	wake.wants("the clone is on another branch by now", "b.go")
}

func TestSharedFilesInWorkTrees(t *testing.T) {
	f := newFixture(t)
	announced := func(tree pathkey.Ref) int {
		t.Helper()
		before := f.s.feed.lastSeq()
		if _, err := f.s.ReportEdits(f.now, EditReport{Guest: "alice", Branch: "x", Tree: tree, Paths: refs("go.sum")}); err != nil {
			t.Fatal(err)
		}
		return int(f.s.feed.lastSeq() - before)
	}
	if n := announced(feat); n != 1 {
		t.Fatalf("a change to it was announced %d times", n)
	}
	if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Complete: true}); err != nil {
		t.Fatal(err)
	}
	if n := announced(feat); n != 0 {
		t.Fatal("the clone itself has no change to go.sum, so the one in the work tree was announced again")
	}
	for _, tree := range []pathkey.Ref{{}, pathkey.MustParse("trees/two")} {
		if n := announced(tree); n != 1 {
			t.Fatalf("a change in %q was announced %d times", tree, n)
		}
	}
}

func TestChangedTrees(t *testing.T) {
	f := newMessageFixture(t)
	other := pathkey.MustParse("trees/two")
	f.editIn(pathkey.Ref{}, alice1, "a1", "a.go")
	f.editIn(feat, alice1, "a1", "b.go", "c.go")
	f.editIn(other, alice2, "a2", "d.go")
	f.edit("bob", "b1", "main", "e.go")
	f.agentClaim(alice2, "not changed yet", "f.go")
	if got := f.s.ChangedTrees("alice"); !slices.Equal(got, []pathkey.Ref{{}, feat, other}) {
		t.Fatalf("trees = %v", got)
	}
	if err := f.s.ReportSnapshot(f.now, Snapshot{Guest: "alice", Tree: feat, Complete: true}); err != nil {
		t.Fatal(err)
	}
	if got := f.s.ChangedTrees("alice"); !slices.Equal(got, []pathkey.Ref{{}, other}) {
		t.Fatalf("trees = %v, and feat has no change left", got)
	}
	if got := f.s.ChangedTrees("bob"); !slices.Equal(got, []pathkey.Ref{{}}) {
		t.Fatalf("bob's trees = %v", got)
	}
}
