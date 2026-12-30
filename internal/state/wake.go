package state

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"mora/internal/pathkey"
)

// An agent that was denied a file and ended its turn does nothing until someone
// starts it. A command that its turn leaves behind asks here whether the file is
// free (Wake), and ends when it is, which starts the agent. An agent's wait is
// over when it knows that the file is free: it was started for it, read it in a
// notice, or took the file.

// atWork stands in State.wakers for an agent that needs no starting. No ticket
// is ever that high.
const atWork = ^uint64(0)

// WakeState is what the command that waits for an idle agent's files is told.
type WakeState string

const (
	WakeWaiting WakeState = "waiting"
	WakeReady   WakeState = "ready"
	WakeNone    WakeState = "none" // this command has nothing left to wait for
)

// WakeResult answers one Wake.
type WakeResult struct {
	State  WakeState
	Ticket uint64  // to send with the next Wake
	Freed  []Freed // set when State is WakeReady; the longest wait first
}

// Freed are files that one claim was denied, now that nothing blocks them.
type Freed struct {
	Files  []pathkey.Ref
	Why    string        // what the agent wants them for; "" when it didn't say
	Waited time.Duration // since they were denied
}

// Wake is one question of the command that waits for the files the guest's agent
// inst was denied. Ticket 0 is a new command, from the end of that agent's turn:
// it takes the place of an older one, and it only gets its ticket, so an answer
// that is lost on the way costs nothing. Files denied together are waited for
// together. Asking keeps the waits alive but no files: an agent that only waits
// isn't working on them.
func (s *State) Wake(now time.Time, guest GuestID, inst InstanceID, ticket uint64) (WakeResult, error) {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return WakeResult{}, err
	}
	k, me := instanceKey{guest, inst}, waiter{guest, inst}
	if ticket == 0 { // the turn it was started for is over
		s.endWaits(me, func(w wait) bool { return !w.woken.IsZero() })
	}
	held := map[int64]bool{} // by when the claim was denied
	var keys []string
	for _, key := range slices.Sorted(maps.Keys(s.waiters)) {
		w, waits := s.waiters[key][me]
		if !waits {
			continue
		}
		keys = append(keys, key)
		if s.blocked(key, me) || s.promised(now, key, me) || now.Before(w.asked.Add(s.cfg.ListenFor)) {
			held[w.denied.UnixNano()] = true
		}
	}
	current := s.wakers[k]
	switch {
	case !s.KnownInstance(guest, inst) || len(keys) == 0 || ticket != 0 && current != 0 && ticket != current:
		return WakeResult{State: WakeNone}, nil
	case ticket == 0:
		s.lastTicket++
		s.wakers[k] = s.lastTicket
	case current == 0: // the hub was started anew since it gave this ticket
		s.wakers[k] = ticket
	}
	res := WakeResult{State: WakeWaiting, Ticket: s.wakers[k]}
	freed := map[int64]*Freed{}
	for _, key := range keys {
		w := s.waiters[key][me]
		w.at = now
		if claim := w.denied.UnixNano(); ticket != 0 && !held[claim] {
			if w.woken.IsZero() {
				w.woken = now
			}
			f := freed[claim]
			if f == nil {
				f = &Freed{Waited: now.Sub(w.denied)}
				freed[claim] = f
			}
			f.Files, f.Why = append(f.Files, w.path), cmp.Or(f.Why, w.why)
		}
		s.waiters[key][me] = w
	}
	for _, claim := range slices.Sorted(maps.Keys(freed)) {
		res.State, res.Freed = WakeReady, append(res.Freed, *freed[claim])
	}
	return res, nil
}

// promised reports whether the file is another agent's for now, because that one
// was just started for it. Started together, all but one would find it taken.
func (s *State) promised(now time.Time, key string, me waiter) bool {
	for other, w := range s.waiters[key] {
		if other != me && !w.woken.IsZero() && now.Before(w.woken.Add(s.cfg.HeadStart)) {
			return true
		}
	}
	return false
}

// EndWake has the command that waits for the agent's files end when it next
// asks: the agent is at work again, or was closed.
func (s *State) EndWake(guest GuestID, inst InstanceID) {
	if s.KnownInstance(guest, inst) {
		s.wakers[instanceKey{guest, inst}] = atWork
	}
}

// EndWaits forgets what the agent waits for, because the conversation that was
// denied it is over.
func (s *State) EndWaits(guest GuestID, inst InstanceID) {
	s.endWaits(waiter{guest, inst}, func(wait) bool { return true })
}

func (s *State) endWaits(who waiter, which func(wait) bool) {
	for key, ws := range s.waiters {
		if w, waits := ws[who]; waits && which(w) {
			s.unwait(key, who)
		}
	}
}

// blocked reports whether anyone keeps w from the file.
func (s *State) blocked(key string, w waiter) bool {
	branch := cmp.Or(s.waiters[key][w].branch, s.guests[w.guest].LastBranch)
	_, blocking, _ := s.holdersOf(key, w.guest, w.inst, branch)
	return len(blocking) > 0
}
