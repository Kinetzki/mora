package state

import (
	"slices"
	"testing"
	"time"

	"mora/internal/pathkey"
)

var t0 = time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)

// fixture is a session with three guests (alice is the host) and a clock
// that only moves when a test calls tick.
type fixture struct {
	t   *testing.T
	s   *State
	now time.Time
}

func newFixture(t *testing.T, tweaks ...func(*Config)) *fixture {
	t.Helper()
	cfg := DefaultConfig()
	for _, tweak := range tweaks {
		tweak(&cfg)
	}
	f := &fixture{t: t, s: New(cfg), now: t0}
	f.join("alice", true)
	f.join("bob", false)
	f.join("carol", false)
	return f
}

func warnMode(c *Config) { c.CrossBranch = CrossBranchWarn }

func (f *fixture) join(name string, admin bool) {
	f.t.Helper()
	if _, err := f.s.AddGuest(f.now, GuestID(name), name, admin); err != nil {
		f.t.Fatalf("AddGuest(%s): %v", name, err)
	}
}

func (f *fixture) tick(d time.Duration) { f.now = f.now.Add(d) }

func refs(paths ...string) []pathkey.Ref {
	out := make([]pathkey.Ref, len(paths))
	for i, p := range paths {
		out[i] = pathkey.MustParse(p)
	}
	return out
}

func (f *fixture) claim(req ClaimRequest) ClaimResult {
	f.t.Helper()
	res, err := f.s.Claim(f.now, req)
	if err != nil {
		f.t.Fatalf("Claim(%+v): %v", req, err)
	}
	return res
}

// take is an MCP-style claim with an intent on the given branch.
func (f *fixture) take(guest, branch string, paths ...string) ClaimResult {
	f.t.Helper()
	return f.claim(ClaimRequest{Guest: GuestID(guest), Branch: branch, Intent: guest + "'s task", Paths: refs(paths...)})
}

func (f *fixture) edit(guest, session, branch string, paths ...string) []PathResult {
	f.t.Helper()
	res, err := f.s.ReportEdits(f.now, EditReport{Guest: GuestID(guest), Session: SessionID(session), Branch: branch, Paths: refs(paths...)})
	if err != nil {
		f.t.Fatalf("ReportEdits: %v", err)
	}
	return res
}

func (f *fixture) release(guest, summary string, paths ...string) ReleaseResult {
	f.t.Helper()
	res, err := f.s.Release(f.now, ReleaseRequest{Guest: GuestID(guest), Summary: summary, Paths: refs(paths...)})
	if err != nil {
		f.t.Fatalf("Release: %v", err)
	}
	return res
}

func (f *fixture) commit(guest, sha string, paths ...string) []pathkey.Ref {
	f.t.Helper()
	files := make([]CommitFile, len(paths))
	for i, p := range paths {
		files[i] = CommitFile{Path: pathkey.MustParse(p), Blob: "b10b"}
	}
	released, err := f.s.Commit(f.now, CommitRequest{Guest: GuestID(guest), Sha: sha, Branch: "main", Files: files})
	if err != nil {
		f.t.Fatalf("Commit: %v", err)
	}
	return released
}

// parked leaves the files as uncommitted work of guest that nobody is on.
func (f *fixture) parked(guest string, paths ...string) {
	f.t.Helper()
	f.edit(guest, "gone", "main", paths...)
	f.goneQuiet(guest, "gone", paths...)
}

// goneQuiet ends a session that changed the files, and waits until they are parked.
func (f *fixture) goneQuiet(guest, session string, paths ...string) {
	f.t.Helper()
	if err := f.s.EndSession(f.now, GuestID(guest), SessionID(session)); err != nil {
		f.t.Fatal(err)
	}
	f.tick(f.s.cfg.Grace)
	for _, p := range paths {
		if l := f.lease(guest, p); l == nil || !l.Parked {
			f.t.Fatalf("%s = %+v, want it parked", p, l)
		}
	}
}

// holders lists the names of everyone holding path, sorted.
func (f *fixture) holders(path string) []string {
	f.s.Advance(f.now)
	var out []string
	for _, l := range f.s.leases[pathkey.MustParse(path).Key()] {
		out = append(out, f.s.name(l.Owner))
	}
	slices.Sort(out)
	return out
}

func (f *fixture) lease(guest, path string) *Lease {
	f.s.Advance(f.now)
	return f.s.ownLease(pathkey.MustParse(path).Key(), GuestID(guest))
}

// open starts a notice channel so later events are delivered to it.
func (f *fixture) open(guest, channel string) {
	f.t.Helper()
	f.notices(guest, channel)
}

func (f *fixture) notices(guest, channel string) []Event {
	f.t.Helper()
	b, err := f.s.Notices(f.now, NoticeQuery{Guest: GuestID(guest), Channel: channel})
	if err != nil {
		f.t.Fatalf("Notices: %v", err)
	}
	return b.Events
}

func types(events []Event) []EventType {
	out := make([]EventType, len(events))
	for i, e := range events {
		out[i] = e.Type
	}
	return out
}

func outcomes(paths []PathResult) []Outcome {
	out := make([]Outcome, len(paths))
	for i, p := range paths {
		out[i] = p.Outcome
	}
	return out
}
