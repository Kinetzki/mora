package state

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"mora/internal/pathkey"
	"mora/internal/textsafe"
)

// ReleaseRequest ends leases. It serves release_scope, mora agent release and
// the host's mora unlock (Force).
type ReleaseRequest struct {
	Guest GuestID
	// Instance is the running agent asking. It can't release leases another
	// of the guest's agents holds; empty (the developer) releases any.
	Instance InstanceID
	Paths    []pathkey.Ref
	All      bool // every lease that agent holds, or for the developer every one someone works on; Paths is ignored
	Summary  string
	Force    bool // host only: release whoever holds Paths
}

// ReleaseResult lists what a release did. Uncommitted and Unpushed name the
// released files whose changes teammates can't get yet, so the releasing
// agent can be told to commit and push.
type ReleaseResult struct {
	Released    []pathkey.Ref // leases that ended
	Recorded    []pathkey.Ref // change records written without a lease (late release)
	Uncommitted []pathkey.Ref // edited and not committed
	Unpushed    []pathkey.Ref // committed during the lease, not seen pushed
}

// Release ends the guest's leases on the paths and writes change records.
// Releasing a path the guest doesn't hold changes nothing, unless a summary
// is given: then the change is still recorded, because the lease may have
// expired and passed to someone who needs to know.
func (s *State) Release(now time.Time, req ReleaseRequest) (ReleaseResult, error) {
	s.advance(now)
	g, err := s.guest(req.Guest)
	if err != nil {
		return ReleaseResult{}, err
	}
	if req.Force && !g.Admin {
		return ReleaseResult{}, ErrNotAdmin
	}
	if !validInstanceID(req.Instance) {
		return ReleaseResult{}, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	var paths []pathkey.Ref
	if req.All {
		// The guest's own leases: already distinct, and bounded by the lease
		// limit rather than the per-call cap on what a caller may send.
		// What nobody has claimed, or another agent left, goes only by name: its
		// uncommitted changes would lose their protection unnoticed.
		for _, l := range s.leasesOf(g.ID) {
			if req.Instance == "" && !l.Parked || req.Instance != "" && l.Instance == req.Instance {
				paths = append(paths, l.Path)
			}
		}
		if len(paths) == 0 {
			return ReleaseResult{}, nil
		}
	} else if paths, err = s.uniquePaths(req.Paths); err != nil {
		return ReleaseResult{}, err
	}
	summary := s.clean(req.Summary)

	var res ReleaseResult
	done := map[instanceKey][]*Lease{} // by the agent that held the file, whoever released it
	for _, p := range paths {
		if req.Force {
			for _, l := range s.leases[p.Key()] {
				if l.Edited || summary != "" {
					s.recordRelease(now, l, summary)
				}
				by := instanceKey{l.Owner, l.Instance}
				done[by] = append(done[by], l)
				res.Released = append(res.Released, p)
			}
			continue
		}
		l := s.ownLease(p.Key(), g.ID)
		if l != nil && heldByOtherAgent(l, req.Instance) {
			continue // another of the guest's agents is working on it
		}
		if l != nil {
			if l.Edited || summary != "" {
				s.recordRelease(now, l, summary)
			}
			res.Released = append(res.Released, p)
			by := instanceKey{g.ID, cmp.Or(l.Instance, req.Instance)}
			done[by] = append(done[by], l)
			if l.Edited {
				res.Uncommitted = append(res.Uncommitted, p)
			} else if r := s.latestRecord(p.Key(), g.ID, l.GrantedAt); r != nil && r.Commit != "" && !r.Pushed {
				res.Unpushed = append(res.Unpushed, p)
			}
			continue
		}
		if summary != "" {
			s.recordLate(now, g, req.Instance, p, summary)
			res.Recorded = append(res.Recorded, p)
		}
	}
	for _, by := range slices.SortedFunc(maps.Keys(done), compareInstanceKeys) {
		files := refsOf(done[by])
		who := s.agentName(by.guest, by.id)
		msg := fmt.Sprintf("%s released %s", who, fileList(files))
		if req.Force {
			msg = fmt.Sprintf("host %s force-released %s from %s", g.Name, fileList(files), who)
		}
		if summary != "" {
			msg += ": " + summary
		}
		s.end(now, done[by], Event{Type: EventLockReleased, Actor: g.ID, ActorInstance: req.Instance, Message: msg})
		if !req.Force {
			s.letGoOf(now, by, files, Finished{Summary: summary})
		}
	}
	return res, nil
}

// recordRelease writes or updates the change record for work done under l.
// If the work was already committed and nothing changed since, the commit's
// record just gains the summary; new uncommitted edits get a new record.
func (s *State) recordRelease(now time.Time, l *Lease, summary string) {
	if r := s.latestRecord(l.Path.Key(), l.Owner, l.GrantedAt); r != nil && (r.Commit == "" || !l.Edited) {
		if summary != "" {
			r.Summary = summary
		}
		if l.Diffstat != "" {
			r.Diffstat = l.Diffstat
		}
		r.Branch, r.At = l.Branch, now
		return
	}
	s.addRecord(now, &Record{
		Path:     l.Path,
		Guest:    l.Owner,
		Branch:   l.Branch,
		Tree:     l.Tree,
		Summary:  cmp.Or(summary, l.declaredIntent()),
		Diffstat: l.Diffstat,
	})
}

func (s *State) recordLate(now time.Time, g *Guest, inst InstanceID, p pathkey.Ref, summary string) {
	if r := s.latestRecord(p.Key(), g.ID, time.Time{}); r != nil {
		r.Summary, r.At = summary, now
	} else {
		s.addRecord(now, &Record{Path: p, Guest: g.ID, Branch: g.LastBranch, Summary: summary})
	}
	msg := fmt.Sprintf("%s recorded a change to %s after their lease ended: %s", s.agentName(g.ID, inst), p, summary)
	if s.shared(p) { // it never had a lease
		msg = fmt.Sprintf("%s changed %s: %s", s.agentName(g.ID, inst), p, summary)
	}
	s.emit(now, Event{
		Type:          EventChangeRecorded,
		Actor:         g.ID,
		ActorInstance: inst,
		Keys:          []string{p.Key()},
		Paths:         []string{p.Display()},
		Message:       msg,
	})
}

func (s *State) addRecord(now time.Time, r *Record) {
	s.lastRecord++
	r.ID, r.At, r.Name = s.lastRecord, now, s.name(r.Guest)
	key := r.Path.Key()
	rs := append(s.records[key], r)
	if over := len(rs) - s.cfg.MaxRecordsPerPath; over > 0 {
		rs = slices.Delete(rs, 0, over)
	}
	s.records[key] = rs
}

// latestRecord returns the guest's newest unsettled record on key written at
// or after since.
func (s *State) latestRecord(key string, guest GuestID, since time.Time) *Record {
	rs := s.records[key]
	for i := len(rs) - 1; i >= 0; i-- {
		if r := rs[i]; r.Guest == guest && !r.Settled && !r.At.Before(since) {
			return r
		}
	}
	return nil
}

// othersRecords returns copies of other guests' unsettled records on key,
// newest first, for the caller's stale-base check.
func (s *State) othersRecords(key string, guest GuestID) []Record {
	const keep = 3
	var out []Record
	rs := s.records[key]
	for i := len(rs) - 1; i >= 0 && len(out) < keep; i-- {
		if r := rs[i]; r.Guest != guest && !r.Settled {
			out = append(out, *r)
		}
	}
	return out
}

// CommitFile is one file in a commit, with its version (blob id) in it.
type CommitFile struct {
	Path pathkey.Ref
	Blob string
}

// CommitRequest comes from the post-commit git hook.
type CommitRequest struct {
	Guest    GuestID
	Instance InstanceID // the running agent that ran git; "" for the developer
	Sha      string
	Branch   string
	Tree     pathkey.Ref // the linked work tree it was made in; zero for the clone itself
	Files    []CommitFile
}

// Commit attaches a commit to the guest's change records. A committed file is
// no longer uncommitted work, so parked leases end, and so do agent leases
// with no live session: the work is now something others can fetch. An agent that
// has finished its turn keeps the rest of its grace period. Leases a
// person or shell-only agent took with mora agent claim stay until released, and
// so does one for changes in another work tree, which this commit doesn't have.
func (s *State) Commit(now time.Time, req CommitRequest) ([]pathkey.Ref, error) {
	s.advance(now)
	g, err := s.guest(req.Guest)
	if err != nil {
		return nil, err
	}
	if !validInstanceID(req.Instance) {
		return nil, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	if !validObjectID(req.Sha) {
		return nil, ErrBadObjectID
	}
	if len(req.Files) == 0 {
		return nil, ErrNoPaths
	}
	if len(req.Files) > s.cfg.MaxPathsPerCall {
		return nil, ErrTooManyPaths
	}
	files := make([]CommitFile, 0, len(req.Files))
	seen := make(map[string]bool, len(req.Files))
	for _, f := range req.Files {
		if f.Path.IsZero() {
			return nil, fmt.Errorf("%w: zero path", ErrInvalidRequest)
		}
		if f.Blob != "" && !validObjectID(f.Blob) {
			return nil, ErrBadObjectID
		}
		if !seen[f.Path.Key()] {
			seen[f.Path.Key()] = true
			files = append(files, f)
		}
	}
	branch := s.useBranch(g, req.Branch, req.Tree)

	var done []*Lease
	refs := make([]pathkey.Ref, 0, len(files))
	names := make([]string, 0, len(files))
	for _, f := range files {
		refs, names = append(refs, f.Path), append(names, f.Path.Display())
		l := s.ownLease(f.Path.Key(), g.ID)
		if l != nil && l.Edited && !sameTree(l.Tree, req.Tree) {
			l = nil
		}
		r := s.latestUncommitted(f.Path.Key(), g.ID, req.Tree)
		if r == nil {
			r := &Record{Path: f.Path, Guest: g.ID, Branch: branch, Commit: req.Sha, Blob: f.Blob}
			if l != nil {
				r.Summary, r.Diffstat = l.declaredIntent(), l.Diffstat
			}
			s.addRecord(now, r)
		}
		for ; r != nil; r = s.latestUncommitted(f.Path.Key(), g.ID, req.Tree) { // each session that changed the file left one
			r.Commit, r.Blob, r.Branch, r.At = req.Sha, f.Blob, branch, now
		}
		if l == nil {
			continue
		}
		l.Edited = false
		// In a shared clone one agent's commit can sweep up another's files;
		// a lease whose agent is still working stays with it.
		if l.Parked || (l.Source == SourceAgent && !s.agentLive(l)) {
			done = append(done, l)
		}
	}
	who, sha := s.agentName(g.ID, req.Instance), shortSHA(req.Sha)
	released := refsOf(done)
	if len(done) > 0 {
		s.end(now, done, Event{Type: EventLockReleased, Actor: g.ID, ActorInstance: req.Instance,
			Message: fmt.Sprintf("%s committed %s, which frees %s", who, sha, fileList(released))})
	}
	s.emitAbout(now, refs, Event{Type: EventChangeRecorded, Actor: g.ID, ActorInstance: req.Instance,
		Message: fmt.Sprintf("%s committed %s on %s (%s)", who, sha, branchLabel(branch), fileCount(len(refs)))})
	s.finish(now, instanceKey{g.ID, req.Instance}, Finished{Files: names, Commit: sha})
	return released, nil
}

func (s *State) latestUncommitted(key string, guest GuestID, tree pathkey.Ref) *Record {
	rs := s.records[key]
	for i := len(rs) - 1; i >= 0; i-- {
		if r := rs[i]; r.Guest == guest && !r.Settled && r.Commit == "" && sameTree(r.Tree, tree) {
			return r
		}
	}
	return nil
}

// MarkPushed flags the guest's records for the given commits as pushed. It
// returns how many records changed.
func (s *State) MarkPushed(now time.Time, guest GuestID, shas []string) (int, error) {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return 0, err
	}
	set := make(map[string]bool, len(shas))
	for _, sha := range shas {
		if !validObjectID(sha) {
			return 0, ErrBadObjectID
		}
		set[sha] = true
	}
	n := 0
	for _, rs := range s.records {
		for _, r := range rs {
			if r.Guest == guest && !r.Pushed && set[r.Commit] {
				r.Pushed = true
				n++
			}
		}
	}
	return n, nil
}

// Settle marks change records as having reached the integration branch, so
// nobody gets warned about them again. Any guest may report it; repeats and
// ids of records already pruned are harmless. It returns how many it settled.
func (s *State) Settle(now time.Time, guest GuestID, recordIDs []uint64) (int, error) {
	s.advance(now)
	if _, err := s.guest(guest); err != nil {
		return 0, err
	}
	if len(recordIDs) > s.cfg.MaxPathsPerCall {
		return 0, ErrTooManyPaths
	}
	n := 0
	for _, rs := range s.records {
		for _, r := range rs {
			if !r.Settled && slices.Contains(recordIDs, r.ID) {
				r.Settled = true
				n++
			}
		}
	}
	return n, nil
}

// OthersRecords returns other guests' unsettled change records on p, newest
// first: what the guest should know before building on the file.
func (s *State) OthersRecords(now time.Time, p pathkey.Ref, guest GuestID) []Record {
	s.advance(now)
	return s.othersRecords(p.Key(), guest)
}

// Snapshot is a guest's view of which files are modified relative to HEAD in
// one work tree of their clone, sent at turn end and after a merge. Clients truncate
// Dirty to Config.MaxPathsPerCall and then set Complete to false.
type Snapshot struct {
	Guest    GuestID
	Tree     pathkey.Ref // as in CommitRequest
	Dirty    []pathkey.Ref
	Diffstat map[string]string // by path key, such as "+12 -3"
	Complete bool              // false when Dirty was truncated; then nothing is marked clean
}

// ReportSnapshot updates which of the guest's leases cover uncommitted work.
// A parked lease whose file is clean again ends: the change was undone, or is
// in a commit that didn't list the file, as a merge doesn't list what it only
// brought in.
func (s *State) ReportSnapshot(now time.Time, snap Snapshot) error {
	s.advance(now)
	g, err := s.guest(snap.Guest)
	if err != nil {
		return err
	}
	if len(snap.Dirty) > s.cfg.MaxPathsPerCall {
		return ErrTooManyPaths
	}
	dirty := make(map[string]bool, len(snap.Dirty))
	for _, p := range snap.Dirty {
		dirty[p.Key()] = true
	}
	var clean []*Lease
	for _, l := range s.leasesOf(g.ID) {
		if l.Edited && !sameTree(l.Tree, snap.Tree) {
			continue
		}
		if dirty[l.Path.Key()] {
			l.Edited, l.Tree = true, snap.Tree
			if d := snap.Diffstat[l.Path.Key()]; d != "" {
				l.Diffstat = textsafe.Clean(d, 64)
			}
			continue
		}
		if !snap.Complete {
			continue
		}
		l.Edited, l.Diffstat = false, ""
		if l.Parked {
			s.settleUncommitted(l.Path.Key(), g.ID, snap.Tree)
			clean = append(clean, l)
		}
	}
	if len(clean) > 0 {
		s.end(now, clean, Event{Type: EventLockReleased, Actor: g.ID,
			Message: fmt.Sprintf("%s's uncommitted changes in %s no longer block anyone: they were undone or committed", g.Name, fileList(refsOf(clean)))})
	}
	if snap.Complete {
		for key, rs := range s.records { // a shared file has no lease to follow
			if !dirty[key] && s.shared(rs[0].Path) {
				s.settleUncommitted(key, g.ID, snap.Tree)
			}
		}
	}
	return nil
}

func (s *State) settleUncommitted(key string, guest GuestID, tree pathkey.Ref) {
	for _, r := range s.records[key] {
		if r.Guest == guest && r.Commit == "" && sameTree(r.Tree, tree) {
			r.Settled = true
		}
	}
}

// ChangedTrees lists the work trees whose changes the guest's files are held for;
// zero is the clone itself. Such changes can end where no session runs, as when a
// linked work tree is removed, which only the guest's own machine can see.
func (s *State) ChangedTrees(guest GuestID) []pathkey.Ref {
	var out []pathkey.Ref
	for _, l := range s.leasesOf(guest) {
		if l.Edited && !slices.ContainsFunc(out, func(t pathkey.Ref) bool { return sameTree(t, l.Tree) }) {
			out = append(out, l.Tree)
		}
	}
	return out
}
