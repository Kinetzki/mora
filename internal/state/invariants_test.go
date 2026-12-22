package state

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"testing"
	"time"

	"mora/internal/pathkey"
)

// The simulation drives State with arbitrary operation sequences and checks
// its guarantees after every step. Seeded random runs execute under plain
// `go test`; `go test -fuzz=FuzzStateInvariants ./internal/state` explores further.

var (
	simGuests   = []GuestID{"alice", "bob", "carol"}
	simPaths    = []string{"a.go", "b.go", "c.go", "d.go"}
	simBranches = []string{"main", "feat", ""}
	simSessions = []SessionID{"s1", "s2"}
	// Two running agents per guest, plus "" for calls that act for the developer.
	simInstances = []InstanceID{"claude:1:1", "claude:2:2", ""}
	simTicks     = []time.Duration{30 * time.Second, time.Minute, 3 * time.Minute, 14 * time.Minute, 15 * time.Minute, 2 * time.Hour, 4 * time.Hour}
)

// opReader turns bytes into choices; it reads zeros once the data runs out.
type opReader struct {
	data []byte
	i    int
}

func (r *opReader) next() byte {
	if r.i >= len(r.data) {
		return 0
	}
	b := r.data[r.i]
	r.i++
	return b
}

func (r *opReader) done() bool     { return r.i >= len(r.data) }
func (r *opReader) pick(n int) int { return int(r.next()) % n }
func (r *opReader) flag() bool     { return r.next()&1 == 1 }

func (r *opReader) branch() string       { return simBranches[r.pick(len(simBranches))] }
func (r *opReader) session() SessionID   { return simSessions[r.pick(len(simSessions))] }
func (r *opReader) instance() InstanceID { return simInstances[r.pick(len(simInstances))] }

// paths returns a subset of simPaths; empty only when allowEmpty is set.
func (r *opReader) paths(allowEmpty bool) []pathkey.Ref {
	mask := r.next() % 16
	if mask == 0 && !allowEmpty {
		mask = 1
	}
	var out []pathkey.Ref
	for i, p := range simPaths {
		if mask&(1<<i) != 0 {
			out = append(out, pathkey.MustParse(p))
		}
	}
	return out
}

func simConfig(mode byte) Config {
	cfg := DefaultConfig()
	cfg.CrossBranch = CrossBranchMode(mode % 2)
	cfg.Shared = nil
	if mode&2 != 0 {
		cfg.Shared = pathkey.MustParsePatterns("d.go")
	}
	cfg.MaxLeasesPerGuest = 3
	cfg.EventBuffer = 16
	cfg.EventQuotaPerGuest = 6
	cfg.MaxRecordsPerPath = 2
	return cfg
}

// allowedErrors are the errors a well-formed but arbitrary operation may get.
var allowedErrors = []error{ErrLeaseLimit, ErrNotAdmin, ErrUnknownGuest, ErrUnknownRecord}

func runSimulation(t *testing.T, data []byte) {
	t.Helper()
	r := &opReader{data: data}
	s := New(simConfig(r.next()))
	now := t0
	for _, g := range simGuests {
		if _, err := s.AddGuest(now, g, string(g), g == "alice"); err != nil {
			t.Fatal(err)
		}
	}
	for step := 0; !r.done() && step < 400; step++ {
		g := simGuests[r.pick(len(simGuests))]
		op := r.pick(17)
		var err error
		switch op {
		case 0: // claim_scope or mora claim
			_, err = s.Claim(now, ClaimRequest{Guest: g, Instance: r.instance(), Branch: r.branch(), Paths: r.paths(false), Intent: "task"})
		case 1: // mora agent claim --for
			_, err = s.Claim(now, ClaimRequest{Guest: g, Branch: r.branch(), Paths: r.paths(false), Intent: "by hand",
				Source: SourceCLI, Hold: time.Duration(r.pick(6)) * 30 * time.Minute})
		case 2: // pre-edit hook
			_, err = s.Claim(now, ClaimRequest{Guest: g, Session: r.session(), Instance: r.instance(), Agent: "claude-code", Branch: r.branch(), Paths: r.paths(false), Edit: true})
		case 3: // mora check
			_, err = s.Claim(now, ClaimRequest{Guest: g, Branch: r.branch(), Paths: r.paths(false), DryRun: true, Edit: r.flag(), Wait: r.flag(), Instance: r.instance()})
		case 4: // post-edit or shell-diff
			_, err = s.ReportEdits(now, EditReport{Guest: g, Session: r.session(), Instance: r.instance(), Branch: r.branch(), Paths: r.paths(false)})
		case 5:
			req := ReleaseRequest{Guest: g, Instance: r.instance(), Paths: r.paths(false), All: r.flag(), Force: r.next()%4 == 0}
			if r.flag() {
				req.Summary = "done"
			}
			_, err = s.Release(now, req)
		case 6:
			var files []CommitFile
			for _, p := range r.paths(false) {
				files = append(files, CommitFile{Path: p, Blob: "b10b"})
			}
			_, err = s.Commit(now, CommitRequest{Guest: g, Sha: fmt.Sprintf("%07x", step+1), Branch: r.branch(), Files: files})
		case 7:
			err = s.ReportSnapshot(now, Snapshot{Guest: g, Dirty: r.paths(true), Complete: r.flag()})
		case 8:
			if r.flag() {
				err = s.StartSession(now, g, r.session(), r.instance(), "codex", r.branch())
			} else {
				err = s.EndSession(now, g, r.session())
			}
		case 9:
			now = now.Add(simTicks[r.pick(len(simTicks))])
			s.Advance(now)
		case 10:
			if r.flag() {
				_, err = s.BroadcastPlan(now, g, r.paths(false), "plan")
			} else {
				_, err = s.Notices(now, NoticeQuery{Guest: g, Channel: []string{"mcp", "session:s1"}[r.pick(2)], Limit: r.pick(4)})
			}
		case 11:
			if _, known := s.guests[g]; known {
				err = s.RemoveGuest(now, g, "left")
			} else {
				_, err = s.AddGuest(now, g, string(g), g == "alice")
			}
		case 12:
			if r.flag() {
				_, err = s.Settle(now, g, []uint64{uint64(r.pick(12)), uint64(r.pick(12))})
			} else {
				_, err = s.MarkPushed(now, g, []string{fmt.Sprintf("%07x", r.pick(step+1)+1)})
			}
		case 13: // any hook or tool call from a running agent
			err = s.AgentActive(now, g, r.instance(), r.session())
		case 14: // start_task, or a new conversation dropping the last one
			if r.flag() {
				_, err = s.StartTask(now, g, r.instance(), []string{"api", "ui"}[r.pick(2)])
			} else {
				s.EndTask(now, g, r.instance())
			}
		case 16: // any answer an agent reads
			for _, w := range s.TakeWanted(now, g, r.instance()) {
				if s.ownLease(w.Path.Key(), g) == nil {
					t.Fatalf("step %d: %s was asked for %s, which it doesn't hold", step, g, w.Path)
				}
			}
		case 15: // a conversation starts, maybe one that ran in another process before
			sid, inst := r.session(), r.instance()
			if err = s.ResumeSession(now, g, sid, inst); err == nil {
				err = s.StartSession(now, g, sid, inst, "claude", r.branch())
			}
		}
		if err != nil && !isAllowed(err) {
			t.Fatalf("step %d, op %d, guest %s: unexpected error %v", step, op, g, err)
		}
		if msg := invariantViolation(s, now); msg != "" {
			t.Fatalf("step %d, op %d, guest %s: %s", step, op, g, msg)
		}
	}
}

func isAllowed(err error) bool {
	for _, want := range allowedErrors {
		if errors.Is(err, want) {
			return true
		}
	}
	return false
}

// invariantViolation describes the first broken guarantee, or returns "".
func invariantViolation(s *State, now time.Time) string {
	perGuest := map[GuestID]int{}
	for key, ls := range s.leases {
		if len(ls) == 0 {
			return "empty lease list kept for " + key
		}
		if s.cfg.CrossBranch == CrossBranchDeny && len(ls) > 1 {
			return fmt.Sprintf("%s has %d holders in deny mode", key, len(ls))
		}
		owners := map[GuestID]bool{}
		branches := map[string]bool{}
		for _, l := range ls {
			switch {
			case s.shared(l.Path):
				return fmt.Sprintf("%s holds the shared file %s", l.Owner, key)
			case l.Path.Key() != key:
				return fmt.Sprintf("lease for %s filed under %s", l.Path.Key(), key)
			case s.guests[l.Owner] == nil:
				return fmt.Sprintf("%s held by unknown guest %s", key, l.Owner)
			case owners[l.Owner]:
				return fmt.Sprintf("%s holds %s twice", l.Owner, key)
			case branches[l.Branch]:
				return fmt.Sprintf("%s has two holders on branch %q", key, l.Branch)
			case !l.Deadline.After(now):
				return fmt.Sprintf("expired lease on %s survived (deadline %v, now %v)", key, l.Deadline, now)
			case !l.Parked && l.Deadline.After(l.GrantedAt.Add(s.cfg.MaxAge)):
				return fmt.Sprintf("lease on %s runs past MaxAge", key)
			case l.Parked && !l.Edited:
				return fmt.Sprintf("parked lease on %s has no uncommitted work", key)
			case l.Source == SourceCLI && l.Hold <= 0:
				return fmt.Sprintf("CLI lease on %s has no hold time", key)
			}
			for sid := range l.Sessions {
				if s.sessions[sessionKey{l.Owner, sid}] == nil {
					return fmt.Sprintf("lease on %s points at forgotten session %s", key, sid)
				}
			}
			if l.Instance != "" && s.instances[instanceKey{l.Owner, l.Instance}] == "" {
				return fmt.Sprintf("lease on %s held by unlabelled agent %s", key, l.Instance)
			}
			owners[l.Owner] = true
			branches[l.Branch] = true
			perGuest[l.Owner]++
		}
	}
	for g, n := range perGuest {
		if n > s.cfg.MaxLeasesPerGuest {
			return fmt.Sprintf("%s holds %d leases, over the limit", g, n)
		}
	}
	for key, ws := range s.waiters {
		if len(ws) == 0 {
			return "empty waiter set kept for " + key
		}
		if s.shared(pathkey.MustParse(key)) {
			return "someone waits for the shared file " + key
		}
		for w := range ws {
			if s.guests[w.guest] == nil {
				return fmt.Sprintf("unknown guest %s waits on %s", w.guest, key)
			}
			// One of a guest's agents may wait on a file another of them holds,
			// but never on one it holds itself.
			if own := s.ownLease(key, w.guest); s.cfg.CrossBranch == CrossBranchDeny && own != nil && own.Instance == w.inst {
				return fmt.Sprintf("%s (agent %q) waits on %s, which it holds", w.guest, w.inst, key)
			}
		}
	}
	for key, rs := range s.records {
		if len(rs) > s.cfg.MaxRecordsPerPath {
			return fmt.Sprintf("%s keeps %d records", key, len(rs))
		}
		for i, r := range rs {
			if r.Path.Key() != key || r.Name == "" || (i > 0 && rs[i-1].ID >= r.ID) {
				return fmt.Sprintf("malformed record list for %s", key)
			}
		}
	}
	for k, t := range s.tasks {
		switch {
		case s.guests[k.guest] == nil:
			return fmt.Sprintf("unknown guest %s has a task", k.guest)
		case t.Guest != k.guest || t.Instance != k.id:
			return fmt.Sprintf("task of %s (agent %q) filed under %s (agent %q)", t.Guest, t.Instance, k.guest, k.id)
		case t.Text == "" || len([]rune(t.Text)) > s.cfg.MaxTextLen:
			return fmt.Sprintf("%s has a task of %d characters", k.guest, len([]rune(t.Text)))
		case !t.Deadline.After(now):
			return fmt.Sprintf("expired task of %s survived", k.guest)
		case k.id != "" && s.instances[k] == "":
			return fmt.Sprintf("task of %s belongs to unlabelled agent %s", k.guest, k.id)
		}
	}
	counts := map[GuestID]int{}
	var last uint64
	for e := range s.feed.after(0) {
		if e.Seq <= last {
			return "feed sequence numbers are not increasing"
		}
		last = e.Seq
		if e.Actor != "" {
			counts[e.Actor]++
		}
	}
	if !maps.Equal(counts, s.feed.perActor) {
		return fmt.Sprintf("feed quota counts %v drifted from buffer contents %v", s.feed.perActor, counts)
	}
	for g, n := range counts {
		if n > s.cfg.EventQuotaPerGuest {
			return fmt.Sprintf("%s has %d events, over the quota", g, n)
		}
	}
	return ""
}

func TestStateInvariantsUnderRandomOperations(t *testing.T) {
	for seed := uint64(1); seed <= 300; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*7919))
		data := make([]byte, 700)
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) { runSimulation(t, data) })
	}
}

func FuzzStateInvariants(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 2, 3})
	f.Add([]byte{1, 0, 2, 7, 1, 9, 4, 1, 4, 3, 9, 5, 2, 6, 1})
	f.Add([]byte("claim-edit-park-commit-release"))
	f.Fuzz(func(t *testing.T, data []byte) { runSimulation(t, data) })
}
