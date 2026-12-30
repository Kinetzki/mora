package state

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"mora/internal/pathkey"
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
	held := s.leasesOf(id)
	for _, l := range held {
		if l.Edited {
			s.recordRelease(now, l, "")
		}
	}
	if len(held) > 0 {
		s.end(now, held, Event{Type: EventLockReleased, Message: fmt.Sprintf("%s released %s (%s)", g.Name, fileList(refsOf(held)), reason)})
	}
	maps.DeleteFunc(s.sessions, func(k sessionKey, _ *Session) bool { return k.guest == id })
	maps.DeleteFunc(s.instances, func(k instanceKey, _ string) bool { return k.guest == id })
	maps.DeleteFunc(s.tasks, func(k instanceKey, _ *Task) bool { return k.guest == id })
	maps.DeleteFunc(s.roles, func(k instanceKey, _ *Role) bool { return k.guest == id })
	maps.DeleteFunc(s.released, func(k instanceKey, _ []string) bool { return k.guest == id })
	maps.DeleteFunc(s.lanes, func(k laneKey, _ *lane) bool { return k.guest == id })
	maps.DeleteFunc(s.wakers, func(k instanceKey, _ uint64) bool { return k.guest == id })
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
// inst when known, and records the branch its clone is on, when it says so. Hooks also register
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
	s.useBranch(g, branch, pathkey.Ref{})
	s.ensureSession(now, g, id, inst, s.clean(agent))
	return nil
}

// ResumeSession hands the work of a conversation that moved to another process
// over to that process. Closing a window and resuming its conversation keeps
// the session id but makes a new running agent, which would otherwise be
// blocked by its own files until they idled out. It moves the leases, the task,
// the role, the waits, the turns and the unread messages, to and from it, of the
// agent the session last ran in, unless that agent has another live conversation:
// then it is still at work and keeps them. Call it when a conversation starts,
// before StartSession records where it runs now.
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
	delete(s.wakers, from)
	for reader, letters := range s.inbox {
		for i := range letters {
			l := &letters[i]
			if reader == guest && l.to == from.id {
				l.to = to.id
			}
			if l.from == from { // or it would be handed back to the one that wrote it
				l.from = to
			}
		}
	}
	for _, k := range s.lanesOf(guest) {
		for _, u := range s.lanes[k].queue {
			if u.by == from.id {
				u.by = to.id
			}
		}
	}
	return nil
}

// AgentActive renews every lease one running agent holds whenever it shows
// a sign of work, so a long task keeps all of its files rather than only the
// one it touched last. The agent is named by inst; when its process couldn't
// be told, by its hook session sid. A lease no agent is named on, because the
// hook that took it couldn't tell, also follows the session attached to it:
// otherwise it would idle out under an agent that is working. Parked leases stay parked: the agent
// picks each one up again by touching it, so the lease age limit still holds.
// Hooks and claims count as work; check_workspace_intents doesn't, so an
// agent stuck polling the board still lets its files go. The agent's declared
// task, its role and its waits live on the same signs of work.
func (s *State) AgentActive(now time.Time, guest GuestID, inst InstanceID, sid SessionID) error {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return err
	}
	if !validInstanceID(inst) || (sid != "" && !validSessionID(sid)) {
		return fmt.Errorf("%w: bad agent instance or session id", ErrInvalidRequest)
	}
	s.wake(now, guest, inst, sid)
	if t := s.tasks[instanceKey{guest, inst}]; t != nil {
		t.Deadline = now.Add(s.cfg.MaxAge)
	}
	if r := s.roles[instanceKey{guest, inst}]; r != nil {
		r.Deadline = now.Add(s.cfg.MaxAge)
		r.conversation = cmp.Or(r.conversation, sid)
	}
	me := waiter{guest, inst}
	for _, ws := range s.waiters {
		if w, waits := ws[me]; waits {
			w.at = now
			ws[me] = w
		}
	}
	for _, l := range s.leasesOf(guest) {
		if !l.Parked && l.Source == SourceAgent && follows(l, inst, sid) {
			s.renew(now, l)
		}
	}
	for _, k := range s.lanesOf(guest) {
		for _, u := range s.lanes[k].queue {
			if u.hold && u.begun && u.by == inst {
				u.seen = now
			}
		}
	}
	return nil
}

// wake notes that the conversation sid is at work. A tool call names none: it
// comes from one that is at work or, when none of the agent's is, from any.
func (s *State) wake(now time.Time, guest GuestID, inst InstanceID, sid SessionID) {
	if sess := s.sessions[sessionKey{guest, sid}]; sess != nil {
		sess.restedAt, sess.seen = time.Time{}, now
	}
	if sid != "" || inst == "" {
		return
	}
	var atWork, resting []*Session
	for k, sess := range s.sessions {
		switch {
		case k.guest != guest || sess.Instance != inst || !sess.live():
		case sess.restedAt.IsZero():
			atWork = append(atWork, sess)
		default:
			resting = append(resting, sess)
		}
	}
	if len(atWork) == 0 {
		atWork = resting
	}
	for _, sess := range atWork {
		sess.restedAt, sess.seen = time.Time{}, now
	}
}

// EndTurn notes that the conversation id of the guest's agent inst finished its
// turn, with nothing it started still running. It does nothing until someone
// prompts it, so its files are let go of after the grace period, unless another
// conversation of the same agent is at work. A sign of work before that, such as
// the next prompt, gives them their full time back (AgentActive).
func (s *State) EndTurn(now time.Time, guest GuestID, inst InstanceID, id SessionID) error {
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
	sess := s.sessions[sessionKey{guest, id}]
	if sess == nil { // one that ended meanwhile stays ended
		sess = s.ensureSession(now, g, id, inst, "")
	}
	sess.restedAt, sess.letGo = now, nil
	s.letRest(now, guest)
	return nil
}

// TakeLetGo returns the files that were let go of because the conversation id
// had finished its turn, once. It believes it still holds them. Those it has
// taken again since aren't named.
func (s *State) TakeLetGo(now time.Time, guest GuestID, id SessionID) []pathkey.Ref {
	s.advance(now)
	sess := s.sessions[sessionKey{guest, id}]
	if sess == nil {
		return nil
	}
	files := slices.DeleteFunc(sess.letGo, func(p pathkey.Ref) bool {
		l := s.ownLease(p.Key(), guest)
		return l != nil && !l.Parked && l.Instance == sess.Instance
	})
	sess.letGo = nil
	return files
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
		s.letRest(now, guest)
	}
	return nil
}

func (s *State) ensureSession(now time.Time, g *Guest, id SessionID, inst InstanceID, agent string) *Session {
	k := sessionKey{g.ID, id}
	sess, ok := s.sessions[k]
	if !ok {
		sess = &Session{Guest: g.ID, ID: id}
		s.sessions[k] = sess
	}
	sess.EndedAt, sess.seen = time.Time{}, now
	if agent != "" {
		sess.Agent = agent
	}
	if inst != "" && inst != sess.Instance {
		sess.Instance = inst
		s.ensureInstance(g.ID, inst)
		s.letRest(now, g.ID)
	}
	return sess
}
