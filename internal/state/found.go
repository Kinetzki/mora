package state

import (
	"fmt"
	"time"

	"mora/internal/pathkey"
)

// FoundReport names files that were found changed in the guest's clone, with no
// edit tool saying which agent did it: they changed while a shell command ran,
// or were modified before mora looked.
type FoundReport struct {
	Guest    GuestID
	Session  SessionID     // the conversation whose shell command ran meanwhile; "" when there was none
	Instance InstanceID    // its running agent, when known
	Ran      time.Duration // how long that command ran
	Agent    string
	Branch   string
	Tree     pathkey.Ref // as in ClaimRequest
	Paths    []pathkey.Ref
}

// FoundResult says what became of the files in a FoundReport.
type FoundResult struct {
	Paths []PathResult
	Sure  bool          // no other of the guest's agents was at work while the command ran
	Ask   []pathkey.Ref // files only the conversation itself can say it changed; each is asked about once
}

// ReportFound protects files that were found changed. A clone-wide look also
// sees what other agents, their background commands and open editors wrote, so a
// change counts as that of the agent whose command ran only when no other of the
// guest's agents was at work meanwhile. Otherwise the file is parked under
// nobody's name: teammates stay off it, and no session believes it is its own.
func (s *State) ReportFound(now time.Time, rep FoundReport) (FoundResult, error) {
	s.advance(now)
	g, err := s.guest(rep.Guest)
	if err != nil {
		return FoundResult{}, err
	}
	if rep.Session != "" && !validSessionID(rep.Session) {
		return FoundResult{}, ErrBadSessionID
	}
	if !validInstanceID(rep.Instance) {
		return FoundResult{}, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	paths, err := s.uniquePaths(rep.Paths)
	if err != nil {
		return FoundResult{}, err
	}
	branch, agent, since := s.useBranch(g, rep.Branch, rep.Tree), s.clean(rep.Agent), now.Add(-max(rep.Ran, 0))

	added := 0
	for _, p := range paths {
		if own, blocking, _ := s.holdersOf(p.Key(), g.ID, "", branch); own == nil && len(blocking) == 0 && !s.shared(p) {
			added++
		}
	}
	if s.leaseCount(g.ID)+added > s.cfg.MaxLeasesPerGuest {
		return FoundResult{}, ErrLeaseLimit
	}

	var res FoundResult
	var sess *Session
	by := takeOpts{tree: rep.Tree, agent: agent, edit: true, source: SourceAgent}
	if rep.Session != "" {
		sess = s.ensureSession(now, g, rep.Session, rep.Instance, agent)
		res.Sure = s.aloneSince(sess, since)
	}
	credited := res.Sure && !s.readOnly(instanceKey{g.ID, sess.Instance})
	if credited {
		by.session, by.instance = sess.ID, sess.Instance
	}

	var unclaimed []pathkey.Ref
	var taken []*Lease
	for _, p := range paths {
		if s.shared(p) {
			res.Paths = append(res.Paths, s.editShared(now, g, by.instance, branch, rep.Tree, p))
			continue
		}
		own, blocking, overlapping := s.holdersOf(p.Key(), g.ID, "", branch)
		pr := PathResult{Path: p, Outcome: OutcomeRenewed, Records: s.othersRecords(p.Key(), g.ID)}
		switch {
		case len(blocking) > 0:
			pr.Outcome, pr.Holders = OutcomeConflict, s.describe(now, blocking, g.ID)
			s.emitConflict(now, g, by.instance, p, blocking)
		case own != nil && !own.Parked && (sess == nil || own.Instance != sess.Instance):
			if !own.Edited { // or it goes on being held for the changes it has
				own.Edited, own.Tree = true, rep.Tree
			}
			s.renew(now, own)
		case own != nil && !own.Parked:
			_, _, pr.Warnings = s.take(now, g, p, branch, own, nil, takeOpts{session: sess.ID, instance: sess.Instance, tree: rep.Tree, agent: agent, edit: true, source: SourceAgent})
		case credited, own == nil && len(overlapping) > 0: // parked, a file would block the teammate who edits it on another branch
			if own == nil {
				pr.Outcome = OutcomeGranted
			}
			if len(overlapping) > 0 {
				pr.Outcome, pr.Holders = OutcomeCoLeased, s.describe(now, overlapping, g.ID)
			}
			var l *Lease
			var isNew bool
			if l, isNew, pr.Warnings = s.take(now, g, p, branch, own, overlapping, by); isNew {
				taken = append(taken, l)
			}
		case own == nil && s.releasedSince(p.Key(), g.ID, rep.Tree, since):
			// Whoever changed it gave it up while the command ran.
		default:
			if own == nil {
				pr.Outcome = OutcomeGranted
				own = s.parkUnclaimed(now, g, p, branch, rep.Tree, agent)
				unclaimed = append(unclaimed, p)
			}
			own.Deadline = now.Add(s.cfg.ParkedTTL)
			if sess == nil || s.readOnly(instanceKey{g.ID, sess.Instance}) {
				break
			}
			if _, asked := own.Sessions[sess.ID]; !asked {
				own.Sessions[sess.ID] = struct{}{}
				res.Ask = append(res.Ask, p)
			}
		}
		res.Paths = append(res.Paths, pr)
	}
	s.announce(now, taken)
	if len(unclaimed) > 0 {
		s.emitAbout(now, unclaimed, Event{Type: EventLeaseParked, Actor: g.ID, Message: fmt.Sprintf(
			"%s's clone has uncommitted changes in %s that no session has claimed. Until they are committed, released or unlocked, only %s's sessions can take them",
			g.Name, fileList(unclaimed), g.Name)})
	}
	return res, nil
}

// parkUnclaimed leases a changed file for the guest under no agent's name.
func (s *State) parkUnclaimed(now time.Time, g *Guest, p pathkey.Ref, branch string, tree pathkey.Ref, agent string) *Lease {
	s.lastLease++
	l := &Lease{
		ID:        s.lastLease,
		Path:      p,
		Owner:     g.ID,
		Agent:     agent,
		Branch:    branch,
		Intent:    autoIntent,
		Auto:      true,
		GrantedAt: now,
		Edited:    true,
		Tree:      tree,
		Parked:    true,
		Sessions:  map[SessionID]struct{}{},
	}
	s.leases[p.Key()] = append(s.leases[p.Key()], l)
	return l
}

// aloneSince reports whether, as far as the hub knows, no other of the guest's
// agents was at work since then.
func (s *State) aloneSince(sess *Session, since time.Time) bool {
	for k, other := range s.sessions {
		if k.guest != sess.Guest || other == sess || other.Instance != "" && other.Instance == sess.Instance {
			continue
		}
		if s.atWorkUntil(other).After(since) {
			return false
		}
	}
	return true
}

// atWorkUntil is when the conversation stopped working, which lies ahead while
// it does. One that never said it stopped, as after a crash, counts as at work
// for as long as an idle agent keeps its files.
func (s *State) atWorkUntil(sess *Session) time.Time {
	until := sess.seen.Add(s.cfg.ActiveTTL)
	for _, stopped := range []time.Time{sess.restedAt, sess.EndedAt} {
		if !stopped.IsZero() {
			until = minTime(until, stopped)
		}
	}
	return until
}

// releasedSince reports whether the guest gave the file up since then with
// changes in that work tree that aren't committed.
func (s *State) releasedSince(key string, guest GuestID, tree pathkey.Ref, since time.Time) bool {
	r := s.latestUncommitted(key, guest, tree)
	return r != nil && !r.At.Before(since)
}

func (s *State) readOnly(k instanceKey) bool {
	r := s.roles[k]
	return r != nil && r.ReadOnly
}

// askedAbout reports whether one of the guest's conversations in the agent inst
// was asked whether it changed l's file.
func (s *State) askedAbout(l *Lease, inst InstanceID) bool {
	for sid := range l.Sessions {
		if s.InstanceOf(l.Owner, sid) == inst {
			return true
		}
	}
	return false
}
