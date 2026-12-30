package state

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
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
	simTrees     = []pathkey.Ref{{}, pathkey.MustParse(".claude/worktrees/feat")}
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
func (r *opReader) tree() pathkey.Ref    { return simTrees[r.pick(len(simTrees))] }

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
	cfg.MaxInbox = 4
	cfg.MaxInboxPerSender = 2
	cfg.MessagesPerReply = 2
	if mode&4 != 0 {
		cfg.MaxReplyLen = 12 // "message 7" fits, two of them don't
	}
	cfg.MaxFinished = 3
	cfg.StartQuota = 2
	cfg.MaxLaneQueue = 3
	return cfg
}

// allowedErrors are the errors a well-formed but arbitrary operation may get.
var allowedErrors = []error{ErrLeaseLimit, ErrNotAdmin, ErrUnknownGuest, ErrNotFound, ErrNoRecipient, ErrMessageLimit, ErrRoleLocked, ErrNotYourRole}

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
	unread := map[string]instanceKey{} // who sent each message nobody has read yet, by the person it went to and its text
	read := func(step int, k instanceKey, msgs []Message) {
		t.Helper()
		if len(msgs) > s.cfg.MessagesPerReply {
			t.Fatalf("step %d: %v got %d messages at once", step, k, len(msgs))
		}
		for _, m := range msgs {
			key := string(k.guest) + " " + m.Text
			from, sent := unread[key]
			if !sent || m.For != "" && from == k || m.Own != (from.guest == k.guest) || m.User && m.For != "" {
				t.Fatalf("step %d: %v reads %+v, sent by %+v: read before, not theirs, or their own", step, k, m, from)
			}
			delete(unread, key)
		}
	}
	told := map[instanceKey]map[string]bool{} // the finished work each session was started for, by commit
	tickets := map[instanceKey]uint64{}
	type turnOn struct {
		instanceKey
		lane string
	}
	turns := map[turnOn]uint64{}
	type denial struct {
		instanceKey
		path string
		at   time.Time
	}
	wakers, startedBy := map[instanceKey]uint64{}, map[denial]uint64{}
	for step := 0; !r.done() && step < 400; step++ {
		g := simGuests[r.pick(len(simGuests))]
		op := r.pick(29)
		locked := map[instanceKey]string{}
		for k, role := range s.roles {
			if role.ReadOnly {
				locked[k] = role.Name
			}
		}
		// The hub does this first in every hook and tool call.
		working := func(inst InstanceID, sid SessionID) InstanceID {
			if _, known := s.guests[g]; known {
				if err := s.AgentActive(now, g, inst, sid); err != nil {
					t.Fatalf("step %d: %v", step, err)
				}
			}
			return inst
		}
		// What one work tree reports must leave changes in another one alone.
		elsewhere := func(tree pathkey.Ref) (check func()) {
			changed := map[*Lease]pathkey.Ref{}
			for _, l := range s.leasesOf(g) {
				if l.Edited && l.Tree != tree {
					changed[l] = l.Tree
				}
			}
			return func() {
				for l, in := range changed {
					if s.ownLease(l.Path.Key(), g) != l || !l.Edited || l.Tree != in {
						t.Fatalf("step %d, op %d: %s's change to %s in %q was dropped by what %q reported", step, op, g, l.Path, in, tree)
					}
				}
			}
		}
		var err error
		switch op {
		case 0: // claim_scope
			_, err = s.Claim(now, ClaimRequest{Guest: g, Instance: working(r.instance(), ""), Branch: r.branch(), Tree: r.tree(), Paths: r.paths(false), Intent: "task"})
		case 1: // mora agent claim --for
			_, err = s.Claim(now, ClaimRequest{Guest: g, Branch: r.branch(), Paths: r.paths(false), Intent: "by hand",
				Source: SourceCLI, Hold: time.Duration(r.pick(6)) * 30 * time.Minute})
		case 2: // pre-edit hook
			sid := r.session()
			_, err = s.Claim(now, ClaimRequest{Guest: g, Session: sid, Instance: working(r.instance(), sid), Agent: "claude-code", Branch: r.branch(), Tree: r.tree(), Paths: r.paths(false), Edit: true})
		case 3: // mora check
			_, err = s.Claim(now, ClaimRequest{Guest: g, Branch: r.branch(), Tree: r.tree(), Paths: r.paths(false), DryRun: true, Edit: r.flag(), Wait: r.flag(), Instance: r.instance()})
		case 4: // post-edit
			sid := r.session()
			_, err = s.ReportEdits(now, EditReport{Guest: g, Session: sid, Instance: working(r.instance(), sid), Branch: r.branch(), Tree: r.tree(), Paths: r.paths(false)})
		case 23: // shell-diff, or mora join with files already modified
			rep := FoundReport{Guest: g, Branch: r.branch(), Tree: r.tree(), Paths: r.paths(false), Ran: simTicks[r.pick(len(simTicks))]}
			if r.flag() {
				rep.Session = r.session()
				rep.Instance = working(r.instance(), rep.Session)
			}
			holders := map[string]Lease{}
			for _, p := range rep.Paths {
				if l := s.ownLease(p.Key(), g); l != nil {
					holders[p.Key()] = *l
				}
			}
			var res FoundResult
			res, err = s.ReportFound(now, rep)
			for _, p := range rep.Paths {
				was, had := holders[p.Key()]
				l := s.ownLease(p.Key(), g)
				switch {
				case had && l == nil || had && !was.Parked && l.Instance != was.Instance:
					t.Fatalf("step %d: %s changed hands because it was found changed: %+v, then %+v", step, p, was, l)
				case l != nil && !res.Sure && l.Instance != was.Instance:
					t.Fatalf("step %d: %s was credited to %q, though another agent was at work", step, p, l.Instance)
				}
			}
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
			req := CommitRequest{Guest: g, Instance: r.instance(), Sha: fmt.Sprintf("%07x", step+1), Branch: r.branch(), Tree: r.tree(), Files: files}
			check := elsewhere(req.Tree)
			_, err = s.Commit(now, req)
			check()
		case 7:
			snap := Snapshot{Guest: g, Tree: r.tree(), Dirty: r.paths(true), Complete: r.flag()}
			check := elsewhere(snap.Tree)
			err = s.ReportSnapshot(now, snap)
			check()
		case 8:
			if r.flag() {
				err = s.StartSession(now, g, r.session(), r.instance(), "codex", r.branch())
			} else {
				err = s.EndSession(now, g, r.session())
			}
		case 9:
			d := simTicks[r.pick(len(simTicks))]
			if r.flag() && d <= 15*time.Minute { // the hub runs, else the machine sleeps
				for ; d > 15*time.Second; d -= 15 * time.Second {
					now = now.Add(15 * time.Second)
					s.Advance(now)
				}
			}
			now = now.Add(d)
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
		case 17: // message_session
			req := MessageRequest{Guest: g, Instance: r.instance(), Text: fmt.Sprint("message ", step)}
			if r.flag() {
				req.HolderOf = r.paths(false)[0]
			} else {
				req.To = []string{"alice", "bob", "carol (claude 1)", "alice (claude 2)", "claude 1", "nobody", "tester"}[r.pick(7)]
			}
			var sent []Recipient
			sent, err = s.SendMessage(now, req)
			for _, to := range sent {
				who, _, _ := strings.Cut(to.Name, " ")
				unread[who+" "+req.Text] = instanceKey{g, req.Instance}
			}
			checkInboxCaps(t, s, step, instanceKey{g, req.Instance}, req.Text)
		case 27: // the hub restarts
			s = restarted(t, s, now)
		case 26: // mora tell
			text := fmt.Sprint("told ", step)
			var told []Recipient
			told, err = s.Tell(now, g, []string{"claude 1", "claude 2", "tester", "bob"}[r.pick(4)], text)
			for range told {
				unread[string(g)+" "+text] = instanceKey{guest: g}
			}
		case 18: // any answer an agent reads
			inst, take := r.instance(), s.TakeMessages
			if r.flag() {
				take = s.TakeOwnMessages
			}
			msgs, left := take(now, g, inst)
			if left > 0 && len(msgs) == 0 {
				t.Fatalf("step %d: %s got no message with %d left", step, g, left)
			}
			read(step, instanceKey{g, inst}, msgs)
		case 15: // a conversation starts, maybe one that ran in another process before
			sid, inst := r.session(), r.instance()
			if err = s.ResumeSession(now, g, sid, inst); err == nil {
				s.StartConversation(now, g, inst, sid, []string{"startup", "resume", "clear", "compact"}[r.pick(4)])
				if err = s.StartSession(now, g, sid, inst, "claude", r.branch()); err == nil && r.flag() {
					s.EndWaits(g, inst)
				}
			}
		case 19: // set_role
			inst := r.instance()
			_, err = s.SetRole(now, RoleRequest{Guest: g, Instance: inst, Name: []string{"tester", "reviewer"}[r.pick(2)], ReadOnly: r.next()%4 == 0, Watch: r.flag()})
			if !s.KnownInstance(g, inst) && errors.Is(err, ErrInvalidRequest) {
				err = nil
			}
		case 20: // mora agent role --drop, or mora role drop
			by := r.instance()
			_, err = s.DropRole(now, g, by, []string{"", "claude 1", "claude 2", "bob (claude 1)", "tester"}[r.pick(5)])
			if errors.Is(err, ErrInvalidRequest) { // names no session, or a role several have
				err = nil
			}
			if by == "" && err == nil {
				clear(locked) // the user may lift a read-only mark
			}
		case 21: // mora agent listen
			k := instanceKey{g, r.instance()}
			if r.next()%4 == 0 {
				tickets[k] = 0 // a new command
			}
			var res ListenResult
			if res, err = s.Listen(now, g, k.id, tickets[k]); err != nil {
				break
			}
			tickets[k] = res.Ticket
			read(step, k, res.Messages)
			for _, m := range res.Messages {
				if !m.Own {
					t.Fatalf("step %d: %v was started with a teammate's message %+v", step, k, m)
				}
			}
			for _, f := range res.Finished {
				if told[k] == nil {
					told[k] = map[string]bool{}
				}
				if f.By == s.agentName(k.guest, k.id) || f.Commit != "" && told[k][f.Commit] {
					t.Fatalf("step %d: %v was started for its own work, or twice for the same: %+v", step, k, f)
				}
				told[k][f.Commit] = true
			}
		case 24: // mora turn, or an agent that takes one
			k := turnOn{instanceKey{g, r.instance()}, []string{"rust", "ui"}[r.pick(2)]}
			req := LaneRequest{Guest: g, Instance: k.id, Lane: k.lane, Ticket: turns[k], What: "test", First: r.flag(), Hold: r.next()%4 == 0}
			if r.flag() {
				req.Ticket = 0
			}
			if r.flag() {
				req.Within = []string{"rust", "ui"}[r.pick(2):]
			}
			var res LaneResult
			if res, err = s.TakeLane(now, req); err == nil {
				turns[k] = res.Ticket
			} else if errors.Is(err, ErrInvalidRequest) { // the queue is full
				err = nil
			}
		case 25: // the command ended, or someone ends a turn
			k := turnOn{instanceKey{g, r.instance()}, []string{"rust", "ui"}[r.pick(2)]}
			ticket := turns[k]
			if r.flag() {
				ticket = 0
			}
			_, err = s.LeaveLane(now, g, k.id, k.lane, ticket, &LaneRun{Exit: r.pick(2)})
		case 22: // a turn ends, or the next one starts
			sid, inst := r.session(), r.instance()
			if r.flag() {
				err = s.EndTurn(now, g, inst, sid)
				break
			}
			s.EndWake(g, inst)
			for _, p := range s.TakeLetGo(now, g, sid) {
				if l := s.ownLease(p.Key(), g); l != nil && !l.Parked && l.Instance == s.InstanceOf(g, sid) {
					t.Fatalf("step %d: %s is told that %s was let go, and its agent holds it", step, sid, p)
				}
			}
		case 28: // the command that waits for an idle agent's files
			k := instanceKey{g, r.instance()}
			if r.next()%4 == 0 {
				wakers[k] = 0 // a new command
			}
			deadlines := func() map[*Lease]time.Time {
				out := map[*Lease]time.Time{}
				for _, ls := range s.leases {
					for _, l := range ls {
						out[l] = l.Deadline
					}
				}
				return out
			}
			before := deadlines()
			var res WakeResult
			if res, err = s.Wake(now, g, k.id, wakers[k]); err != nil {
				break
			}
			if !maps.Equal(before, deadlines()) {
				t.Fatalf("step %d: a waiting command of %v kept files", step, k)
			}
			if wakers[k] = res.Ticket; res.State == WakeReady != (len(res.Freed) > 0) || res.State == WakeNone != (res.Ticket == 0) {
				t.Fatalf("step %d: %v was answered %+v", step, k, res)
			}
			me := waiter{g, k.id}
			for _, f := range res.Freed {
				for _, p := range f.Files {
					by := denial{k, p.Key(), s.waiters[p.Key()][me].denied}
					if s.blocked(p.Key(), me) || startedBy[by] != 0 && startedBy[by] != res.Ticket {
						t.Fatalf("step %d: %v was started for %s, which is held or which another command had started it for", step, k, p)
					}
					startedBy[by] = res.Ticket
				}
			}
		}
		// Only its user lifts a read-only mark: by dropping it (20), or by ending
		// its conversation (9, 11, 15).
		for k, name := range locked {
			if role := s.roles[k]; op != 9 && op != 11 && op != 15 && (role == nil || role.Name != name || !role.ReadOnly) {
				t.Fatalf("step %d, op %d, guest %s: the read-only role %q of %v became %+v", step, op, g, name, k, role)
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
			case l.Source == SourceAgent && !l.Parked && s.lastAtWork(l) != nil && l.Deadline.After(now.Add(s.cfg.Grace)):
				return fmt.Sprintf("%s keeps %s for %v after its turn ended", s.who(l), key, l.Deadline.Sub(now))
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
		for w, entry := range ws {
			// One of a guest's agents may wait on a file another of them holds,
			// but never on one it holds itself. It doesn't hold what it left.
			own := s.ownLease(key, w.guest)
			switch {
			case s.guests[w.guest] == nil:
				return fmt.Sprintf("unknown guest %s waits on %s", w.guest, key)
			case s.cfg.CrossBranch == CrossBranchDeny && own != nil && !own.Parked && own.Instance == w.inst:
				return fmt.Sprintf("%s (agent %q) waits on %s, which it holds", w.guest, w.inst, key)
			case s.cfg.CrossBranch == CrossBranchDeny && w.inst == "" && !s.blocked(key, w):
				return fmt.Sprintf("%s waits on %s, and nobody has it", w.guest, key)
			case entry.path.Key() != key:
				return fmt.Sprintf("a wait for %s filed under %s", entry.path, key)
			case entry.denied.IsZero() || entry.denied.After(now) || entry.asked.After(now) || entry.woken.After(now):
				return fmt.Sprintf("%s's wait for %s has impossible times: %+v", w.guest, key, entry)
			case !entry.woken.IsZero() && (w.inst == "" || entry.woken.Before(entry.denied)):
				return fmt.Sprintf("%s (agent %q) was started for %s before it was denied: %+v", w.guest, w.inst, key, entry)
			}
		}
	}
	for k, ticket := range s.wakers {
		switch {
		case s.guests[k.guest] == nil:
			return fmt.Sprintf("a command of unknown guest %s waits for files", k.guest)
		case k.id == "" || s.instances[k] == "":
			return fmt.Sprintf("a command waits for files of %s's unlabelled agent %q", k.guest, k.id)
		case ticket == 0 || ticket > s.lastTicket && ticket != atWork:
			return fmt.Sprintf("a command of %s waits for files with ticket %d, and the last one given was %d", k.guest, ticket, s.lastTicket)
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
	for k, r := range s.roles {
		switch {
		case s.guests[k.guest] == nil:
			return fmt.Sprintf("unknown guest %s has a role", k.guest)
		case k.id == "" || s.instances[k] == "":
			return fmt.Sprintf("a role of %s belongs to no known agent: %q", k.guest, k.id)
		case r.Guest != k.guest || r.Instance != k.id:
			return fmt.Sprintf("role of %s (agent %q) filed under %s (agent %q)", r.Guest, r.Instance, k.guest, k.id)
		case r.Name == "" || len([]rune(r.Name)) > s.cfg.MaxRoleNameLen:
			return fmt.Sprintf("%s has the role %q", k.guest, r.Name)
		case !r.ReadOnly && !r.Deadline.After(now):
			return fmt.Sprintf("expired role of %s survived", k.guest)
		case len(r.work) > s.cfg.MaxFinished || !r.Watch && len(r.work) > 0:
			return fmt.Sprintf("the %s (watching: %v) of %s keeps %d pieces of work", r.Name, r.Watch, k.guest, len(r.work))
		case r.ticket > s.lastTicket:
			return fmt.Sprintf("the %s of %s listens with ticket %d, and the last one given was %d", r.Name, k.guest, r.ticket, s.lastTicket)
		}
	}
	for k, ln := range s.lanes {
		if s.guests[k.guest] == nil {
			return fmt.Sprintf("unknown guest %s takes turns on %s", k.guest, k.name)
		}
		if len(ln.queue) == 0 && ln.last == nil || len(ln.queue) > s.cfg.MaxLaneQueue {
			return fmt.Sprintf("the %s lane of %s is kept with %d in line", k.name, k.guest, len(ln.queue))
		}
		if s.stuckForGood(k.guest) {
			return fmt.Sprintf("the lanes of %s wait for each other", k.guest)
		}
		for i, u := range ln.queue {
			switch {
			case u.begun && i > 0:
				return fmt.Sprintf("%d have their turn on %s at once", i+1, k.name)
			case u.ticket == 0 || u.ticket > s.lastTicket:
				return fmt.Sprintf("ticket %d on %s was never given", u.ticket, k.name)
			case u.by != "" && s.instances[instanceKey{k.guest, u.by}] == "":
				return fmt.Sprintf("unlabelled agent %s is in line for %s", u.by, k.name)
			case (!u.hold || !u.begun) && !now.Before(u.seen.Add(s.cfg.LaneSilence)):
				return fmt.Sprintf("a silent command keeps its place on %s", k.name)
			}
		}
	}
	for k := range s.released {
		if s.guests[k.guest] == nil {
			return fmt.Sprintf("files released by unknown guest %s are kept", k.guest)
		}
	}
	for k, sess := range s.sessions {
		if sess.restedAt.After(now) {
			return fmt.Sprintf("%s's conversation %s finished its turn in the future", k.guest, k.id)
		}
	}
	for id, g := range s.guests {
		if len(g.starts) > s.cfg.StartQuota {
			return fmt.Sprintf("finished work started %s's sessions %d times, over the quota", id, len(g.starts))
		}
	}
	for id, inbox := range s.inbox {
		if s.guests[id] == nil {
			return fmt.Sprintf("unknown guest %s has messages", id)
		}
		if len(inbox) == 0 {
			return fmt.Sprintf("%s has an empty inbox left", id)
		}
		for _, l := range inbox {
			switch {
			case l.text == "" || len([]rune(l.text)) > s.cfg.MaxMessageLen || l.sender == "":
				return fmt.Sprintf("%s has a malformed message %q from %q", id, l.text, l.sender)
			case l.from.guest == id && l.to == "":
				return fmt.Sprintf("%s (agent %q) left a message for themselves", id, l.from.id)
			case l.to != "" && s.instances[instanceKey{id, l.to}] == "":
				return fmt.Sprintf("a message waits for %s's unlabelled agent %s", id, l.to)
			case l.at.After(now):
				return fmt.Sprintf("%s has a message from the future", id)
			}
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

// stuckForGood reports whether some waiting command runs inside a lane that
// whoever it waits for is waiting for in turn.
func (s *State) stuckForGood(guest GuestID) bool {
	for _, k := range s.lanesOf(guest) {
		for _, u := range s.lanes[k].queue {
			if !u.begun && s.stuck(guest, k.name, u.within) {
				return true
			}
		}
	}
	return false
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

// checkInboxCaps looks at the inboxes a message was just left in. It can't be
// an invariant of every state: a conversation that resumes in a new window
// takes its unread messages along to that window's own.
func checkInboxCaps(t *testing.T, s *State, step int, from instanceKey, text string) {
	t.Helper()
	for guest, inbox := range s.inbox {
		for _, l := range inbox {
			if l.text != text {
				continue
			}
			unread, yours := 0, 0
			for _, other := range inbox {
				if other.to == l.to {
					unread++
					if other.from == from {
						yours++
					}
				}
			}
			if unread > s.cfg.MaxInbox || yours > s.cfg.MaxInboxPerSender {
				t.Fatalf("step %d: %s (agent %q) has %d unread messages, %d of them from %v", step, guest, l.to, unread, yours, from)
			}
		}
	}
}
