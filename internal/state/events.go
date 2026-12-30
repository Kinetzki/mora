package state

import (
	"iter"
	"slices"
	"time"

	"mora/internal/pathkey"
)

// EventType names what happened. The first four come from the original design.
type EventType string

const (
	EventLockAcquired     EventType = "LOCK_ACQUIRED"
	EventLockReleased     EventType = "LOCK_RELEASED"
	EventIntentUpdated    EventType = "INTENT_UPDATED"
	EventTaskStarted      EventType = "TASK_STARTED"
	EventConflictDetected EventType = "CONFLICT_DETECTED"
	EventLeaseExpired     EventType = "LEASE_EXPIRED"
	EventLeaseParked      EventType = "LEASE_PARKED"
	EventOverlapWarning   EventType = "OVERLAP_WARNING"
	EventChangeRecorded   EventType = "CHANGE_RECORDED"
	EventFileAvailable    EventType = "FILE_AVAILABLE"
	EventFileWanted       EventType = "FILE_WANTED"
	EventMessageSent      EventType = "MESSAGE_SENT"
	EventRoleUpdated      EventType = "ROLE_UPDATED"
	EventLaneRun          EventType = "LANE_RUN"
	EventGuestJoined      EventType = "GUEST_JOINED"
	EventGuestLeft        EventType = "GUEST_LEFT"
)

// Event is one entry in the session feed. Callers must not modify its slices.
type Event struct {
	Seq           uint64
	Type          EventType
	Actor         GuestID    // who caused it; empty for the hub's own expiry events
	ActorInstance InstanceID // which of the actor's running agents; empty for the developer
	Targets       []GuestID  // who should see it; empty means everyone
	Keys          []string   // path keys, for filtering
	Paths         []string   // the same paths as people see them
	Message       string
	At            time.Time
}

func (e *Event) visibleTo(g GuestID) bool {
	return len(e.Targets) == 0 || slices.Contains(e.Targets, g)
}

func (e *Event) touches(keys map[string]bool) bool {
	if len(keys) == 0 {
		return true
	}
	for _, k := range e.Keys {
		if keys[k] {
			return true
		}
	}
	return false
}

func (s *State) emit(now time.Time, e Event) {
	e.At = now
	s.feed.push(e)
}

// emitAbout is emit for an event about files.
func (s *State) emitAbout(now time.Time, files []pathkey.Ref, e Event) {
	for _, p := range files {
		e.Keys, e.Paths = append(e.Keys, p.Key()), append(e.Paths, p.Display())
	}
	s.emit(now, e)
}

// feed is a fixed-size ring of events. Each guest may only occupy a share of
// it, so one noisy or hostile guest can't push everyone else's events out.
// A guest at its share loses its own oldest event to each new one: dropping
// the new one instead would silence a busy guest for the rest of the session.
type feed struct {
	buf      []Event
	start    int // index of the oldest event
	n        int
	next     uint64 // sequence number of the next event; starts at 1
	perActor map[GuestID]int
	quota    int
}

func newFeed(size, quota int) *feed {
	return &feed{buf: make([]Event, max(size, 1)), next: 1, perActor: map[GuestID]int{}, quota: quota}
}

func (f *feed) lastSeq() uint64 { return f.next - 1 }

// firstSeq is the oldest sequence number still in the buffer.
func (f *feed) firstSeq() uint64 {
	if f.n == 0 {
		return f.next
	}
	return f.buf[f.start].Seq
}

func (f *feed) push(e Event) {
	if e.Actor != "" && f.quota > 0 && f.perActor[e.Actor] >= f.quota {
		f.dropOldestOf(e.Actor)
	}
	if f.n == len(f.buf) {
		f.forget(f.buf[f.start].Actor)
		f.buf[f.start] = Event{}
		f.start = (f.start + 1) % len(f.buf)
		f.n--
	}
	e.Seq = f.next
	f.next++
	f.buf[(f.start+f.n)%len(f.buf)] = e
	f.n++
	if e.Actor != "" {
		f.perActor[e.Actor]++
	}
}

// dropOldestOf removes actor's oldest buffered event and closes the gap, so
// the events left keep their order.
func (f *feed) dropOldestOf(actor GuestID) {
	at := func(i int) *Event { return &f.buf[(f.start+i)%len(f.buf)] }
	for i := range f.n {
		if at(i).Actor != actor {
			continue
		}
		for j := i; j < f.n-1; j++ {
			*at(j) = *at(j + 1)
		}
		*at(f.n - 1) = Event{}
		f.n--
		f.forget(actor)
		return
	}
}

func (f *feed) forget(actor GuestID) {
	if actor == "" {
		return
	}
	if f.perActor[actor]--; f.perActor[actor] <= 0 {
		delete(f.perActor, actor)
	}
}

// after yields the buffered events with a sequence number above seq, oldest first.
func (f *feed) after(seq uint64) iter.Seq[Event] {
	return func(yield func(Event) bool) {
		for i := range f.n {
			e := f.buf[(f.start+i)%len(f.buf)]
			if e.Seq > seq && !yield(e) {
				return
			}
		}
	}
}

type cursorKey struct {
	guest   GuestID
	channel string
}

// NoticeQuery asks for one channel's unread events. A guest has one channel
// per way in (MCP tools, CLI, each agent session), so two agent windows never
// consume each other's notices.
type NoticeQuery struct {
	Guest GuestID
	// Instance is the running agent reading, if known: it hears what the
	// guest's other agents do, though not what it or the developer did.
	Instance InstanceID
	Channel  string
	Paths    []pathkey.Ref // only events touching these paths; empty means all
	Peek     bool          // read without moving the cursor
	Limit    int           // 0 means no limit
	Except   []EventType   // what the caller tells the agent in some other way
}

// NoticeBatch is the result of Notices. Notices are hints: lease state in
// claim and hook responses is what decides allow or deny.
type NoticeBatch struct {
	Events []Event
	More   int  // matching events left out by Limit
	Gap    bool // events were lost to buffer overflow; re-read the board
	Except bool // something of the kinds in NoticeQuery.Except happened, or may have
}

// Notices returns events for one of a guest's channels, skipping the reader's
// own events (those come back in direct responses) and events targeted at
// others. One of the guest's agents does hear what their other agents did.
// Two kinds are left out, because the agent they concern is told directly: who
// waits for a file (TakeWanted) and messages (TakeMessages).
// A channel's first read starts it at the current end of the feed. An agent that
// reads here that a file is free waits for it no more.
func (s *State) Notices(now time.Time, q NoticeQuery) (NoticeBatch, error) {
	s.advance(now)
	g, err := s.guest(q.Guest)
	if err != nil {
		return NoticeBatch{}, err
	}
	ck := cursorKey{g.ID, q.Channel}
	cur, ok := s.cursors[ck]
	if !ok {
		s.cursors[ck] = s.feed.lastSeq()
		return NoticeBatch{}, nil
	}
	keys := make(map[string]bool, len(q.Paths))
	for _, p := range q.Paths {
		keys[p.Key()] = true
	}
	b := NoticeBatch{Gap: cur+1 < s.feed.firstSeq()}
	b.Except = b.Gap
	for e := range s.feed.after(cur) {
		own := e.Actor == g.ID && (e.ActorInstance == "" || e.ActorInstance == q.Instance)
		if own || e.Type == EventFileWanted || e.Type == EventMessageSent || !e.visibleTo(g.ID) || !e.touches(keys) {
			continue
		}
		if slices.Contains(q.Except, e.Type) {
			b.Except = true
			continue
		}
		if q.Limit > 0 && len(b.Events) >= q.Limit {
			b.More++
			continue
		}
		b.Events = append(b.Events, e)
	}
	if !q.Peek {
		s.cursors[ck] = s.feed.lastSeq()
	}
	me := waiter{g.ID, q.Instance}
	for _, e := range b.Events {
		for _, key := range e.Keys {
			// One it was started for stays its own to take until its turn ends.
			if w, waits := s.waiters[key][me]; e.Type == EventFileAvailable && waits && w.woken.IsZero() && !s.blocked(key, me) {
				s.unwait(key, me)
			}
		}
	}
	return b, nil
}

// Feed returns every event visible to the guest after seq, including their
// own, for activity views like mora watch. gap reports lost events.
func (s *State) Feed(now time.Time, guest GuestID, after uint64, limit int) (events []Event, gap bool, err error) {
	s.advance(now)
	g, err := s.guest(guest)
	if err != nil {
		return nil, false, err
	}
	for e := range s.feed.after(after) {
		if !e.visibleTo(g.ID) {
			continue
		}
		if limit > 0 && len(events) >= limit {
			break
		}
		events = append(events, e)
	}
	return events, after+1 < s.feed.firstSeq(), nil
}
