package state

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"mora/internal/pathkey"
)

// savedFormat is the version of what Save writes. Raise it when an older mora
// would misread the result.
const savedFormat = 1

// saved is a State as JSON. Types whose fields are all exported are written as
// they are; the others get a struct here that adds what they keep to themselves.
// TestEverythingIsSaved fails when a new field is in neither.
type saved struct {
	Format     int                  `json:"format"`
	Guests     []savedGuest         `json:"guests"`
	Sessions   []savedSession       `json:"sessions"`
	Instances  []savedInstance      `json:"instances"`
	Leases     []*Lease             `json:"leases"`
	Records    []*Record            `json:"records"` // of one path, oldest first
	Plans      []*Plan              `json:"plans"`
	Tasks      []*Task              `json:"tasks"`
	Waits      []savedWait          `json:"waits"`
	Stalemates map[string]time.Time `json:"stalemates"`
	Letters    []savedLetter        `json:"letters"` // of one guest, oldest first
	Roles      []savedRole          `json:"roles"`
	Released   []savedReleased      `json:"released"`
	Lanes      []savedLane          `json:"lanes"`
	Cursors    []savedCursor        `json:"cursors"`
	Events     []Event              `json:"events"`
	NextEvent  uint64               `json:"nextEvent"`
	LastLease  uint64               `json:"lastLease"`
	LastRecord uint64               `json:"lastRecord"`
	LastTicket uint64               `json:"lastTicket"`
}

type savedGuest struct {
	Guest
	Starts []time.Time `json:"starts,omitempty"`
}

type savedSession struct {
	Session
	Seen   time.Time     `json:"seen"`
	Rested time.Time     `json:"rested"`
	LetGo  []pathkey.Ref `json:"letGo,omitempty"`
}

type savedInstance struct {
	Guest GuestID    `json:"guest"`
	ID    InstanceID `json:"id"`
	Label string     `json:"label"`
}

type savedWait struct {
	Key    string      `json:"key"`
	Path   pathkey.Ref `json:"path"` // zero when an older mora saved it
	Guest  GuestID     `json:"guest"`
	Inst   InstanceID  `json:"inst"`
	Branch string      `json:"branch,omitempty"`
	At     time.Time   `json:"at"`
	Denied time.Time   `json:"denied"`
	Why    string      `json:"why,omitempty"`
	Told   bool        `json:"told,omitempty"`
	Woken  time.Time   `json:"woken,omitzero"`
}

type savedLetter struct {
	Reader GuestID    `json:"reader"`
	From   GuestID    `json:"from"`
	By     InstanceID `json:"by"`
	Sender string     `json:"sender"`
	To     InstanceID `json:"to"`
	Path   string     `json:"path,omitempty"`
	Text   string     `json:"text"`
	At     time.Time  `json:"at"`
	User   bool       `json:"user,omitempty"`
}

type savedRole struct {
	Role
	Conversation SessionID   `json:"conversation"`
	Ticket       uint64      `json:"ticket"`
	Work         []savedWork `json:"work,omitempty"`
}

type savedWork struct {
	Finished
	At time.Time `json:"at"`
}

type savedReleased struct {
	Guest GuestID    `json:"guest"`
	Inst  InstanceID `json:"inst"`
	Files []string   `json:"files"`
}

type savedLane struct {
	Guest GuestID         `json:"guest"`
	Name  string          `json:"name"`
	Queue []savedLaneUser `json:"queue,omitempty"`
	Last  *savedLaneRun   `json:"last,omitempty"`
}

type savedLaneUser struct {
	Ticket uint64     `json:"ticket"`
	By     InstanceID `json:"by"`
	What   string     `json:"what"`
	First  bool       `json:"first,omitempty"`
	Hold   bool       `json:"hold,omitempty"`
	Within []string   `json:"within,omitempty"`
	Begun  bool       `json:"begun,omitempty"`
	Since  time.Time  `json:"since"`
}

type savedLaneRun struct {
	LaneRun
	At time.Time `json:"at"`
}

type savedCursor struct {
	Guest   GuestID `json:"guest"`
	Channel string  `json:"channel"`
	Seq     uint64  `json:"seq"`
}

// Save returns the whole state as JSON. The same state gives the same bytes.
// Times that move whenever a command merely asks whether there is work are kept
// to the minute, so an idle session isn't written over and over. They are rounded
// up: nothing may run out sooner because it was saved.
func (s *State) Save() ([]byte, error) {
	minute := func(t time.Time) time.Time {
		if down := t.Truncate(time.Minute); down.Before(t) {
			return down.Add(time.Minute)
		}
		return t
	}
	out := saved{
		Format:     savedFormat,
		Stalemates: s.stalemates,
		NextEvent:  s.feed.next,
		LastLease:  s.lastLease,
		LastRecord: s.lastRecord,
		LastTicket: s.lastTicket,
	}
	for _, id := range slices.Sorted(maps.Keys(s.guests)) {
		out.Guests = append(out.Guests, savedGuest{*s.guests[id], s.guests[id].starts})
	}
	for _, k := range slices.SortedFunc(maps.Keys(s.sessions), compareSessionKeys) {
		sess := s.sessions[k]
		out.Sessions = append(out.Sessions, savedSession{*sess, minute(sess.seen), sess.restedAt, sess.letGo})
	}
	for _, k := range slices.SortedFunc(maps.Keys(s.instances), compareInstanceKeys) {
		out.Instances = append(out.Instances, savedInstance{k.guest, k.id, s.instances[k]})
	}
	for _, key := range slices.Sorted(maps.Keys(s.leases)) {
		out.Leases = append(out.Leases, s.leases[key]...)
	}
	for _, key := range slices.Sorted(maps.Keys(s.records)) {
		out.Records = append(out.Records, s.records[key]...)
	}
	for _, id := range slices.Sorted(maps.Keys(s.plans)) {
		out.Plans = append(out.Plans, s.plans[id])
	}
	for _, k := range slices.SortedFunc(maps.Keys(s.tasks), compareInstanceKeys) {
		out.Tasks = append(out.Tasks, s.tasks[k])
	}
	for _, key := range slices.Sorted(maps.Keys(s.waiters)) {
		ws := s.waiters[key]
		for _, w := range slices.SortedFunc(maps.Keys(ws), func(a, b waiter) int { return cmp.Or(cmp.Compare(a.guest, b.guest), cmp.Compare(a.inst, b.inst)) }) {
			out.Waits = append(out.Waits, savedWait{key, ws[w].path, w.guest, w.inst, ws[w].branch, minute(ws[w].at), ws[w].denied, ws[w].why, ws[w].told, ws[w].woken})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.inbox)) {
		for _, l := range s.inbox[id] {
			out.Letters = append(out.Letters, savedLetter{id, l.from.guest, l.from.id, l.sender, l.to, l.path, l.text, l.at, l.user})
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(s.roles), compareInstanceKeys) {
		r := savedRole{Role: *s.roles[k], Conversation: s.roles[k].conversation, Ticket: s.roles[k].ticket}
		r.Deadline = minute(r.Deadline)
		for _, f := range s.roles[k].work {
			r.Work = append(r.Work, savedWork{f, f.at})
		}
		out.Roles = append(out.Roles, r)
	}
	for _, k := range slices.SortedFunc(maps.Keys(s.released), compareInstanceKeys) {
		out.Released = append(out.Released, savedReleased{k.guest, k.id, s.released[k]})
	}
	for _, k := range slices.SortedFunc(maps.Keys(s.lanes), func(a, b laneKey) int { return cmp.Or(cmp.Compare(a.guest, b.guest), cmp.Compare(a.name, b.name)) }) {
		ln := savedLane{Guest: k.guest, Name: s.lanes[k].name}
		for _, u := range s.lanes[k].queue {
			ln.Queue = append(ln.Queue, savedLaneUser{u.ticket, u.by, u.what, u.first, u.hold, u.within, u.begun, u.since})
		}
		if last := s.lanes[k].last; last != nil {
			ln.Last = &savedLaneRun{*last, last.at}
		}
		out.Lanes = append(out.Lanes, ln)
	}
	for _, k := range slices.SortedFunc(maps.Keys(s.cursors), func(a, b cursorKey) int {
		return cmp.Or(cmp.Compare(a.guest, b.guest), cmp.Compare(a.channel, b.channel))
	}) {
		out.Cursors = append(out.Cursors, savedCursor{k.guest, k.channel, s.cursors[k]})
	}
	out.Events = slices.Collect(s.feed.after(0))
	return json.Marshal(out)
}

func compareInstanceKeys(a, b instanceKey) int {
	return cmp.Or(cmp.Compare(a.guest, b.guest), cmp.Compare(a.id, b.id))
}

// Load brings back what Save wrote. While nobody was there to answer, nobody
// could show signs of life either: agents that were at work or waited for a file
// get the grace period to do so, and commands in a lane their full time.
func Load(cfg Config, data []byte, now time.Time) (*State, error) {
	var in saved
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, fmt.Errorf("the saved state is damaged: %w", err)
	}
	if in.Format != savedFormat {
		return nil, fmt.Errorf("the saved state has format %d, and this mora reads %d", in.Format, savedFormat)
	}
	s := New(cfg)
	for _, g := range in.Guests {
		guest := g.Guest
		guest.starts = g.Starts
		s.guests[guest.ID] = &guest
	}
	unknown := func(id GuestID) bool { return s.guests[id] == nil }
	lost := func(what string, id GuestID) error {
		return fmt.Errorf("the saved state is damaged: %s of an unknown person %q", what, id)
	}
	for _, i := range in.Instances {
		if unknown(i.Guest) {
			return nil, lost("an agent", i.Guest)
		}
		s.instances[instanceKey{i.Guest, i.ID}] = i.Label
	}
	for _, v := range in.Sessions {
		if unknown(v.Guest) {
			return nil, lost("a conversation", v.Guest)
		}
		sess := v.Session
		sess.seen, sess.restedAt, sess.letGo = v.Seen, v.Rested, v.LetGo
		s.sessions[sessionKey{sess.Guest, sess.ID}] = &sess
		s.ensureInstance(sess.Guest, sess.Instance)
	}
	for _, l := range in.Leases {
		switch {
		case l == nil || l.Path.IsZero() || unknown(l.Owner):
			return nil, lost("a file", ownerOf(l))
		case s.shared(l.Path): // .mora.json lists it by now
			continue
		}
		if l.Sessions == nil {
			l.Sessions = map[SessionID]struct{}{}
		}
		if !l.Parked {
			l.Deadline = minTime(later(l.Deadline, now.Add(cfg.Grace)), l.GrantedAt.Add(cfg.MaxAge))
		}
		s.ensureInstance(l.Owner, l.Instance)
		s.leases[l.Path.Key()] = append(s.leases[l.Path.Key()], l)
	}
	for _, r := range in.Records {
		if r == nil || r.Path.IsZero() {
			return nil, lost("a change", "")
		}
		s.records[r.Path.Key()] = append(s.records[r.Path.Key()], r)
	}
	for _, p := range in.Plans {
		if p == nil || unknown(p.Guest) {
			return nil, lost("a plan", "")
		}
		s.plans[p.Guest] = p
	}
	for _, t := range in.Tasks {
		if t == nil || unknown(t.Guest) {
			return nil, lost("a task", "")
		}
		s.ensureInstance(t.Guest, t.Instance)
		s.tasks[instanceKey{t.Guest, t.Instance}] = t
	}
	for _, w := range in.Waits {
		p, err := pathkey.Parse(w.Key)
		if err != nil || unknown(w.Guest) {
			return nil, lost("a wait", w.Guest)
		}
		if s.shared(p) {
			continue
		}
		if s.waiters[w.Key] == nil {
			s.waiters[w.Key] = map[waiter]wait{}
		}
		if w.Path.IsZero() {
			w.Path, w.Denied = p, w.At
		}
		s.waiters[w.Key][waiter{w.Guest, w.Inst}] = wait{path: w.Path, branch: w.Branch, at: later(w.At, now.Add(cfg.Grace-cfg.WaiterTTL)), denied: w.Denied, why: w.Why, told: w.Told, woken: w.Woken}
	}
	if in.Stalemates != nil {
		s.stalemates = in.Stalemates
	}
	for _, l := range in.Letters {
		if unknown(l.Reader) {
			return nil, lost("a message", l.Reader)
		}
		s.ensureInstance(l.Reader, l.To)
		s.inbox[l.Reader] = append(s.inbox[l.Reader], letter{instanceKey{l.From, l.By}, l.Sender, l.To, l.Path, l.Text, l.At, l.User})
	}
	for _, v := range in.Roles {
		if unknown(v.Guest) || v.Instance == "" {
			return nil, lost("a role", v.Guest)
		}
		r := v.Role
		r.conversation, r.ticket = v.Conversation, v.Ticket
		for _, w := range v.Work {
			f := w.Finished
			f.at = w.At
			r.work = append(r.work, f)
		}
		s.ensureInstance(r.Guest, r.Instance)
		s.roles[instanceKey{r.Guest, r.Instance}] = &r
	}
	for _, r := range in.Released {
		if unknown(r.Guest) {
			return nil, lost("a release", r.Guest)
		}
		s.released[instanceKey{r.Guest, r.Inst}] = r.Files
	}
	for _, v := range in.Lanes {
		if unknown(v.Guest) {
			return nil, lost("a lane", v.Guest)
		}
		ln := &lane{name: v.Name}
		for _, u := range v.Queue {
			s.ensureInstance(v.Guest, u.By)
			ln.queue = append(ln.queue, &laneUser{ticket: u.Ticket, by: u.By, what: u.What, first: u.First, hold: u.Hold, within: u.Within, begun: u.Begun, since: u.Since, seen: now})
		}
		if v.Last != nil {
			last := v.Last.LaneRun
			last.at = v.Last.At
			ln.last = &last
		}
		s.lanes[laneKey{v.Guest, foldLane(v.Name)}] = ln
	}
	for _, c := range in.Cursors {
		if unknown(c.Guest) {
			return nil, lost("a reader", c.Guest)
		}
		s.cursors[cursorKey{c.Guest, c.Channel}] = c.Seq
	}
	s.feed.restore(in.Events, in.NextEvent)
	s.lastLease, s.lastRecord, s.lastTicket = in.LastLease, in.LastRecord, in.LastTicket
	s.advance(now)
	return s, nil
}

func ownerOf(l *Lease) GuestID {
	if l == nil {
		return ""
	}
	return l.Owner
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// restore fills an empty feed with events as they were, sequence numbers included.
func (f *feed) restore(events []Event, next uint64) {
	events = events[max(0, len(events)-len(f.buf)):]
	f.n = copy(f.buf, events)
	f.next = max(next, 1)
	for _, e := range events {
		if e.Actor != "" {
			f.perActor[e.Actor]++
		}
	}
}

// EndAgents ends the conversations of the guest's agents that gone reports, as
// if their windows had been closed. Nobody was there to hear of it when they were
// closed while the hub was down.
func (s *State) EndAgents(now time.Time, guest GuestID, gone func(InstanceID) bool) {
	s.advance(now)
	for _, k := range slices.SortedFunc(maps.Keys(s.sessions), compareSessionKeys) {
		sess := s.sessions[k]
		if k.guest == guest && sess.live() && sess.Instance != "" && gone(sess.Instance) {
			sess.EndedAt = now
		}
	}
	s.letRest(now, guest)
}
