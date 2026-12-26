package state

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"mora/internal/pathkey"
	"mora/internal/textsafe"
)

// MessageRequest is a message for another agent session: the one To names, or
// whoever holds HolderOf. Exactly one of the two is set.
type MessageRequest struct {
	Guest    GuestID
	Instance InstanceID // the running agent that sends it; "" for the developer
	To       string     // "bob (claude 1)", "bob", "claude 2" for another of the sender's own agents, or a role such as "test runner"
	HolderOf pathkey.Ref
	Text     string
}

// Recipient says where a message went.
type Recipient struct {
	Name      string // "bob (claude 1)", or "bob" when it is for whichever of their agents calls in next
	Open      bool   // a conversation is open there; otherwise the person's next session reads it
	Role      string // what that session is for; "" when it has no role
	Own       bool   // it is another of the sender's own sessions
	Listening bool   // it waits for work, so a message from one of its user's own sessions starts it
}

// Message is what another session wrote, as the agent reading it sees it.
type Message struct {
	From string
	Own  bool   // it comes from another of the reader's user's own sessions
	For  string // the reader's fellow agent it was meant for, such as "claude 2"; "" when that is the reader
	Path string // the file, when it was sent to whoever holds it
	Text string
	Age  time.Duration
}

// letter is a message nobody has read yet.
type letter struct {
	from   instanceKey
	sender string     // from's name when it was sent: they may have left by the time it is read
	to     InstanceID // "" means whichever of the guest's agents calls in next
	path   string
	text   string
	at     time.Time
}

// SendMessage leaves a message for another session, which reads it the next
// time it calls in. Only a session with a role that waits for work is started by
// one, and only by its own user's sessions (Listen). What waits in an inbox is
// capped, and so is what one guest's sessions send over time. Two agents that
// keep answering each other would otherwise use up both people's allowance.
func (s *State) SendMessage(now time.Time, req MessageRequest) ([]Recipient, error) {
	s.advance(now)
	g, err := s.guest(req.Guest)
	if err != nil {
		return nil, err
	}
	if !validInstanceID(req.Instance) {
		return nil, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	// Refused, not cut short like an intent: the end can be the part that matters.
	text := textsafe.Clean(req.Text, 0)
	if n := utf8.RuneCountInString(text); n == 0 || n > s.cfg.MaxMessageLen {
		return nil, fmt.Errorf("%w: a message has 1 to %d characters, and this one has %d", ErrInvalidRequest, s.cfg.MaxMessageLen, n)
	}
	s.ensureInstance(g.ID, req.Instance)
	from := instanceKey{g.ID, req.Instance}
	var to []instanceKey
	switch {
	case (req.To == "") == req.HolderOf.IsZero():
		return nil, fmt.Errorf("%w: give either the session a message is for or the file whose holder it is for", ErrInvalidRequest)
	case req.To != "":
		to, err = s.sessionCalled(from, req.To)
	default:
		to, err = s.otherHolders(from, req.HolderOf)
	}
	if err != nil {
		return nil, err
	}
	if err := s.mayMessage(now, g, to); err != nil {
		return nil, err
	}

	sent := make([]Recipient, 0, len(to))
	for _, k := range to {
		l := letter{from: from, sender: s.agentName(from.guest, from.id), to: k.id, path: req.HolderOf.Display(), text: text, at: now}
		s.inbox[k.guest] = append(s.inbox[k.guest], l)
		g.sent = append(g.sent, now)
		r := Recipient{Name: s.agentName(k.guest, k.id), Open: s.open(k), Own: k.guest == g.ID}
		if role := s.roles[k]; role != nil {
			r.Role, r.Listening = role.Name, s.listening(now, role)
		}
		sent = append(sent, r)
		s.emit(now, Event{
			Type:          EventMessageSent,
			Actor:         g.ID,
			ActorInstance: req.Instance,
			Targets:       []GuestID{g.ID, k.guest},
			Message:       fmt.Sprintf("%s to %s: %s", l.sender, r.Name, textsafe.Clean(text, 200)),
		})
	}
	return sent, nil
}

// TakeMessages hands the guest's agent inst its unread messages, oldest first
// and as many as fit one reply (Config.MessagesPerReply and MaxReplyLen), and
// says how many it left. A message for another of the guest's agents waits for
// that one, but not for ever: once its conversation is gone, or it has left the
// message unread for Config.MessageWait, any other of their agents reads it. A
// window that crashed never says so, and its messages would be lost with nobody
// the wiser.
func (s *State) TakeMessages(now time.Time, guest GuestID, inst InstanceID) (msgs []Message, left int) {
	return s.takeMessages(now, guest, inst, false)
}

// TakeOwnMessages is TakeMessages without what teammates sent. That stays
// unread, for a session that may be running with its user away.
func (s *State) TakeOwnMessages(now time.Time, guest GuestID, inst InstanceID) (msgs []Message, left int) {
	return s.takeMessages(now, guest, inst, true)
}

func (s *State) takeMessages(now time.Time, guest GuestID, inst InstanceID, ownOnly bool) (msgs []Message, left int) {
	s.advance(now)
	var kept []letter
	size := 0
	for _, l := range s.inbox[guest] {
		if ownOnly && l.from.guest != guest {
			kept = append(kept, l)
			continue
		}
		due := l.to == "" || l.to == inst
		if !due && l.from != (instanceKey{guest, inst}) { // what it sent itself isn't news to it
			due = !s.instanceActive(guest, l.to) || !now.Before(l.at.Add(s.cfg.MessageWait))
		}
		if !due {
			kept = append(kept, l)
			continue
		}
		size += utf8.RuneCountInString(l.text)
		if len(msgs) == s.cfg.MessagesPerReply || len(msgs) > 0 && size > s.cfg.MaxReplyLen { // size stays over, so a later short one doesn't overtake it
			kept = append(kept, l)
			left++
			continue
		}
		m := Message{From: l.sender, Own: l.from.guest == guest, Path: l.path, Text: l.text, Age: now.Sub(l.at)}
		if l.to != inst {
			m.For = s.instances[instanceKey{guest, l.to}]
		}
		msgs = append(msgs, m)
	}
	if len(kept) == 0 {
		delete(s.inbox, guest)
	} else {
		s.inbox[guest] = kept
	}
	return msgs, left
}

// mayMessage checks the caps for one message to each of to, before any is sent.
func (s *State) mayMessage(now time.Time, g *Guest, to []instanceKey) error {
	g.sent = slices.DeleteFunc(g.sent, func(at time.Time) bool { return !now.Before(at.Add(s.cfg.MessageWindow)) })
	if len(g.sent)+len(to) > s.cfg.MessageQuota {
		return fmt.Errorf("%w: your sessions have sent %d in the last %s, and %d is the most, so that agents don't keep answering each other. Tell your user if it can't wait",
			ErrMessageLimit, len(g.sent), shortDur(s.cfg.MessageWindow), s.cfg.MessageQuota)
	}
	for _, k := range to {
		unread, yours := len(s.inbox[k.guest]), 0
		for _, l := range s.inbox[k.guest] {
			if l.from.guest == g.ID {
				yours++
			}
		}
		if unread >= s.cfg.MaxInbox || yours >= s.cfg.MaxInboxPerSender {
			return fmt.Errorf("%w: %s has %d unread messages, %d of them from you. Wait until they are read, or tell your user",
				ErrMessageLimit, s.name(k.guest), unread, yours)
		}
	}
	return nil
}

// askedByOwn reports whether another of the guest's sessions left a message for
// their agent inst.
func (s *State) askedByOwn(guest GuestID, inst InstanceID) bool {
	return slices.ContainsFunc(s.inbox[guest], func(l letter) bool { return l.from.guest == guest && l.to == inst })
}

// sessionCalled finds who a message is for by name: a session's, as the board
// shows it, or a person's, which stands for their one open session. With none
// open the message is for whichever they start next. A name that is neither
// may be a session's role.
func (s *State) sessionCalled(from instanceKey, name string) ([]instanceKey, error) {
	name = s.clean(name)
	var fits []instanceKey
	for k, label := range s.instances {
		if strings.EqualFold(name, s.agentName(k.guest, k.id)) || k.guest == from.guest && strings.EqualFold(name, label) {
			fits = append(fits, k)
		}
	}
	if g := s.guestCalled(name); g != nil && len(fits) == 0 {
		fits = s.openSessions(g.ID, from)
		if len(fits) == 0 && g.ID != from.guest {
			return []instanceKey{{guest: g.ID}}, nil
		}
	} else if len(fits) == 0 {
		if fits = s.withRole(from, name); len(fits) > 1 {
			return nil, fmt.Errorf("%w: several sessions are the %q. Name one: %s", ErrNoRecipient, name, s.sessionList(fits))
		}
	}
	switch {
	case len(fits) > 1:
		return nil, fmt.Errorf("%w: %s has several sessions open. Name one: %s", ErrNoRecipient, name, s.sessionList(fits))
	case len(fits) == 0 || fits[0] == from:
		return nil, fmt.Errorf("%w: no other session here is called %q. There is: %s", ErrNoRecipient, name, s.sessionList(s.everyoneBut(from)))
	}
	return fits, nil
}

// otherHolders lists who holds p besides the sender. Nobody works on a parked
// file any more, so its owner's next session is told, whichever that is.
func (s *State) otherHolders(from instanceKey, p pathkey.Ref) ([]instanceKey, error) {
	if s.shared(p) {
		return nil, fmt.Errorf("%w: %s is a shared file, so nobody holds it", ErrNoRecipient, p)
	}
	var to []instanceKey
	leases := s.leases[p.Key()]
	for _, l := range leases {
		switch {
		case l.Owner == from.guest && !heldByOtherAgent(l, from.id):
		case l.Parked:
			to = append(to, instanceKey{guest: l.Owner})
		default:
			to = append(to, instanceKey{l.Owner, l.Instance})
		}
	}
	switch {
	case len(leases) == 0:
		return nil, fmt.Errorf("%w: nobody holds %s right now", ErrNoRecipient, p)
	case len(to) == 0:
		return nil, fmt.Errorf("%w: you hold %s yourself", ErrNoRecipient, p)
	}
	return to, nil
}

// open reports whether k has a live conversation; with no agent named, whether
// any of the guest's agents has.
func (s *State) open(k instanceKey) bool {
	for sk, sess := range s.sessions {
		if sk.guest == k.guest && (k.id == "" || sess.Instance == k.id) && sess.live() {
			return true
		}
	}
	return false
}

// openSessions lists the guest's agents that have a live conversation, except
// one, by label.
func (s *State) openSessions(guest GuestID, except instanceKey) []instanceKey {
	var out []instanceKey
	for k := range s.instances {
		if k.guest == guest && k != except && s.open(k) {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b instanceKey) int { return strings.Compare(s.instances[a], s.instances[b]) })
	return out
}

// everyoneBut lists who from can message: every open session, and the people
// who have none.
func (s *State) everyoneBut(from instanceKey) []instanceKey {
	var out []instanceKey
	for _, g := range s.Guests() {
		open := s.openSessions(g.ID, from)
		if len(open) == 0 && g.ID != from.guest {
			open = []instanceKey{{guest: g.ID}}
		}
		out = append(out, open...)
	}
	return out
}

// sessionList names sessions the way To takes them, each with its role and task.
func (s *State) sessionList(ks []instanceKey) string {
	if len(ks) == 0 {
		return "nobody else"
	}
	const most = 20
	var names []string
	for _, k := range ks[:min(len(ks), most)] {
		name := s.agentName(k.guest, k.id)
		if r := s.roles[k]; r != nil {
			name += fmt.Sprintf(", the %q", r.Name)
		}
		if task := s.TaskOf(k.guest, k.id); task != "" {
			name += fmt.Sprintf(", working on %q", textsafe.Clean(task, 80))
		}
		names = append(names, name)
	}
	if more := len(ks) - most; more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(names, "; ")
}
