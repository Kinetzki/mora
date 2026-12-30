package state

import (
	"slices"
	"time"

	"mora/internal/pathkey"
)

// A session with a role can wait for work with nobody typing in it: a command
// in its background asks for work (Listen) and ends when there is some, which
// starts the session. What may start it: a message from one of its user's own
// sessions, and, for a role that watches, work those sessions finished. A
// teammate's message never does; it waits until the user is there.

// Finished is a piece of work a session is done with: it gave up its last file,
// finished its turn without giving them up, or something was committed.
type Finished struct {
	By      string   // "alice (claude 1)", or "alice" for the developer
	Files   []string // unless committed, every file its agent let go since it last held none
	Summary string   // what the release said; "" when nothing
	Commit  string   // the abbreviated commit; "" when there is none
	Left    bool     // its turn ended with changes it neither committed nor released
	Age     time.Duration

	at time.Time
}

// listener is how a session with a role waits for work.
type listener struct {
	ticket  uint64     // of the command that waits; 0 when none does
	checked time.Time  // when it last asked
	work    []Finished // finished work this session hasn't been started for, oldest first
}

// ListenState is what a command that waits for work is told.
type ListenState string

const (
	ListenWaiting    ListenState = "waiting"
	ListenWork       ListenState = "work"
	ListenStop       ListenState = "stop"       // the session has no role, so there is nothing to wait for
	ListenSuperseded ListenState = "superseded" // a newer command waits for the same session
)

// ListenResult answers one Listen. The rest is set when State is ListenWork.
type ListenResult struct {
	State    ListenState
	Ticket   uint64 // to send with the next Listen
	Messages []Message
	More     int // unread messages left for the next reply
	Finished []Finished
}

// Listen is one question of the command that waits for work for the guest's
// agent inst. Ticket 0 is a new command, which takes the place of an older one.
// Asking keeps the role alive, as its session clearly is, but no files: a
// session that only waits isn't working on them.
func (s *State) Listen(now time.Time, guest GuestID, inst InstanceID, ticket uint64) (ListenResult, error) {
	s.advance(now)
	g, err := s.guest(guest)
	if err != nil {
		return ListenResult{}, err
	}
	r := s.roles[instanceKey{guest, inst}]
	switch {
	case r == nil:
		return ListenResult{State: ListenStop}, nil
	case ticket == 0:
		s.lastTicket++
		r.ticket = s.lastTicket
	case r.ticket == 0: // its answer was lost on the way, or the role was given anew
		r.ticket = ticket
	case ticket != r.ticket:
		return ListenResult{State: ListenSuperseded}, nil
	}
	r.checked, r.Deadline = now, now.Add(s.cfg.MaxAge)

	res := ListenResult{State: ListenWork, Ticket: r.ticket}
	if s.askedByOwn(guest, inst) {
		res.Messages, res.More = s.TakeOwnMessages(now, guest, inst)
	}
	if n := len(r.work); n > 0 && !now.Before(r.work[n-1].at.Add(s.cfg.StartQuiet)) && !s.startsUsedUp(now, g) {
		res.Finished, r.work = r.work, nil
		for i := range res.Finished {
			res.Finished[i].Age = now.Sub(res.Finished[i].at)
		}
		g.starts = append(g.starts, now)
	}
	if len(res.Messages) == 0 && len(res.Finished) == 0 {
		res.State = ListenWaiting
		return res, nil
	}
	r.ticket, r.checked = 0, time.Time{} // the command ends with this answer
	return res, nil
}

func (s *State) listening(now time.Time, r *Role) bool {
	return r.ticket != 0 && now.Before(r.checked.Add(s.cfg.ListenFor))
}

// startsUsedUp reports whether finished work has started the guest's sessions
// as often as it may for now.
func (s *State) startsUsedUp(now time.Time, g *Guest) bool {
	g.starts = slices.DeleteFunc(g.starts, func(at time.Time) bool { return !now.Before(at.Add(s.cfg.StartWindow)) })
	return len(g.starts) >= s.cfg.StartQuota
}

// letGoOf notes files that k worked on and gave up. Once it holds none, the work
// it did on all of them is finished, as f says.
func (s *State) letGoOf(now time.Time, k instanceKey, files []pathkey.Ref, f Finished) {
	gone := s.released[k]
	for _, p := range files {
		if d := p.Display(); len(gone) < s.cfg.MaxPathsPerCall && !slices.Contains(gone, d) {
			gone = append(gone, d)
		}
	}
	if len(gone) == 0 {
		return
	}
	if s.holds(k) {
		s.released[k] = gone
		return
	}
	delete(s.released, k)
	f.Files = gone
	s.finish(now, k, f)
}

// holds reports whether k holds any file. A parked one doesn't count: nobody
// works on it.
func (s *State) holds(k instanceKey) bool {
	for _, ls := range s.leases {
		if slices.ContainsFunc(ls, func(l *Lease) bool { return l.Owner == k.guest && l.Instance == k.id && !l.Parked }) {
			return true
		}
	}
	return false
}

// finish tells the watching sessions of by's user, except by itself, that a
// piece of work is done. The oldest ones go when a session gets to none of them.
func (s *State) finish(now time.Time, by instanceKey, f Finished) {
	f.By, f.at = s.agentName(by.guest, by.id), now
	for k, r := range s.roles {
		if k.guest != by.guest || k == by || !r.Watch {
			continue
		}
		done := f
		if i := slices.IndexFunc(r.work, func(w Finished) bool { return f.Commit != "" && w.Commit == f.Commit && w.By == f.By }); i >= 0 {
			done.Files = slices.Concat(r.work[i].Files, f.Files) // a commit of more than Config.MaxPathsPerCall files comes in parts
			r.work = slices.Delete(r.work, i, i+1)
		}
		r.work = append(r.work, done)
		if over := len(r.work) - s.cfg.MaxFinished; over > 0 {
			r.work = slices.Delete(r.work, 0, over)
		}
	}
}
