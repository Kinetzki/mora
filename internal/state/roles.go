package state

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mora/internal/pathkey"
	"mora/internal/textsafe"
)

// Role is what one running agent of a guest is for, in its user's words: test
// runner, researcher, reviewer. Unlike a task it stays when the work changes,
// so other sessions know what they can ask of this one.
type Role struct {
	Guest    GuestID
	Instance InstanceID // never "": the developer has no role
	Name     string
	About    string // one line on it; "" when none was given
	ReadOnly bool   // its session changes no files, and only its user can lift that
	Watch    bool   // it starts on the work its user's other sessions finish
	Since    time.Time
	Deadline time.Time // a role that isn't read-only is dropped once its session has been silent this long

	conversation SessionID // the one it was given in; "" until a hook of that one calls in
	listener
}

// RoleRequest gives a running agent a role, in place of any it has.
type RoleRequest struct {
	Guest    GuestID
	Instance InstanceID
	Name     string
	About    string
	ReadOnly bool
	Watch    bool
}

// RoleInfo is one role as others see it.
type RoleInfo struct {
	Owner     GuestID
	Name      string
	Instance  string // the agent's label, such as "claude 2"
	Agent     string // which coding agent it is, as its hooks say, such as "claude"; "" when none has called in
	Role      string
	About     string
	ReadOnly  bool
	Watch     bool
	Listening bool // a command of this session waits for work right now
	Paused    bool // finished work starts it no more until Config.StartQuota allows it
	For       time.Duration
}

// SetRole records what an agent is for and returns the files it holds, which
// it has to let go of when the role is read-only. Setting the same role again
// changes nothing. A read-only role stays as it is for every agent: only the
// user can take it back, or an agent told to change nothing could tell itself
// otherwise.
func (s *State) SetRole(now time.Time, req RoleRequest) (holding []pathkey.Ref, err error) {
	s.advance(now)
	g, err := s.guest(req.Guest)
	if err != nil {
		return nil, err
	}
	if req.Instance == "" || !s.KnownInstance(g.ID, req.Instance) {
		return nil, fmt.Errorf("%w: a role belongs to an agent's session, and mora can't tell which one this is", ErrInvalidRequest)
	}
	name, err := s.roleName(req.Name)
	if err != nil {
		return nil, err
	}
	about := s.clean(req.About)
	k := instanceKey{g.ID, req.Instance}
	next := &Role{Guest: g.ID, Instance: req.Instance, Name: name, About: about, ReadOnly: req.ReadOnly, Watch: req.Watch, Since: now, Deadline: now.Add(s.cfg.MaxAge)}
	old := s.roles[k]
	same := old != nil && old.Name == name && old.About == about && old.ReadOnly == req.ReadOnly && old.Watch == req.Watch
	switch {
	case same:
		old.Deadline = next.Deadline
	case old != nil && old.ReadOnly:
		return nil, ErrRoleLocked
	case old != nil:
		next.conversation, next.listener = old.conversation, old.listener // the command that waits for work goes on
		if !next.Watch {
			next.work = nil
		}
	}
	if !same {
		s.roles[k] = next
		msg := fmt.Sprintf("%s is the %q now", s.agentName(k.guest, k.id), name)
		if about != "" {
			msg += ": " + about
		}
		s.emit(now, Event{Type: EventRoleUpdated, Actor: g.ID, ActorInstance: k.id, Message: msg})
	}
	if req.ReadOnly {
		s.EndWaits(k.guest, k.id) // it may not change what it was waiting for
	}
	for _, l := range s.leasesOf(g.ID) {
		if l.Instance == k.id && !l.Parked {
			holding = append(holding, l.Path)
		}
	}
	return holding, nil
}

// roleName cleans a role's name. It is what other sessions address messages
// to, so it can't be one that names a person or a session already.
func (s *State) roleName(name string) (string, error) {
	name = textsafe.Clean(name, 0)
	if n := utf8.RuneCountInString(name); n == 0 || n > s.cfg.MaxRoleNameLen {
		return "", fmt.Errorf("%w: a role's name has 1 to %d characters, and this one has %d", ErrInvalidRequest, s.cfg.MaxRoleNameLen, n)
	}
	taken := s.guestCalled(name) != nil
	program, number, _ := strings.Cut(name, " ")
	_, notNumber := strconv.Atoi(number)
	for k := range s.instances {
		taken = taken || strings.EqualFold(name, s.agentName(k.guest, k.id)) ||
			notNumber == nil && strings.EqualFold(program, instanceProgram(k.id)) // "claude 7" names a window, if not today then later
	}
	if taken {
		return "", fmt.Errorf("%w: %q names a person or a session here, so a role can't be called that", ErrInvalidRequest, name)
	}
	return name, nil
}

// DropRole takes a role away and says whose and which it was. An agent (by)
// drops its own, with session "", unless that is read-only. The developer (by
// "") names any of their sessions, by its label or by its role.
func (s *State) DropRole(now time.Time, guest GuestID, by InstanceID, session string) (RoleInfo, error) {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return RoleInfo{}, err
	}
	session = s.clean(session)
	k := instanceKey{guest, by}
	switch {
	case session != "":
		var err error
		if k, err = s.roleCalled(guest, session); err != nil {
			return RoleInfo{}, err
		}
	case by == "":
		return RoleInfo{}, fmt.Errorf("%w: name the session whose role to drop", ErrInvalidRequest)
	}
	r := s.roles[k]
	switch {
	case k.guest != guest || by != "" && k.id != by:
		return RoleInfo{}, ErrNotYourRole
	case r == nil:
		return RoleInfo{}, fmt.Errorf("%w: this session has no role", ErrUnknownRecord)
	case by != "" && r.ReadOnly:
		return RoleInfo{}, ErrRoleLocked
	}
	dropped := s.roleInfo(now, k)
	if by == "" {
		s.endRole(now, k, "", "", "its user dropped it") // no actor, or that user's own sessions wouldn't hear of it
	} else {
		s.endRole(now, k, guest, by, "")
	}
	return dropped, nil
}

// roleCalled finds the session with a role that name stands for: by its label,
// or by the role when only one of the guest's sessions has it.
func (s *State) roleCalled(guest GuestID, name string) (instanceKey, error) {
	var byRole []instanceKey
	for _, k := range s.roleKeys() {
		if strings.EqualFold(name, s.agentName(k.guest, k.id)) || k.guest == guest && strings.EqualFold(name, s.instances[k]) {
			return k, nil
		}
		if k.guest == guest && strings.EqualFold(name, s.roles[k].Name) {
			byRole = append(byRole, k)
		}
	}
	switch len(byRole) {
	case 0:
		return instanceKey{}, fmt.Errorf("%w: no session with a role is called %q", ErrUnknownRecord, name)
	case 1:
		return byRole[0], nil
	}
	return instanceKey{}, fmt.Errorf("%w: several sessions are the %q. Name one: %s", ErrInvalidRequest, name, s.sessionList(byRole))
}

// StartConversation notes that the conversation id starts in the guest's agent
// inst, for the reason its hook gives (source). A role is for the conversation
// it was given in, so another one ends it, be it new or an earlier one its user
// switched to. Call it before AgentActive hears of that conversation.
func (s *State) StartConversation(now time.Time, guest GuestID, inst InstanceID, id SessionID, source string) {
	s.advance(now)
	k := instanceKey{guest, inst}
	r := s.roles[k]
	switch {
	case r == nil:
	case source == "compact", // the same one, whatever its id is now
		source == "resume" && r.conversation == "",
		source != "clear" && r.conversation == id:
		r.conversation, r.Deadline = id, now.Add(s.cfg.MaxAge)
	default:
		s.endRole(now, k, guest, inst, "another conversation started there")
	}
}

func (s *State) endRole(now time.Time, k instanceKey, actor GuestID, inst InstanceID, why string) {
	r := s.roles[k]
	if r == nil {
		return
	}
	delete(s.roles, k)
	msg := fmt.Sprintf("%s is no longer the %q", s.agentName(k.guest, k.id), r.Name)
	if why != "" {
		msg += ": " + why
	}
	s.emit(now, Event{Type: EventRoleUpdated, Actor: actor, ActorInstance: inst, Message: msg})
}

// expireRoles drops the roles of sessions that fell silent, such as a window
// that crashed. A read-only one stays: lifting that is for its user to do.
func (s *State) expireRoles(now time.Time) {
	for _, k := range s.roleKeys() {
		if r := s.roles[k]; !r.ReadOnly && !now.Before(r.Deadline) {
			s.endRole(now, k, "", "", "its session did nothing for "+shortDur(s.cfg.MaxAge))
		}
	}
}

// moveRole hands a role on when the conversation it was given in now runs in
// another process.
func (s *State) moveRole(now time.Time, id SessionID, from, to instanceKey) {
	r := s.roles[from]
	if r == nil || r.conversation != "" && r.conversation != id {
		return
	}
	delete(s.roles, from)
	r.Instance = to.id
	s.roles[to] = r
	s.emit(now, Event{Type: EventRoleUpdated, Actor: to.guest, ActorInstance: to.id,
		Message: fmt.Sprintf("%s is the %q now: its conversation goes on there", s.agentName(to.guest, to.id), r.Name)})
}

// RoleOf returns the role of the guest's agent inst.
func (s *State) RoleOf(now time.Time, guest GuestID, inst InstanceID) (RoleInfo, bool) {
	s.advance(now)
	k := instanceKey{guest, inst}
	if s.roles[k] == nil {
		return RoleInfo{}, false
	}
	return s.roleInfo(now, k), true
}

// withRole lists the sessions from can reach by a role: its own user's, or
// else teammates'. A session that is still open goes before one that closed.
func (s *State) withRole(from instanceKey, name string) []instanceKey {
	var own, others []instanceKey
	for _, k := range s.roleKeys() {
		switch {
		case k == from || !strings.EqualFold(name, s.roles[k].Name):
		case k.guest == from.guest:
			own = append(own, k)
		default:
			others = append(others, k)
		}
	}
	fits := own
	if len(own) == 0 {
		fits = others
	}
	if open := slices.DeleteFunc(slices.Clone(fits), func(k instanceKey) bool { return !s.open(k) }); len(open) > 0 {
		return open
	}
	return fits
}

func (s *State) roleKeys() []instanceKey {
	keys := make([]instanceKey, 0, len(s.roles))
	for k := range s.roles {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b instanceKey) int {
		return cmp.Or(strings.Compare(s.name(a.guest), s.name(b.guest)), strings.Compare(s.instances[a], s.instances[b]), cmp.Compare(a.id, b.id))
	})
	return keys
}

func (s *State) roleInfos(now time.Time) []RoleInfo {
	out := make([]RoleInfo, 0, len(s.roles))
	for _, k := range s.roleKeys() {
		out = append(out, s.roleInfo(now, k))
	}
	return out
}

func (s *State) roleInfo(now time.Time, k instanceKey) RoleInfo {
	r := s.roles[k]
	info := RoleInfo{
		Owner:     k.guest,
		Name:      s.name(k.guest),
		Instance:  s.instances[k],
		Role:      r.Name,
		About:     r.About,
		ReadOnly:  r.ReadOnly,
		Watch:     r.Watch,
		Listening: s.listening(now, r),
		Paused:    r.Watch && s.startsUsedUp(now, s.guests[k.guest]),
		For:       now.Sub(r.Since),
	}
	for sk, sess := range s.sessions {
		if sk.guest == k.guest && sess.Instance == k.id && sess.Agent != "" {
			info.Agent = sess.Agent
		}
	}
	return info
}

// InstanceOf is the running agent the guest's conversation id was last heard
// from; "" when unknown.
func (s *State) InstanceOf(guest GuestID, id SessionID) InstanceID {
	if sess := s.sessions[sessionKey{guest, id}]; sess != nil {
		return sess.Instance
	}
	return ""
}

// HeldElsewhere reports whether another session than the guest's agent inst
// holds p: a teammate's, or another of the guest's agents.
func (s *State) HeldElsewhere(guest GuestID, inst InstanceID, p pathkey.Ref) bool {
	return slices.ContainsFunc(s.leases[p.Key()], func(l *Lease) bool { return l.Owner != guest || heldByOtherAgent(l, inst) })
}
