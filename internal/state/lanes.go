package state

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mora/internal/textsafe"
)

// A lane is something only one of a person's sessions can use at a time and that
// is no file: a build, the full test run, an open editor, a device. Whoever asks
// first gets its turn first. A turn belongs to a command, which calls in while it
// waits and runs, or to an agent that says when it is done (Hold).

type laneKey struct {
	guest GuestID
	name  string // folded, so Rust and rust are one lane
}

type lane struct {
	name  string // as it was first written
	queue []*laneUser
	last  *LaneRun
}

// laneUser has its turn when it is the first in the queue, and waits otherwise.
type laneUser struct {
	ticket uint64
	by     InstanceID // "" for the developer
	what   string
	first  bool
	hold   bool
	within []string // folded names of the lanes its command runs inside
	begun  bool     // it has been told that it is its turn
	since  time.Time
	seen   time.Time // its last sign of life
}

// LaneRequest asks for the turn on a lane, or asks again for a ticket.
type LaneRequest struct {
	Guest    GuestID
	Instance InstanceID // "" for the developer
	Lane     string
	Ticket   uint64   // 0 to get in line; then what the answer gave
	What     string   // the command, or what the turn is for
	First    bool     // before everyone who waits without it
	Hold     bool     // the agent keeps the turn until it says it is done
	Within   []string // lanes whose turn the command has already, because it runs inside theirs
}

// LaneState is where a ticket stands.
type LaneState string

const (
	LaneYours   LaneState = "yours"
	LaneWaiting LaneState = "waiting"
	LaneLost    LaneState = "lost" // its command was silent for too long, or its user ended the turn
)

// LaneResult answers a LaneRequest.
type LaneResult struct {
	State  LaneState
	Ticket uint64   // to ask again with; 0 when the caller has the turn already and needs no other
	Ahead  int      // how many go before it, the one whose turn it is included
	Now    LaneUser // whose turn it is
}

// LaneUser is someone in a lane as its user's sessions see it.
type LaneUser struct {
	Instance string // the agent's label, such as "claude 2"; "" for the developer
	What     string
	Hold     bool
	For      time.Duration // how long it has had its turn, or has waited
}

// LaneRun is how the last command in a lane ended, and what it ran on.
type LaneRun struct {
	Instance    string // the agent's label; "" for the developer
	What        string
	Exit        int
	Took        time.Duration
	Ago         time.Duration
	Head        string   // the abbreviated commit it ran on; "" when unknown
	Uncommitted int      // files with uncommitted changes it ran on as well
	Changed     []string // files that changed while it ran, so it may have seen either version
	Ticket      uint64   // names the run

	at time.Time
}

// LaneInfo is one lane on the board.
type LaneInfo struct {
	Owner   GuestID
	Lane    string
	Now     *LaneUser // nil when it is nobody's turn
	Waiting []LaneUser
	Last    *LaneRun // nil when no command has ended there yet
}

// heldBy reports whether the agent inst took the turn and keeps it (Hold). What
// it runs meanwhile is part of that turn and needs none of its own.
func (ln *lane) heldBy(inst InstanceID) bool {
	return len(ln.queue) > 0 && ln.queue[0].hold && ln.queue[0].begun && ln.queue[0].by == inst
}

// TakeLane puts the caller in line for a lane, or says where its ticket stands.
// Asking again is the sign of life that keeps a command's place.
func (s *State) TakeLane(now time.Time, req LaneRequest) (LaneResult, error) {
	s.advance(now)
	g, err := s.guest(req.Guest)
	if err != nil {
		return LaneResult{}, err
	}
	if !validInstanceID(req.Instance) {
		return LaneResult{}, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	name, err := s.laneName(req.Lane)
	if err != nil {
		return LaneResult{}, err
	}
	k := laneKey{g.ID, foldLane(name)}
	ln := s.lanes[k]
	if req.Ticket != 0 {
		if ln == nil {
			return LaneResult{State: LaneLost}, nil
		}
		i := slices.IndexFunc(ln.queue, func(u *laneUser) bool { return u.ticket == req.Ticket })
		if i > 0 && ln.heldBy(ln.queue[i].by) { // its agent's turn began while it waited behind it
			ln.queue = slices.Delete(ln.queue, i, i+1)
			return LaneResult{State: LaneYours}, nil
		}
		return s.laneTurn(now, k, ln, i), nil
	}

	var within []string
	for _, w := range req.Within[:min(len(req.Within), s.cfg.MaxLanes)] {
		within = append(within, foldLane(w))
	}
	if slices.Contains(within, k.name) {
		return LaneResult{State: LaneYours}, nil
	}
	if ln == nil {
		if n := len(s.lanesOf(g.ID)); n >= s.cfg.MaxLanes {
			return LaneResult{}, fmt.Errorf("%w: there are %d lanes already. Use one of them: %s", ErrInvalidRequest, n, strings.Join(s.laneNames(g.ID), ", "))
		}
		ln = &lane{name: name}
	}
	if !req.Hold && ln.heldBy(req.Instance) {
		return LaneResult{State: LaneYours}, nil
	}
	if i := slices.IndexFunc(ln.queue, func(u *laneUser) bool { return req.Hold && u.hold && u.by == req.Instance }); i >= 0 {
		return s.laneTurn(now, k, ln, i), nil
	}
	if len(ln.queue) >= s.cfg.MaxLaneQueue {
		return LaneResult{}, fmt.Errorf("%w: %d wait for the %s lane already", ErrInvalidRequest, len(ln.queue), ln.name)
	}
	if len(ln.queue) > 0 && s.stuck(g.ID, k.name, within) {
		return LaneResult{}, fmt.Errorf("%w: %s has its turn on %s, and waits itself for a lane this command runs inside", ErrStuck, s.agentName(g.ID, ln.queue[0].by), ln.name)
	}

	s.ensureInstance(g.ID, req.Instance)
	s.lastTicket++
	u := &laneUser{ticket: s.lastTicket, by: req.Instance, what: s.clean(req.What), first: req.First, hold: req.Hold, within: within, since: now}
	at := len(ln.queue)
	if req.First {
		at = 0
		for at < len(ln.queue) && (ln.queue[at].begun || ln.queue[at].first) {
			at++
		}
	}
	ln.queue = slices.Insert(ln.queue, at, u)
	s.lanes[k] = ln
	return s.laneTurn(now, k, ln, at), nil
}

// laneTurn answers for the i-th in the queue, and starts its turn when it is the
// first.
func (s *State) laneTurn(now time.Time, k laneKey, ln *lane, i int) LaneResult {
	if i < 0 {
		return LaneResult{State: LaneLost}
	}
	u := ln.queue[i]
	u.seen = now
	res := LaneResult{State: LaneWaiting, Ticket: u.ticket, Ahead: i}
	if i == 0 {
		res.State = LaneYours
		if !u.begun {
			u.begun, u.since = true, now
		}
	}
	res.Now = s.laneUserInfo(now, k.guest, ln.queue[0])
	return res
}

// LeaveLane ends a turn, or a wait for one. A command names its ticket, and says
// in run how it ended if it ran. With ticket 0 an agent ends the turn it holds,
// and the developer whoever's turn it is. It returns whose it was.
func (s *State) LeaveLane(now time.Time, guest GuestID, inst InstanceID, name string, ticket uint64, run *LaneRun) (LaneUser, error) {
	s.advance(now)
	g, err := s.guest(guest)
	if err != nil {
		return LaneUser{}, err
	}
	if name, err = s.laneName(name); err != nil {
		return LaneUser{}, err
	}
	k := laneKey{g.ID, foldLane(name)}
	ln, i := s.lanes[k], -1
	if ln != nil {
		i = slices.IndexFunc(ln.queue, func(u *laneUser) bool {
			switch {
			case ticket != 0:
				return u.ticket == ticket
			case inst == "":
				return true
			}
			return u.hold && u.by == inst
		})
	}
	if i < 0 {
		return LaneUser{}, fmt.Errorf("%w: %s has no turn on %s", ErrNotFound, s.agentName(g.ID, inst), name)
	}
	u := ln.queue[i]
	was := s.laneUserInfo(now, g.ID, u)
	ln.queue = slices.Delete(ln.queue, i, i+1)
	if run != nil && u.begun && !u.hold {
		s.laneRan(now, g, ln, u, *run)
	}
	s.dropEmptyLane(now, k)
	return was, nil
}

// laneRan keeps how a command ended, and tells the user's other sessions. What
// they learn from it is why most of them would otherwise ask.
func (s *State) laneRan(now time.Time, g *Guest, ln *lane, u *laneUser, run LaneRun) {
	run.Instance, run.What, run.Ticket, run.at = s.instances[instanceKey{g.ID, u.by}], u.what, u.ticket, now
	run.Head, run.Uncommitted = s.clean(run.Head), max(run.Uncommitted, 0)
	run.Changed = slices.Clone(run.Changed[:min(len(run.Changed), s.cfg.MaxPathsPerCall)])
	for i, p := range run.Changed {
		run.Changed[i] = s.clean(p)
	}
	ln.last = &run
	s.emit(now, Event{
		Type:          EventLaneRun,
		Actor:         g.ID,
		ActorInstance: u.by,
		Targets:       []GuestID{g.ID},
		Message:       fmt.Sprintf("%s ran %s in the %s lane: %s", s.agentName(g.ID, u.by), cmp.Or(textsafe.Clean(u.what, 100), "a command"), ln.name, run.Outcome()),
	})
}

// Outcome says how the command ended and what it ran on.
func (r LaneRun) Outcome() string {
	text := "ok"
	if r.Exit != 0 {
		text = fmt.Sprintf("failed with exit code %d", r.Exit)
	}
	if r.Took >= time.Minute {
		text += " after " + shortDur(r.Took)
	}
	if r.Head != "" {
		text += ", on " + r.Head
		if r.Uncommitted > 0 {
			text += fmt.Sprintf(" with %d uncommitted files", r.Uncommitted)
		}
	}
	if n := len(r.Changed); n > 0 {
		const show = 5
		text += ". Changed while it ran, so it may have seen an older version: " + strings.Join(r.Changed[:min(n, show)], ", ")
		if n > show {
			text += fmt.Sprintf(" and %d more", n-show)
		}
	}
	return text
}

// expireLanes ends the turns and waits of those who are gone: a command that fell
// silent, and an agent that finished its own turn or stopped working.
func (s *State) expireLanes(now time.Time) {
	for k, ln := range s.lanes {
		ln.queue = slices.DeleteFunc(ln.queue, func(u *laneUser) bool {
			switch {
			case !u.hold || !u.begun:
				return !now.Before(u.seen.Add(s.cfg.LaneSilence))
			case !now.Before(u.since.Add(s.cfg.MaxAge)):
				return true
			case u.by == "":
				return false
			}
			return !now.Before(s.workedUntil(k.guest, u).Add(s.cfg.Grace))
		})
		s.dropEmptyLane(now, k)
	}
}

// workedUntil is when the agent that holds a turn was last at work, which lies
// ahead for one that is.
func (s *State) workedUntil(guest GuestID, u *laneUser) time.Time {
	var last time.Time
	for k, sess := range s.sessions {
		if k.guest == guest && sess.Instance == u.by {
			if until := s.atWorkUntil(sess); until.After(last) {
				last = until
			}
		}
	}
	if last.IsZero() { // no hook has called in, so only its other calls tell
		return u.seen.Add(s.cfg.ActiveTTL)
	}
	return last
}

func (s *State) dropEmptyLane(now time.Time, k laneKey) {
	ln := s.lanes[k]
	if ln.last != nil && !now.Before(ln.last.at.Add(s.cfg.RecordTTL)) {
		ln.last = nil
	}
	if len(ln.queue) == 0 && ln.last == nil {
		delete(s.lanes, k)
	}
}

// stuck reports whether a command that runs inside the lanes within would wait
// for this one for ever, because whoever has it waits for one of those.
func (s *State) stuck(guest GuestID, name string, within []string) bool {
	seen := map[string]bool{}
	var blocked func(name string) bool
	blocked = func(name string) bool {
		if slices.Contains(within, name) {
			return true
		}
		if seen[name] {
			return false
		}
		seen[name] = true
		for _, k := range s.lanesOf(guest) {
			for _, u := range s.lanes[k].queue {
				if !u.begun && slices.Contains(u.within, name) && blocked(k.name) {
					return true
				}
			}
		}
		return false
	}
	return blocked(name)
}

// laneName checks a lane's name. People and agents type it in a shell, and it
// travels in an environment variable, so it is kept to plain characters.
func (s *State) laneName(name string) (string, error) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	odd := strings.ContainsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" ._-", r)
	})
	if n == 0 || n > s.cfg.MaxRoleNameLen || odd || strings.HasPrefix(name, "-") {
		return "", fmt.Errorf("%w: a lane's name has 1 to %d letters, digits, spaces, dots, dashes or underscores, such as rust or unreal-editor", ErrInvalidRequest, s.cfg.MaxRoleNameLen)
	}
	return name, nil
}

func foldLane(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func (s *State) lanesOf(guest GuestID) []laneKey {
	keys := slices.DeleteFunc(slices.Collect(maps.Keys(s.lanes)), func(k laneKey) bool { return k.guest != guest })
	slices.SortFunc(keys, func(a, b laneKey) int { return strings.Compare(a.name, b.name) })
	return keys
}

func (s *State) laneNames(guest GuestID) []string {
	var out []string
	for _, k := range s.lanesOf(guest) {
		out = append(out, s.lanes[k].name)
	}
	return out
}

// Lanes returns the guest's lanes by name. They are that person's own business:
// they run on their machine, and a command line can say more than it should.
func (s *State) Lanes(now time.Time, guest GuestID) []LaneInfo {
	s.advance(now)
	var out []LaneInfo
	for _, k := range s.lanesOf(guest) {
		ln := s.lanes[k]
		info := LaneInfo{Owner: guest, Lane: ln.name}
		for i, u := range ln.queue {
			if user := s.laneUserInfo(now, guest, u); i == 0 {
				info.Now = &user
			} else {
				info.Waiting = append(info.Waiting, user)
			}
		}
		if ln.last != nil {
			last := *ln.last
			last.Ago = now.Sub(last.at)
			info.Last = &last
		}
		out = append(out, info)
	}
	return out
}

func (s *State) laneUserInfo(now time.Time, guest GuestID, u *laneUser) LaneUser {
	return LaneUser{Instance: s.instances[instanceKey{guest, u.by}], What: u.what, Hold: u.hold, For: now.Sub(u.since)}
}
