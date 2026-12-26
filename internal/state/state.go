// Package state is the hub's whole in-memory model: guests, agent sessions,
// file leases, plans, change records and the event feed.
//
// It is pure: no I/O, no goroutines, no clock. Every exported method takes
// the current wall-clock time and first applies whatever expiry is due by
// then, so tests drive time explicitly and lease rules live in one place.
// Callers pass wall-clock time (time.Now().Round(0)) so leases still expire
// across host sleep, which monotonic readings may not count.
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

const autoIntent = "(edited without declared intent)"

type sessionKey struct {
	guest GuestID
	id    SessionID
}

type instanceKey struct {
	guest GuestID
	id    InstanceID
}

// waiter is an agent that was denied a path: one of a guest's running
// agents, or the developer (inst "") for calls from people.
type waiter struct {
	guest GuestID
	inst  InstanceID
}

// wait is how a waiter's request for a path stands.
type wait struct {
	at   time.Time // when it was last denied or still waiting; it lapses Config.WaiterTTL later
	why  string    // what it wants the file for; "" when it didn't say
	told bool      // the agent holding the file has been told
}

// State is not safe for concurrent use; the hub serializes calls with one mutex.
type State struct {
	cfg        Config
	guests     map[GuestID]*Guest
	sessions   map[sessionKey]*Session
	instances  map[instanceKey]string // a running agent's label, such as "claude 2"
	leases     map[string][]*Lease    // by path key; several only in warn mode, one per owner
	records    map[string][]*Record   // by path key, oldest first
	plans      map[GuestID]*Plan
	tasks      map[instanceKey]*Task      // what each running agent says it is working on
	waiters    map[string]map[waiter]wait // path key -> agents denied it
	stalemates map[string]time.Time       // reported cycles, so each is reported once
	inbox      map[GuestID][]letter       // unread messages, oldest first
	roles      map[instanceKey]*Role      // what each running agent is for, when its user gave it a role
	released   map[instanceKey][]string   // files an agent let go while it still holds others
	cursors    map[cursorKey]uint64
	feed       *feed
	lastLease  uint64
	lastRecord uint64
	lastTicket uint64 // of the commands that wait for work
}

// New returns an empty session model.
func New(cfg Config) *State {
	return &State{
		cfg:        cfg,
		guests:     map[GuestID]*Guest{},
		sessions:   map[sessionKey]*Session{},
		instances:  map[instanceKey]string{},
		leases:     map[string][]*Lease{},
		records:    map[string][]*Record{},
		plans:      map[GuestID]*Plan{},
		tasks:      map[instanceKey]*Task{},
		waiters:    map[string]map[waiter]wait{},
		stalemates: map[string]time.Time{},
		inbox:      map[GuestID][]letter{},
		roles:      map[instanceKey]*Role{},
		released:   map[instanceKey][]string{},
		cursors:    map[cursorKey]uint64{},
		feed:       newFeed(cfg.EventBuffer, cfg.EventQuotaPerGuest),
	}
}

// Config returns the configuration the state was created with.
func (s *State) Config() Config { return s.cfg }

// Advance applies every expiry due at now. The hub's sweeper calls it so
// expiry events reach the feed even when nobody is making requests.
func (s *State) Advance(now time.Time) { s.advance(now) }

func (s *State) advance(now time.Time) {
	s.expireSessions(now)
	s.expireLeases(now)
	s.expireSoftState(now)
}

// expireSessions forgets agent sessions whose grace period is over. A lease
// left without any session ends: freed if untouched, parked if edited. So
// does a lease an agent claimed but never edited, which has no session, once
// that agent has no conversation left.
func (s *State) expireSessions(now time.Time) {
	for _, k := range slices.SortedFunc(maps.Keys(s.sessions), compareSessionKeys) {
		sess := s.sessions[k]
		if sess.live() || now.Before(sess.EndedAt.Add(s.cfg.Grace)) {
			continue
		}
		delete(s.sessions, k)
		agentGone := sess.Instance != "" && !s.instanceActive(k.guest, sess.Instance)
		if agentGone {
			gone := instanceKey{k.guest, sess.Instance}
			delete(s.tasks, gone)
			delete(s.released, gone)
			s.endRole(now, gone, "", "", "its session ended")
		}
		for _, l := range s.leasesOf(k.guest) {
			_, attached := l.Sessions[k.id]
			delete(l.Sessions, k.id)
			if l.Source != SourceAgent || s.hasSession(l, true) {
				continue
			}
			if attached || (agentGone && l.Instance == sess.Instance) {
				s.letGo(now, l, "its agent session ended")
			}
		}
	}
}

// instanceActive reports whether any conversation of the agent still exists,
// live or in its grace period.
func (s *State) instanceActive(guest GuestID, id InstanceID) bool {
	for k, sess := range s.sessions {
		if k.guest == guest && sess.Instance == id {
			return true
		}
	}
	return false
}

func (s *State) expireLeases(now time.Time) {
	for _, key := range slices.Sorted(maps.Keys(s.leases)) {
		for _, l := range slices.Clone(s.leases[key]) {
			if now.Before(l.Deadline) {
				continue
			}
			if l.Parked {
				s.free(now, l, "", EventLeaseExpired, fmt.Sprintf(
					"%s's parked lease on %s expired; uncommitted work may still be in their clone", s.who(l), l.Path))
				continue
			}
			reason := "its agent did nothing for " + shortDur(s.cfg.ActiveTTL)
			if !l.Deadline.Before(l.GrantedAt.Add(s.cfg.MaxAge)) {
				reason = "it reached the " + shortDur(s.cfg.MaxAge) + " lease limit"
			}
			s.letGo(now, l, reason)
		}
	}
}

// shortDur renders a duration the way people write it: 15m, 4h, 1h30m.
func shortDur(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

func (s *State) expireSoftState(now time.Time) {
	maps.DeleteFunc(s.plans, func(_ GuestID, p *Plan) bool { return !now.Before(p.Deadline) })
	maps.DeleteFunc(s.tasks, func(_ instanceKey, t *Task) bool { return !now.Before(t.Deadline) })
	s.expireRoles(now)
	for key, ws := range s.waiters {
		maps.DeleteFunc(ws, func(_ waiter, w wait) bool { return !now.Before(w.at.Add(s.cfg.WaiterTTL)) })
		if len(ws) == 0 {
			delete(s.waiters, key)
		}
	}
	maps.DeleteFunc(s.stalemates, func(_ string, at time.Time) bool { return !now.Before(at.Add(s.cfg.WaiterTTL)) })
	for key, rs := range s.records {
		rs = slices.DeleteFunc(rs, func(r *Record) bool { return !now.Before(r.At.Add(s.cfg.RecordTTL)) })
		if len(rs) == 0 {
			delete(s.records, key)
		} else {
			s.records[key] = rs
		}
	}
}

// letGo ends a lease that lost its reason to exist. Work that only exists in
// the owner's clone keeps the file held (parked) so nobody overwrites it.
func (s *State) letGo(now time.Time, l *Lease, reason string) {
	switch {
	case l.Parked:
		return
	case l.Edited:
		s.park(now, l, reason)
	default:
		s.free(now, l, "", EventLeaseExpired, fmt.Sprintf("%s's lease on %s ended: %s", s.who(l), l.Path, reason))
	}
}

func (s *State) park(now time.Time, l *Lease, reason string) {
	l.Parked = true
	l.Deadline = now.Add(s.cfg.ParkedTTL)
	s.recordRelease(now, l, "")
	s.emit(now, Event{
		Type:  EventLeaseParked,
		Keys:  []string{l.Path.Key()},
		Paths: []string{l.Path.Display()},
		Message: fmt.Sprintf("%s's uncommitted changes to %s stay held (parked): %s. Commit, release or unlock the file to free it",
			s.who(l), l.Path, reason),
	})
}

// free removes a lease, reports it, and tells the waiting guests it no longer
// blocks.
func (s *State) free(now time.Time, l *Lease, actor GuestID, typ EventType, msg string) {
	s.freeBy(now, l, actor, "", typ, msg)
}

// freeBy is free when one of actor's running agents (inst) ends the lease.
func (s *State) freeBy(now time.Time, l *Lease, actor GuestID, inst InstanceID, typ EventType, msg string) {
	key := l.Path.Key()
	s.leases[key] = slices.DeleteFunc(s.leases[key], func(x *Lease) bool { return x == l })
	if len(s.leases[key]) == 0 {
		delete(s.leases, key)
	}
	s.emit(now, Event{Type: typ, Actor: actor, ActorInstance: inst, Keys: []string{key}, Paths: []string{l.Path.Display()}, Message: msg})
	s.notifyWaiters(now, l.Path, actor, inst)
}

// notifyWaiters tells the agents that nothing blocks any more, and ends their
// wait. Holders can be left even so: with cross-branch edits allowed, the ones
// on other branches than the waiter's.
func (s *State) notifyWaiters(now time.Time, p pathkey.Ref, actor GuestID, inst InstanceID) {
	guests := map[GuestID]bool{}
	for w := range s.waiters[p.Key()] {
		g, err := s.guest(w.guest)
		if err != nil {
			continue // leaving: RemoveGuest drops its waits
		}
		if _, blocking, _ := s.holdersOf(p.Key(), w.guest, w.inst, g.LastBranch); len(blocking) == 0 {
			guests[w.guest] = true
			s.unwait(p.Key(), w)
		}
	}
	if len(guests) == 0 {
		return
	}
	msg := fmt.Sprintf("%s is free again", p)
	if len(s.leases[p.Key()]) > 0 {
		msg = fmt.Sprintf("%s is free again on your branch; it is still being edited on another", p)
	}
	if guests[actor] && inst == "" {
		actor = "" // the developer freed it while one of their agents waits: guests don't hear of their own actions
	}
	s.emit(now, Event{
		Type:          EventFileAvailable,
		Actor:         actor,
		ActorInstance: inst,
		Targets:       slices.Sorted(maps.Keys(guests)),
		Keys:          []string{p.Key()},
		Paths:         []string{p.Display()},
		Message:       msg,
	})
}

// TakeWanted returns the files the guest's agent inst holds that someone waits
// for, each wait once: the agent that hears of it can let the file go early.
// It reads the leases rather than the feed, so an agent never hears of a file
// it has released since. A file no agent is named on, or whose agent is gone,
// is for any of the guest's agents to deal with.
func (s *State) TakeWanted(now time.Time, guest GuestID, inst InstanceID) []Want {
	s.advance(now)
	var out []Want
	for _, l := range s.leasesOf(guest) {
		if heldByOtherAgent(l, inst) || inst == "" && l.Instance != "" && s.agentLive(l) {
			continue // that agent will be told itself
		}
		ws := s.waiters[l.Path.Key()]
		for w, entry := range ws {
			g := s.guests[w.guest]
			if entry.told || g == nil {
				continue
			}
			if _, blocking, _ := s.holdersOf(l.Path.Key(), w.guest, w.inst, g.LastBranch); !slices.Contains(blocking, l) {
				continue // someone else's lease on another branch is what it waits for
			}
			entry.told = true
			ws[w] = entry
			out = append(out, Want{Path: l.Path, By: s.agentName(w.guest, w.inst), Why: entry.why})
		}
	}
	slices.SortFunc(out, func(a, b Want) int {
		return cmp.Or(strings.Compare(a.Path.Key(), b.Path.Key()), strings.Compare(a.By, b.By))
	})
	return out
}

// unwait ends one agent's wait for a path.
func (s *State) unwait(key string, w waiter) {
	ws := s.waiters[key]
	delete(ws, w)
	if len(ws) == 0 {
		delete(s.waiters, key)
	}
}

// waitsFor reports whether the agent holding l waits on key: that agent, or
// for a lease the developer holds, any of theirs.
func (s *State) waitsFor(key string, l *Lease) bool {
	for w := range s.waiters[key] {
		if w.guest == l.Owner && (l.Instance == "" || w.inst == "" || w.inst == l.Instance) {
			return true
		}
	}
	return false
}

// renew pushes a lease's deadline out, never past its maximum age.
func (s *State) renew(now time.Time, l *Lease) {
	hold := s.cfg.ActiveTTL
	if l.Source == SourceCLI {
		hold = l.Hold
	}
	l.Deadline = minTime(now.Add(hold), l.GrantedAt.Add(s.cfg.MaxAge))
}

func (s *State) holdFor(d time.Duration) time.Duration {
	if d <= 0 {
		return s.cfg.ActiveTTL
	}
	return min(d, s.cfg.MaxAge)
}

// holdersOf sorts the leases on key into the caller's own lease, the leases
// that block the caller on branch, and those that only overlap. The caller's
// agent inst is blocked by the caller's other running agents too, on every
// branch, because they edit one clone.
func (s *State) holdersOf(key string, caller GuestID, inst InstanceID, branch string) (own *Lease, blocking, overlapping []*Lease) {
	for _, l := range s.leases[key] {
		switch {
		case l.Owner == caller && heldByOtherAgent(l, inst):
			blocking = append(blocking, l)
		case l.Owner == caller:
			own = l
		case l.Parked, l.Branch == branch, s.cfg.CrossBranch == CrossBranchDeny:
			blocking = append(blocking, l)
		default:
			overlapping = append(overlapping, l)
		}
	}
	return own, blocking, overlapping
}

// heldByOtherAgent reports whether l is held by one of its owner's running
// agents other than inst. A lease held by the developer, or parked after its
// agent went away, passes to whichever of their agents touches it next.
func heldByOtherAgent(l *Lease, inst InstanceID) bool {
	return inst != "" && l.Instance != "" && l.Instance != inst && !l.Parked
}

func (s *State) ownLease(key string, guest GuestID) *Lease {
	for _, l := range s.leases[key] {
		if l.Owner == guest {
			return l
		}
	}
	return nil
}

// leasesOf returns a guest's leases ordered by path, safe to modify the
// lease map while iterating.
func (s *State) leasesOf(guest GuestID) []*Lease {
	var out []*Lease
	for _, key := range slices.Sorted(maps.Keys(s.leases)) {
		if l := s.ownLease(key, guest); l != nil {
			out = append(out, l)
		}
	}
	return out
}

func (s *State) leaseCount(guest GuestID) int {
	n := 0
	for _, ls := range s.leases {
		for _, l := range ls {
			if l.Owner == guest {
				n++
			}
		}
	}
	return n
}

// hasSession reports whether any agent session attached to l still exists.
// Sessions inside their grace period count only when includeGrace is set.
func (s *State) hasSession(l *Lease, includeGrace bool) bool {
	for sid := range l.Sessions {
		if sess, ok := s.sessions[sessionKey{l.Owner, sid}]; ok && (includeGrace || sess.live()) {
			return true
		}
	}
	return false
}

// describe presents leases that block or overlap caller's request.
func (s *State) describe(now time.Time, ls []*Lease, caller GuestID) []Holder {
	out := make([]Holder, 0, len(ls))
	for _, l := range ls {
		out = append(out, Holder{
			Guest:   l.Owner,
			Name:    s.name(l.Owner),
			Agent:   s.instances[instanceKey{l.Owner, l.Instance}],
			Self:    l.Owner == caller,
			Branch:  l.Branch,
			Intent:  l.Intent,
			Parked:  l.Parked,
			HeldFor: now.Sub(l.GrantedAt),
			Left:    l.Deadline.Sub(now),
		})
	}
	return out
}

func (s *State) guest(id GuestID) (*Guest, error) {
	g, ok := s.guests[id]
	if !ok {
		return nil, ErrUnknownGuest
	}
	return g, nil
}

// guestCalled finds a guest by display name, ignoring case; nil when there is none.
func (s *State) guestCalled(name string) *Guest {
	for _, g := range s.guests {
		if strings.EqualFold(g.Name, name) {
			return g
		}
	}
	return nil
}

func (s *State) name(id GuestID) string {
	if g, ok := s.guests[id]; ok {
		return g.Name
	}
	return string(id)
}

// who names a lease's holder in event messages: "Ada", or "Ada (claude 2)"
// when one of her running agents holds it.
func (s *State) who(l *Lease) string { return s.agentName(l.Owner, l.Instance) }

// ensureInstance labels a guest's running agent the first time it calls in:
// its program and a number, such as "claude 2".
func (s *State) ensureInstance(guest GuestID, id InstanceID) {
	if id == "" {
		return
	}
	k := instanceKey{guest, id}
	if _, ok := s.instances[k]; ok {
		return
	}
	program := instanceProgram(id)
	n := 1
	for other := range s.instances {
		if other.guest == guest && instanceProgram(other.id) == program {
			n++
		}
	}
	s.instances[k] = fmt.Sprintf("%s %d", program, n)
}

func instanceProgram(id InstanceID) string {
	program, _, _ := strings.Cut(string(id), ":")
	return cmp.Or(program[:min(len(program), 24)], "agent")
}

// useBranch records a branch the guest reported and falls back to the last
// one when a call carries none, as MCP tool calls don't.
func (s *State) useBranch(g *Guest, branch string) string {
	if b := s.clean(branch); b != "" {
		g.LastBranch = b
	}
	return g.LastBranch
}

func (s *State) clean(text string) string { return textsafe.Clean(text, s.cfg.MaxTextLen) }

// uniquePaths rejects empty or oversized path lists and drops duplicates by key.
func (s *State) uniquePaths(paths []pathkey.Ref) ([]pathkey.Ref, error) {
	if len(paths) == 0 {
		return nil, ErrNoPaths
	}
	if len(paths) > s.cfg.MaxPathsPerCall {
		return nil, ErrTooManyPaths
	}
	seen := make(map[string]bool, len(paths))
	out := make([]pathkey.Ref, 0, len(paths))
	for _, p := range paths {
		if p.IsZero() {
			return nil, fmt.Errorf("%w: zero path", ErrInvalidRequest)
		}
		if seen[p.Key()] {
			continue
		}
		seen[p.Key()] = true
		out = append(out, p)
	}
	return out, nil
}

func validSessionID(id SessionID) bool { return validID(string(id)) }

// validInstanceID accepts "" (no running agent named) or a well-formed id.
func validInstanceID(id InstanceID) bool { return id == "" || validID(string(id)) }

// ValidInstanceID reports whether a client-sent agent id is usable.
func ValidInstanceID(id InstanceID) bool { return validInstanceID(id) }

// KnownInstance reports whether id is one of the guest's running agents, one
// that has called in before. A git hook run from a person's terminal names
// that terminal, which never has, so it acts for the developer.
func (s *State) KnownInstance(guest GuestID, id InstanceID) bool {
	_, ok := s.instances[instanceKey{guest, id}]
	return ok
}

// agentLive reports whether the agent holding l is still working: a live
// session is attached to the lease, or its running agent has a live
// conversation. A lease claimed through MCP has no session of its own.
func (s *State) agentLive(l *Lease) bool {
	return s.hasSession(l, false) || l.Instance != "" && s.open(instanceKey{l.Owner, l.Instance})
}

// InstanceLabel is the short label of a guest's running agent, such as
// "claude 2", given on first sight; "" for the developer (id "").
func (s *State) InstanceLabel(guest GuestID, id InstanceID) string {
	if _, err := s.guest(guest); err != nil || !validInstanceID(id) {
		return ""
	}
	s.ensureInstance(guest, id)
	return s.instances[instanceKey{guest, id}]
}

func validID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._:-", r))
	})
}

// validObjectID accepts abbreviated or full SHA-1 and SHA-256 hex ids.
func validObjectID(id string) bool {
	if len(id) < 4 || len(id) > 64 {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') })
}

func shortSHA(sha string) string { return sha[:min(len(sha), 7)] }

func compareSessionKeys(a, b sessionKey) int {
	return cmp.Or(cmp.Compare(a.guest, b.guest), cmp.Compare(a.id, b.id))
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
