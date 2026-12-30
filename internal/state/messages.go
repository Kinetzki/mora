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
	Idle      bool   // it finished its turn, so it reads nothing until its user types there
}

// Message is what another session wrote, as the agent reading it sees it.
type Message struct {
	From string
	Own  bool   // it comes from another of the reader's user's own sessions
	User bool   // the reader's user wrote it themselves (Tell)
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
	user   bool // the user's own word, which is for this agent and for no other
}

// SendMessage leaves a message for another session, which reads it the next
// time it calls in. Only a session with a role that waits for work is started by
// one, and only by its own user's sessions (Listen). How much is sent
// isn't limited, only how much one session leaves unread with another.
func (s *State) SendMessage(now time.Time, req MessageRequest) ([]Recipient, error) {
	s.advance(now)
	g, err := s.guest(req.Guest)
	if err != nil {
		return nil, err
	}
	if !validInstanceID(req.Instance) {
		return nil, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	text, err := s.messageText(req.Text)
	if err != nil {
		return nil, err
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
	if err := s.mayMessage(from, to); err != nil {
		return nil, err
	}

	sent := make([]Recipient, 0, len(to))
	for _, k := range to {
		l := letter{from: from, sender: s.agentName(from.guest, from.id), to: k.id, path: req.HolderOf.Display(), text: text, at: now}
		s.inbox[k.guest] = append(s.inbox[k.guest], l)
		r := s.recipient(now, k, g.ID)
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

// messageText cleans what someone wrote. It is refused when it is too long, not
// cut short like an intent: the end can be the part that matters.
func (s *State) messageText(text string) (string, error) {
	text = textsafe.Clean(text, 0)
	if n := utf8.RuneCountInString(text); n == 0 || n > s.cfg.MaxMessageLen {
		return "", fmt.Errorf("%w: a message has 1 to %d characters, and this one has %d", ErrInvalidRequest, s.cfg.MaxMessageLen, n)
	}
	return text, nil
}

func (s *State) recipient(now time.Time, k instanceKey, from GuestID) Recipient {
	r := Recipient{Name: s.agentName(k.guest, k.id), Open: s.open(k), Own: k.guest == from, Idle: !s.restingSince(k).IsZero()}
	if role := s.roles[k]; role != nil {
		r.Role, r.Listening = role.Name, s.listening(now, role)
	}
	return r
}

// restingSince is when the last of k's open conversations finished its turn;
// zero while one is at work, or when none is open.
func (s *State) restingSince(k instanceKey) time.Time {
	var last time.Time
	for sk, sess := range s.sessions {
		if sk.guest != k.guest || sess.Instance != k.id || !sess.live() {
			continue
		}
		if sess.restedAt.IsZero() {
			return time.Time{}
		}
		if sess.restedAt.After(last) {
			last = sess.restedAt
		}
	}
	return last
}

// EveryoneOpen addresses all of the user's open sessions (Tell).
const EveryoneOpen = "all"

// Tell leaves what the user typed for their own sessions: for the one that to
// names, by its label or its role, or for all that are open. The caller has made
// sure that no agent is behind it, because a session follows it like a prompt.
func (s *State) Tell(now time.Time, guest GuestID, to, text string) ([]Recipient, error) {
	s.advance(now)
	g, err := s.guest(guest)
	if err != nil {
		return nil, err
	}
	if text, err = s.messageText(text); err != nil {
		return nil, err
	}
	user := instanceKey{guest: g.ID}
	var targets []instanceKey
	if strings.EqualFold(strings.TrimSpace(to), EveryoneOpen) {
		if targets = s.openSessions(g.ID, user); len(targets) == 0 {
			return nil, fmt.Errorf("%w: none of your sessions is open", ErrNoRecipient)
		}
	} else {
		if targets, err = s.sessionCalled(user, to); err != nil {
			return nil, err
		}
		if targets[0].guest != g.ID || !s.open(targets[0]) {
			return nil, fmt.Errorf("%w: %q is no open session of yours. There is: %s", ErrNoRecipient, to, s.sessionList(s.openSessions(g.ID, user)))
		}
	}
	for _, k := range targets {
		if unread := s.unreadBy(k); unread >= s.cfg.MaxInbox {
			return nil, fmt.Errorf("%w: %s has %d unread messages", ErrMessageLimit, s.agentName(k.guest, k.id), unread)
		}
	}
	told := make([]Recipient, 0, len(targets))
	names := make([]string, 0, len(targets))
	for _, k := range targets {
		s.inbox[k.guest] = append(s.inbox[k.guest], letter{from: user, sender: g.Name, to: k.id, text: text, at: now, user: true})
		told = append(told, s.recipient(now, k, g.ID))
		names = append(names, s.instances[k])
	}
	s.emit(now, Event{
		Type:    EventMessageSent,
		Actor:   g.ID,
		Targets: []GuestID{g.ID},
		Message: fmt.Sprintf("%s told %s: %s", g.Name, strings.Join(names, ", "), textsafe.Clean(text, 200)),
	})
	return told, nil
}

func (s *State) unreadBy(k instanceKey) int {
	n := 0
	for _, l := range s.inbox[k.guest] {
		if l.to == k.id {
			n++
		}
	}
	return n
}

// TakeMessages hands the guest's agent inst its unread messages, its user's own
// words first and then the oldest, as many as fit one reply
// (Config.MessagesPerReply and MaxReplyLen), and says how many it left. A
// message for another of the guest's agents waits for that one, but not for ever:
// once its conversation is gone, or it has left the message unread for
// Config.MessageWait, any other of their agents reads it. A window that crashed
// never says so, and its messages would be lost with nobody the wiser. The user's
// word never moves on.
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
	slices.SortStableFunc(s.inbox[guest], func(a, b letter) int {
		switch {
		case a.user == b.user:
			return 0
		case a.user:
			return -1
		}
		return 1
	})
	for _, l := range s.inbox[guest] {
		if ownOnly && l.from.guest != guest {
			kept = append(kept, l)
			continue
		}
		due := l.to == "" || l.to == inst
		if !due && !l.user && l.from != (instanceKey{guest, inst}) { // what it sent itself isn't news to it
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
		m := Message{From: l.sender, Own: l.from.guest == guest, User: l.user, Path: l.path, Text: l.text, Age: now.Sub(l.at)}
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

// mayMessage checks that each of to has room for one more message from from,
// before any is sent. The caps are per session, not per person: someone who
// runs five leaves a lot of messages between them.
func (s *State) mayMessage(from instanceKey, to []instanceKey) error {
	for _, k := range to {
		unread, yours := 0, 0
		for _, l := range s.inbox[k.guest] {
			if l.to != k.id {
				continue
			}
			unread++
			if l.from == from {
				yours++
			}
		}
		if unread >= s.cfg.MaxInbox || yours >= s.cfg.MaxInboxPerSender {
			return fmt.Errorf("%w: %s has %d unread messages, %d of them from you. Wait until they are read, or tell your user",
				ErrMessageLimit, s.agentName(k.guest, k.id), unread, yours)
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

// dropUserWord forgets what the user told an agent that is gone. What a user
// allows one session to do is not for another to act on.
func (s *State) dropUserWord(k instanceKey) {
	left := slices.DeleteFunc(s.inbox[k.guest], func(l letter) bool { return l.user && l.to == k.id })
	if len(left) == 0 {
		delete(s.inbox, k.guest)
	} else {
		s.inbox[k.guest] = left
	}
}
