package state

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"mora/internal/textsafe"
)

// AddGuest registers a developer who joined with a valid invite. The hub
// mints ids; display names are unique ignoring case.
func (s *State) AddGuest(now time.Time, id GuestID, name string, admin bool) (Guest, error) {
	s.advance(now)
	if id == "" {
		return Guest{}, fmt.Errorf("%w: empty guest id", ErrInvalidRequest)
	}
	if g, ok := s.guests[id]; ok {
		return *g, nil
	}
	name = textsafe.Clean(name, s.cfg.MaxNameLen)
	if name == "" {
		return Guest{}, ErrBadName
	}
	if s.guestCalled(name) != nil {
		return Guest{}, ErrNameTaken
	}
	if len(s.guests) >= s.cfg.MaxGuests {
		return Guest{}, ErrGuestLimit
	}
	g := &Guest{ID: id, Name: name, Admin: admin, JoinedAt: now}
	s.guests[id] = g
	s.emit(now, Event{Type: EventGuestJoined, Actor: id, Message: name + " joined"})
	return *g, nil
}

// RemoveGuest handles leave and kick: every lease the guest holds ends, with
// a change record for files that had uncommitted changes, and their sessions,
// plan, tasks, roles, waits, unread messages and notice cursors are dropped.
// What they sent stays: it was said, and the reader sees who said it.
func (s *State) RemoveGuest(now time.Time, id GuestID, reason string) error {
	s.advance(now)
	g, err := s.guest(id)
	if err != nil {
		return err
	}
	reason = s.clean(reason)
	for _, l := range s.leasesOf(id) {
		if l.Edited {
			s.recordRelease(now, l, "")
		}
		s.free(now, l, "", EventLockReleased, fmt.Sprintf("%s released %s (%s)", g.Name, l.Path, reason))
	}
	maps.DeleteFunc(s.sessions, func(k sessionKey, _ *Session) bool { return k.guest == id })
	maps.DeleteFunc(s.instances, func(k instanceKey, _ string) bool { return k.guest == id })
	maps.DeleteFunc(s.tasks, func(k instanceKey, _ *Task) bool { return k.guest == id })
	maps.DeleteFunc(s.roles, func(k instanceKey, _ *Role) bool { return k.guest == id })
	maps.DeleteFunc(s.released, func(k instanceKey, _ []string) bool { return k.guest == id })
	maps.DeleteFunc(s.cursors, func(k cursorKey, _ uint64) bool { return k.guest == id })
	delete(s.plans, id)
	delete(s.inbox, id)
	for key, ws := range s.waiters {
		maps.DeleteFunc(ws, func(w waiter, _ wait) bool { return w.guest == id })
		if len(ws) == 0 {
			delete(s.waiters, key)
		}
	}
	delete(s.guests, id)
	s.emit(now, Event{Type: EventGuestLeft, Message: fmt.Sprintf("%s left (%s)", g.Name, reason)})
	return nil
}

// Guest returns a copy of one guest.
func (s *State) Guest(id GuestID) (Guest, error) {
	g, err := s.guest(id)
	if err != nil {
		return Guest{}, err
	}
	return *g, nil
}

// Guests returns every guest ordered by name.
func (s *State) Guests() []Guest {
	out := make([]Guest, 0, len(s.guests))
	for _, g := range s.guests {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b Guest) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}

// StartSession registers or revives an agent session, of the running agent
// inst when known, and records the branch it reported. Hooks also register
// sessions lazily, because Cursor doesn't wait for its sessionStart hook.
func (s *State) StartSession(now time.Time, guest GuestID, id SessionID, inst InstanceID, agent, branch string) error {
	s.advance(now)
	g, err := s.guest(guest)
	if err != nil {
		return err
	}
	if !validSessionID(id) {
		return ErrBadSessionID
	}
	if !validInstanceID(inst) {
		return fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	s.useBranch(g, branch)
	s.ensureSession(g, id, inst, s.clean(agent))
	return nil
}

// ResumeSession hands the work of a conversation that moved to another process
// over to that process. Closing a window and resuming its conversation keeps
// the session id but makes a new running agent, which would otherwise be
// blocked by its own files until they idled out. It moves the leases, the task,
// the role, the waits and the unread messages of the agent the session last ran
// in, unless that agent has another live conversation: then it is still at work
// and keeps them. Call it when a conversation starts, before StartSession
// records where it runs now.
func (s *State) ResumeSession(now time.Time, guest GuestID, id SessionID, inst InstanceID) error {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return err
	}
	if !validInstanceID(inst) {
		return fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	sess, ok := s.sessions[sessionKey{guest, id}]
	if !ok || inst == "" || sess.Instance == "" || sess.Instance == inst {
		return nil
	}
	for k, other := range s.sessions {
		if k.guest == guest && k.id != id && other.Instance == sess.Instance && other.live() {
			return nil
		}
	}
	from, to := instanceKey{guest, sess.Instance}, instanceKey{guest, inst}
	s.ensureInstance(guest, inst)
	for _, l := range s.leasesOf(guest) {
		if l.Instance == from.id && !l.Parked { // a parked lease passes to the next agent by itself
			l.Instance = to.id
			s.unwait(l.Path.Key(), waiter{guest, to.id})
		}
	}
	if t := s.tasks[from]; t != nil {
		delete(s.tasks, from)
		t.Instance = to.id
		s.tasks[to] = t
	}
	s.moveRole(now, id, from, to)
	if files := s.released[from]; files != nil {
		delete(s.released, from)
		s.released[to] = files
	}
	for key, ws := range s.waiters {
		entry, waits := ws[waiter{guest, from.id}]
		if !waits {
			continue
		}
		if own := s.ownLease(key, guest); own == nil || own.Instance != to.id {
			ws[waiter{guest, to.id}] = entry
		}
		s.unwait(key, waiter{guest, from.id})
	}
	for i := range s.inbox[guest] {
		if l := &s.inbox[guest][i]; l.to == from.id {
			l.to = to.id
		}
	}
	return nil
}

// AgentActive renews every lease one running agent holds whenever it shows
// a sign of work, so a long task keeps all of its files rather than only the
// one it touched last. The agent is named by inst; when its process couldn't
// be told, by its hook session sid. A lease no agent is named on, such as one
// a shell diff took, also follows the session attached to it: otherwise it
// would idle out under an agent that is working. Parked leases stay parked: the agent
// picks each one up again by touching it, so the lease age limit still holds.
// Hooks and claims count as work; check_workspace_intents doesn't, so an
// agent stuck polling the board still lets its files go. The agent's declared
// task and its role live on the same signs of work.
func (s *State) AgentActive(now time.Time, guest GuestID, inst InstanceID, sid SessionID) error {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return err
	}
	if !validInstanceID(inst) || (sid != "" && !validSessionID(sid)) {
		return fmt.Errorf("%w: bad agent instance or session id", ErrInvalidRequest)
	}
	if t := s.tasks[instanceKey{guest, inst}]; t != nil {
		t.Deadline = now.Add(s.cfg.MaxAge)
	}
	if r := s.roles[instanceKey{guest, inst}]; r != nil {
		r.Deadline = now.Add(s.cfg.MaxAge)
		r.conversation = cmp.Or(r.conversation, sid)
	}
	for _, l := range s.leasesOf(guest) {
		if l.Parked || l.Source != SourceAgent {
			continue
		}
		_, attached := l.Sessions[sid]
		if (inst != "" && l.Instance == inst) || (sid != "" && attached && (inst == "" || l.Instance == "")) {
			s.renew(now, l)
		}
	}
	return nil
}

// EndSession starts the grace period after which the session's leases are
// let go: freed if untouched, parked if edited. Activity from the same
// session during the grace period revives it, which covers resume.
func (s *State) EndSession(now time.Time, guest GuestID, id SessionID) error {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return err
	}
	if sess, ok := s.sessions[sessionKey{guest, id}]; ok && sess.live() {
		sess.EndedAt = now
	}
	return nil
}

func (s *State) ensureSession(g *Guest, id SessionID, inst InstanceID, agent string) *Session {
	k := sessionKey{g.ID, id}
	sess, ok := s.sessions[k]
	if !ok {
		sess = &Session{Guest: g.ID, ID: id}
		s.sessions[k] = sess
	}
	sess.EndedAt = time.Time{}
	if agent != "" {
		sess.Agent = agent
	}
	if inst != "" {
		sess.Instance = inst
		s.ensureInstance(g.ID, inst)
	}
	return sess
}
