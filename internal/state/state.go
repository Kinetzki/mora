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

// wait is how a waiter's request for a path stands. An agent's lasts until that
// agent knows the file is free (see Wake), the developer's until it is.
type wait struct {
	path   pathkey.Ref
	branch string    // of the linked work tree it was asked for from; "" for the clone's own, which can change
	at     time.Time // when the waiter last showed that it is still there; the wait lapses Config.WaiterTTL later
	denied time.Time // when it was denied; files that one claim was denied have the same time
	why    string    // what it wants the file for; "" when it didn't say
	told   bool      // the agent holding the file has been told
	asked  time.Time // when mora agent wait last asked about the file
	woken  time.Time // when the agent was started because the file was free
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
	lanes      map[laneKey]*lane          // what each guest's sessions take turns on
	wakers     map[instanceKey]uint64     // the ticket of the command that waits for an idle agent's files, or atWork
	cursors    map[cursorKey]uint64
	feed       *feed
	lastLease  uint64
	lastRecord uint64
	lastTicket uint64 // of the commands that wait for work or for a turn
	lastCall   time.Time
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
		lanes:      map[laneKey]*lane{},
		wakers:     map[instanceKey]uint64{},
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
	// The hub's sweeper calls in every few seconds. After a longer silence it
	// was the hub that didn't run, as when the machine slept, and the commands
	// that wait for a file, or wait or run in a lane, had nobody to call.
	if away := now.Sub(s.lastCall); !s.lastCall.IsZero() && away > s.cfg.LaneSilence/2 {
		for _, ln := range s.lanes {
			for _, u := range ln.queue {
				if !u.hold || !u.begun {
					u.seen = u.seen.Add(away)
				}
			}
		}
		for _, ws := range s.waiters {
			for w, entry := range ws {
				entry.at = entry.at.Add(away)
				ws[w] = entry
			}
		}
	}
	s.lastCall = now
	s.expireLeases(now) // first: of a session that finished its turn and closed, that it finished is what counts
	s.expireLanes(now)  // while the sessions that just closed are still known
	s.expireSessions(now)
	s.expireSoftState(now)
}

// lapse says whose agent loses files it didn't release, and why.
type lapse struct {
	guest  GuestID
	inst   InstanceID // "" means the developer
	why    string     // goes on after the agent's name, such as "ended its session"
	rested SessionID  // the conversation whose turn ended, when that is why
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
			delete(s.wakers, gone)
			s.EndWaits(gone.guest, gone.id)
			s.endRole(now, gone, "", "", "its session ended")
			s.dropUserWord(gone)
		}
		var lost []*Lease
		for _, l := range s.leasesOf(k.guest) {
			_, attached := l.Sessions[k.id]
			delete(l.Sessions, k.id)
			if l.Parked || l.Source != SourceAgent || s.hasSession(l, true) {
				continue
			}
			// The lease may have passed on to another agent since.
			if attached && !heldByOtherAgent(l, sess.Instance) || (agentGone && l.Instance == sess.Instance) {
				lost = append(lost, l)
			}
		}
		s.letGo(now, lapse{guest: k.guest, inst: sess.Instance, why: "ended its session"}, lost)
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
	lost, forgotten := map[lapse][]*Lease{}, map[lapse][]*Lease{}
	for _, key := range slices.Sorted(maps.Keys(s.leases)) {
		for _, l := range s.leases[key] {
			switch {
			case now.Before(l.Deadline):
			case l.Parked:
				by := lapse{guest: l.Owner, inst: l.Instance}
				forgotten[by] = append(forgotten[by], l)
			default:
				by := s.lapseOf(l)
				lost[by] = append(lost[by], l)
			}
		}
	}
	for _, by := range slices.SortedFunc(maps.Keys(lost), compareLapses) {
		s.letGo(now, by, lost[by])
	}
	for _, by := range slices.SortedFunc(maps.Keys(forgotten), compareLapses) {
		s.end(now, forgotten[by], Event{Type: EventLeaseExpired, Message: fmt.Sprintf(
			"%s's uncommitted changes in %s no longer block anyone: nobody touched them for %s. They may still be in %s's clone",
			s.agentName(by.guest, by.inst), fileList(refsOf(forgotten[by])), shortDur(s.cfg.ParkedTTL), s.name(by.guest))})
	}
}

// lapseOf says why l, whose time is up, ends.
func (s *State) lapseOf(l *Lease) lapse {
	by := lapse{guest: l.Owner, inst: l.Instance, why: "has been idle for " + shortDur(s.cfg.ActiveTTL)}
	sess := s.lastAtWork(l)
	switch {
	case l.Source == SourceCLI:
		by.why = "let a claim run out"
	case sess != nil:
		by.inst, by.why, by.rested = cmp.Or(l.Instance, sess.Instance), "finished its turn", sess.ID
	case !l.Deadline.Before(l.GrantedAt.Add(s.cfg.MaxAge)):
		by.why = "reached the " + shortDur(s.cfg.MaxAge) + " limit"
	}
	return by
}

func compareLapses(a, b lapse) int {
	return cmp.Or(cmp.Compare(a.guest, b.guest), cmp.Compare(a.inst, b.inst), cmp.Compare(a.why, b.why), cmp.Compare(a.rested, b.rested))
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

// letGo ends leases that lost their reason to exist, with one event for the
// files that are free now and one for those that aren't. Work that only exists
// in the owner's clone keeps its file held (parked) so nobody overwrites it.
// Parking a file frees it for the owner's own agents: they share the clone.
func (s *State) letGo(now time.Time, by lapse, ls []*Lease) {
	var left []pathkey.Ref
	var unchanged []*Lease
	for _, l := range ls {
		if !l.Edited {
			unchanged = append(unchanged, l)
			continue
		}
		s.recordRelease(now, l, "")
		l.Parked, l.Deadline, l.Instance = true, now.Add(s.cfg.ParkedTTL), cmp.Or(l.Instance, by.inst)
		left = append(left, l.Path)
	}

	who, name := s.agentName(by.guest, by.inst), s.name(by.guest)
	var ev Event
	if by.rested != "" && by.inst != "" {
		// That agent is told in other words, at its next prompt (TakeLetGo).
		ev.Actor, ev.ActorInstance = by.guest, by.inst
	}
	if len(left) > 0 {
		ev.Type = EventLeaseParked
		ev.Message = fmt.Sprintf("%s %s with uncommitted changes in %s. Until they are committed, released or unlocked, only %s's sessions can take them",
			who, by.why, fileList(left), name)
		s.emitAbout(now, left, ev)
		for _, p := range left {
			ws := s.waiters[p.Key()]
			for w, entry := range ws {
				entry.told = false // what they need now is a commit, which any of the owner's sessions can see to
				ws[w] = entry
			}
			s.notifyWaiters(now, p, ev.Actor, ev.ActorInstance,
				fmt.Sprintf("%s is free for %s's sessions: %s left uncommitted changes in it and isn't working on it now", p, name, who))
		}
	}
	if len(unchanged) > 0 {
		ev.Type = EventLeaseExpired
		ev.Message = fmt.Sprintf("%s %s, which frees %s", who, by.why, fileList(refsOf(unchanged)))
		s.end(now, unchanged, ev)
	}

	if sess := s.sessions[sessionKey{by.guest, by.rested}]; sess != nil {
		sess.letGo = slices.Concat(sess.letGo, left, refsOf(unchanged))
		if by.inst != "" { // or a session that watches could be started by its own work
			s.letGoOf(now, instanceKey{by.guest, by.inst}, left, Finished{Left: len(left) > 0})
		}
	}
}

// end removes leases, reports them in one event, and tells whoever waits for
// one of the files that it no longer blocks. A holder can be left even so: with
// cross-branch edits allowed, one on another branch.
func (s *State) end(now time.Time, ls []*Lease, ev Event) {
	for _, l := range ls {
		key := l.Path.Key()
		s.leases[key] = slices.DeleteFunc(s.leases[key], func(x *Lease) bool { return x == l })
		if len(s.leases[key]) == 0 {
			delete(s.leases, key)
		}
	}
	s.emitAbout(now, refsOf(ls), ev)
	for _, l := range ls {
		msg := fmt.Sprintf("%s is free again", l.Path)
		if len(s.leases[l.Path.Key()]) > 0 {
			msg = fmt.Sprintf("%s is free again on your branch; it is still being edited on another", l.Path)
		}
		s.notifyWaiters(now, l.Path, ev.Actor, ev.ActorInstance, msg)
	}
}

// notifyWaiters tells the guests whose agents nothing blocks any more. A notice
// reaches an agent only when it does something, so its wait goes on until then.
func (s *State) notifyWaiters(now time.Time, p pathkey.Ref, actor GuestID, inst InstanceID, msg string) {
	guests := map[GuestID]bool{}
	ws := s.waiters[p.Key()]
	for w, entry := range ws {
		if s.guests[w.guest] == nil || s.blocked(p.Key(), w) { // a guest that is leaving: RemoveGuest drops its waits
			continue
		}
		guests[w.guest] = true
		if w.inst == "" {
			s.unwait(p.Key(), w)
			continue
		}
		entry.told = false // whoever takes the file before that agent does has to be told
		ws[w] = entry
	}
	if len(guests) == 0 {
		return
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
// for, each wait once: the agent that hears of it can let the file go early. A
// wait counts anew when the file is left with uncommitted changes.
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
			if _, blocking, _ := s.holdersOf(l.Path.Key(), w.guest, w.inst, cmp.Or(entry.branch, g.LastBranch)); !slices.Contains(blocking, l) {
				continue // someone else's lease on another branch is what it waits for
			}
			entry.told = true
			ws[w] = entry
			out = append(out, Want{Path: l.Path, By: s.agentName(w.guest, w.inst), Why: entry.why, Left: l.Parked})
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

// renew pushes a lease's deadline out, never past its maximum age. An agent
// that has finished its turn gets no more than the grace period, even when
// another one's shell has just changed the file.
func (s *State) renew(now time.Time, l *Lease) {
	hold := s.cfg.ActiveTTL
	switch {
	case l.Source == SourceCLI:
		hold = l.Hold
	case s.lastAtWork(l) != nil:
		hold = s.cfg.Grace
	}
	l.Deadline = minTime(now.Add(hold), l.GrantedAt.Add(s.cfg.MaxAge))
}

// letRest leaves only the grace period to those of the guest's files that no
// agent is at work on any more. Call it when a conversation stops working, or
// turns out to belong to another agent.
func (s *State) letRest(now time.Time, guest GuestID) {
	for _, l := range s.leasesOf(guest) {
		if !l.Parked && l.Source == SourceAgent && s.lastAtWork(l) != nil {
			l.Deadline = minTime(l.Deadline, now.Add(s.cfg.Grace))
		}
	}
}

// follows reports whether l lives on what the agent inst does in its
// conversation sid: that agent holds it, or that conversation is attached to it
// while no agent is named on it.
func follows(l *Lease, inst InstanceID, sid SessionID) bool {
	_, attached := l.Sessions[sid]
	return inst != "" && l.Instance == inst || attached && (inst == "" || l.Instance == "")
}

// lastAtWork returns the conversation that worked on l last, once every one that
// did has finished its turn. It is nil while one is at work, and when the hub
// knows of none.
func (s *State) lastAtWork(l *Lease) *Session {
	var last *Session
	for k, sess := range s.sessions {
		switch {
		case k.guest != l.Owner || !follows(l, sess.Instance, k.id):
		case sess.restedAt.IsZero():
			if sess.live() {
				return nil
			}
		case last == nil || cmp.Or(sess.restedAt.Compare(last.restedAt), cmp.Compare(sess.ID, last.ID)) > 0:
			last = sess
		}
	}
	return last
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
// agents other than inst. A lease held by the developer, or parked once its
// agent worked on it no more, passes to whichever of their agents touches it next.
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
// one when a call carries none, as MCP tool calls don't. The branch of a linked
// work tree counts for that call only: the clone is still on its own.
func (s *State) useBranch(g *Guest, branch string, tree pathkey.Ref) string {
	b := s.clean(branch)
	if b != "" && tree.IsZero() {
		g.LastBranch = b
	}
	return cmp.Or(b, g.LastBranch)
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

func refsOf(ls []*Lease) []pathkey.Ref {
	out := make([]pathkey.Ref, len(ls))
	for i, l := range ls {
		out[i] = l.Path
	}
	return out
}

// fileList names files in a sentence: all of them up to three, and else how many
// there are and the first three.
func fileList(files []pathkey.Ref) string {
	const show = 3
	var names []string
	for _, p := range files[:min(len(files), show)] {
		names = append(names, p.Display())
	}
	switch n := len(files); {
	case n > show:
		return fmt.Sprintf("%d files (%s and %d more)", n, strings.Join(names, ", "), n-show)
	case n > 1:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return names[0]
}

func fileCount(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

func compareSessionKeys(a, b sessionKey) int {
	return cmp.Or(cmp.Compare(a.guest, b.guest), cmp.Compare(a.id, b.id))
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
