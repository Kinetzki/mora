package state

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"mora/internal/pathkey"
)

// ClaimRequest asks for leases on a set of paths. It serves claim_scope,
// mora claim, mora check (DryRun) and the pre-edit hook (Edit).
type ClaimRequest struct {
	Guest    GuestID
	Session  SessionID   // the agent session behind a hook call; empty for MCP and CLI
	Instance InstanceID  // the running agent behind a hook or mora mcp call; empty for the developer
	Agent    string      // display label such as "claude-code" or "cli"
	Branch   string      // empty means the guest's last reported branch
	Tree     pathkey.Ref // the linked work tree the call comes from; zero for the clone itself
	Paths    []pathkey.Ref
	Intent   string // empty marks a new lease as auto-claimed
	Source   Source
	Hold     time.Duration // SourceCLI: how long each claim holds; capped at MaxAge
	Edit     bool          // the caller is about to modify these files
	DryRun   bool          // report what would happen without changing anything
	Wait     bool          // with DryRun: the caller goes on waiting for what blocks it
}

// ClaimResult reports a claim. Claims are all-or-nothing: Granted is false
// when any path was denied, and then nothing was acquired.
type ClaimResult struct {
	Granted bool
	Paths   []PathResult
}

// Claim takes leases on every path or on none. It never waits: a blocked
// claim returns at once with the holders, and the caller becomes a waiter
// who is told when the path frees up.
func (s *State) Claim(now time.Time, req ClaimRequest) (ClaimResult, error) {
	s.advance(now)
	g, err := s.guest(req.Guest)
	if err != nil {
		return ClaimResult{}, err
	}
	if req.Session != "" && !validSessionID(req.Session) {
		return ClaimResult{}, ErrBadSessionID
	}
	if !validInstanceID(req.Instance) {
		return ClaimResult{}, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	paths, err := s.uniquePaths(req.Paths)
	if err != nil {
		return ClaimResult{}, err
	}
	branch := s.useBranch(g, req.Branch, req.Tree)
	if !req.DryRun {
		s.ensureInstance(g.ID, req.Instance)
	}

	res := ClaimResult{Granted: true, Paths: make([]PathResult, len(paths))}
	added := 0
	for i, p := range paths {
		own, blocking, overlapping := s.holdersOf(p.Key(), g.ID, req.Instance, branch)
		pr := PathResult{Path: p, Records: s.othersRecords(p.Key(), g.ID)}
		switch {
		case s.shared(p):
			pr.Outcome = OutcomeShared
		case len(blocking) > 0:
			pr.Outcome, pr.Holders = OutcomeDenied, s.describe(now, blocking, g.ID)
			res.Granted = false
		case own != nil:
			pr.Outcome, pr.LeaseID = OutcomeRenewed, own.ID
		case len(overlapping) > 0:
			pr.Outcome, pr.Holders = OutcomeCoLeased, s.describe(now, overlapping, g.ID)
			added++
		default:
			pr.Outcome = OutcomeGranted
			added++
		}
		res.Paths[i] = pr
	}
	if !res.Granted {
		for i := range res.Paths {
			if pr := &res.Paths[i]; pr.Outcome != OutcomeDenied && pr.Outcome != OutcomeShared {
				pr.Outcome, pr.LeaseID, pr.Holders = OutcomeSkipped, 0, nil
			}
		}
		if !req.DryRun || req.Wait {
			why := cmp.Or(s.clean(req.Intent), s.TaskOf(g.ID, req.Instance))
			on := ""
			if !req.Tree.IsZero() {
				on = branch
			}
			s.recordDenials(now, g, req.Instance, on, why, req.DryRun, res.Paths)
		}
		return res, nil
	}
	if req.DryRun {
		if req.Wait { // this answer tells the caller that the files are free
			for _, p := range paths {
				s.unwait(p.Key(), waiter{g.ID, req.Instance})
			}
		}
		return res, nil
	}
	if s.leaseCount(g.ID)+added > s.cfg.MaxLeasesPerGuest {
		return ClaimResult{}, ErrLeaseLimit
	}
	opts := takeOpts{
		session:  req.Session,
		instance: req.Instance,
		tree:     req.Tree,
		agent:    s.clean(req.Agent),
		intent:   s.clean(req.Intent),
		edit:     req.Edit,
		source:   req.Source,
		hold:     req.Hold,
	}
	var taken []*Lease
	for i := range res.Paths {
		pr := &res.Paths[i]
		if pr.Outcome == OutcomeShared {
			continue
		}
		own, _, overlapping := s.holdersOf(pr.Path.Key(), g.ID, req.Instance, branch)
		l, isNew, warnings := s.take(now, g, pr.Path, branch, own, overlapping, opts)
		if isNew {
			taken = append(taken, l)
		}
		pr.LeaseID = l.ID
		pr.Warnings = append(pr.Warnings, warnings...)
	}
	s.announce(now, taken)
	return res, nil
}

// EditReport tells the hub that an agent's edit tool changed files (post-edit
// hook). Unlike a claim it is applied path by path, because the edits have
// happened either way. For changes nobody reported as their own, see FoundReport.
type EditReport struct {
	Guest    GuestID
	Session  SessionID
	Instance InstanceID // the running agent that made the edits, when known
	Agent    string
	Branch   string
	Tree     pathkey.Ref // as in ClaimRequest
	Paths    []pathkey.Ref
}

// ReportEdits renews the guest's leases on edited files, auto-claims free
// ones, raises a conflict for files someone else holds, and tells teammates of
// changes to shared ones.
func (s *State) ReportEdits(now time.Time, rep EditReport) ([]PathResult, error) {
	s.advance(now)
	g, err := s.guest(rep.Guest)
	if err != nil {
		return nil, err
	}
	if rep.Session != "" && !validSessionID(rep.Session) {
		return nil, ErrBadSessionID
	}
	if !validInstanceID(rep.Instance) {
		return nil, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	paths, err := s.uniquePaths(rep.Paths)
	if err != nil {
		return nil, err
	}
	branch := s.useBranch(g, rep.Branch, rep.Tree)
	s.ensureInstance(g.ID, rep.Instance)

	added := 0
	for _, p := range paths {
		if own, blocking, _ := s.holdersOf(p.Key(), g.ID, rep.Instance, branch); own == nil && len(blocking) == 0 && !s.shared(p) {
			added++
		}
	}
	if s.leaseCount(g.ID)+added > s.cfg.MaxLeasesPerGuest {
		return nil, ErrLeaseLimit
	}

	opts := takeOpts{session: rep.Session, instance: rep.Instance, tree: rep.Tree, agent: s.clean(rep.Agent), edit: true, source: SourceAgent}
	out := make([]PathResult, 0, len(paths))
	var taken []*Lease
	for _, p := range paths {
		if s.shared(p) {
			out = append(out, s.editShared(now, g, rep.Instance, branch, rep.Tree, p))
			continue
		}
		own, blocking, overlapping := s.holdersOf(p.Key(), g.ID, rep.Instance, branch)
		pr := PathResult{Path: p, Records: s.othersRecords(p.Key(), g.ID)}
		switch {
		case len(blocking) > 0:
			pr.Outcome, pr.Holders = OutcomeConflict, s.describe(now, blocking, g.ID)
			s.emitConflict(now, g, rep.Instance, p, blocking)
			out = append(out, pr)
			continue
		case own != nil:
			pr.Outcome = OutcomeRenewed
		case len(overlapping) > 0:
			pr.Outcome, pr.Holders = OutcomeCoLeased, s.describe(now, overlapping, g.ID)
		default:
			pr.Outcome = OutcomeGranted
		}
		l, isNew, warnings := s.take(now, g, p, branch, own, overlapping, opts)
		if isNew {
			taken = append(taken, l)
		}
		pr.LeaseID, pr.Warnings = l.ID, warnings
		out = append(out, pr)
	}
	s.announce(now, taken)
	return out, nil
}

type takeOpts struct {
	session  SessionID
	instance InstanceID
	tree     pathkey.Ref
	agent    string
	intent   string
	edit     bool
	source   Source
	hold     time.Duration
}

// take creates or renews the guest's lease on p. The caller has already
// checked that nothing blocks it, and announces the lease when isNew says that
// nobody held it before, or another agent did.
func (s *State) take(now time.Time, g *Guest, p pathkey.Ref, branch string, own *Lease, overlapping []*Lease, o takeOpts) (l *Lease, isNew bool, warnings []string) {
	l = own
	passed := false // from another of the guest's agents, or from nobody
	switch {
	case l == nil:
		if by := (instanceKey{g.ID, o.instance}); s.released[by] != nil && !s.holds(by) {
			delete(s.released, by) // from earlier work, whose last file it lost without a release
		}
		s.lastLease++
		l = &Lease{
			ID:        s.lastLease,
			Path:      p,
			Owner:     g.ID,
			Source:    o.source,
			GrantedAt: now,
			Sessions:  map[SessionID]struct{}{},
		}
		s.leases[p.Key()] = append(s.leases[p.Key()], l)
	case l.Parked:
		// No agent works on it: the lease now belongs to whoever picked it
		// up, the developer when no agent did.
		advice := ": read it before you change it, and keep them"
		if !sameTree(l.Tree, o.tree) {
			advice = fmt.Sprintf(", in %s. Your copy doesn't have them, and the two will have to be merged: look at them before you change it", treeName(l.Tree))
		}
		switch by := cmp.Or(o.instance, s.InstanceOf(g.ID, o.session)); {
		case by == "" || by == l.Instance:
		case l.Instance != "":
			warnings = append(warnings, fmt.Sprintf("%s has uncommitted changes that %s left in it%s", p, s.who(l), advice))
			l.Intent, l.Auto = autoIntent, true
			passed = o.instance != ""
		default:
			if !s.askedAbout(l, by) {
				warnings = append(warnings, fmt.Sprintf("%s has uncommitted changes that no session has claimed%s", p, advice))
			}
			passed = o.instance != ""
		}
		l.Parked = false
		l.GrantedAt = now
		l.Instance = o.instance
		l.Source = o.source
		clear(l.Sessions)
	}
	if o.edit || !l.Edited || sameTree(l.Tree, o.tree) { // else it is still held for the changes it has elsewhere
		l.Branch = branch
	}
	if o.agent != "" {
		l.Agent = o.agent
	}
	if o.instance != "" { // holdersOf only lets an agent take a lease no other agent holds
		l.Instance = o.instance
	}
	switch {
	case o.intent != "":
		l.Intent, l.Auto = o.intent, false
	case own == nil:
		l.Intent, l.Auto = autoIntent, true
	}
	if o.source == SourceCLI {
		l.Source, l.Hold = SourceCLI, s.holdFor(o.hold)
	}
	if o.edit {
		if !sameTree(l.Tree, o.tree) {
			l.Tree, l.Diffstat = o.tree, ""
		}
		l.Edited = true
	}
	warnings = append(warnings, s.attachSession(now, g, l, o.session, o.instance, o.agent)...)
	s.renew(now, l)
	s.unwait(p.Key(), waiter{g.ID, o.instance}) // it has the file, so it no longer waits

	if own == nil && len(overlapping) > 0 {
		targets := []GuestID{g.ID}
		var others []string
		for _, other := range overlapping {
			targets = append(targets, other.Owner)
			others = append(others, fmt.Sprintf("%s on %s", s.name(other.Owner), branchLabel(other.Branch)))
		}
		msg := fmt.Sprintf("%s is now being edited on several branches: %s on %s, and %s; expect a merge conflict",
			p, g.Name, branchLabel(branch), strings.Join(others, ", "))
		s.emit(now, Event{Type: EventOverlapWarning, Targets: targets, Keys: []string{p.Key()}, Paths: []string{p.Display()}, Message: msg})
		warnings = append(warnings, msg)
	}
	return l, own == nil || passed, warnings
}

func sameTree(a, b pathkey.Ref) bool { return a.Key() == b.Key() }

func treeName(tree pathkey.Ref) string {
	if tree.IsZero() {
		return "the clone's own work tree"
	}
	return "the work tree " + tree.Display()
}

// announce tells the others which files one call gave an agent, in one event for
// each purpose: a claim can name dozens, and a reader sees only so many events.
func (s *State) announce(now time.Time, taken []*Lease) {
	files := map[string][]pathkey.Ref{}
	for _, l := range taken {
		files[l.Intent] = append(files[l.Intent], l.Path)
	}
	for _, intent := range slices.Sorted(maps.Keys(files)) {
		l := taken[0] // the holder and the branch are those of the call
		s.emitAbout(now, files[intent], Event{
			Type:          EventLockAcquired,
			Actor:         l.Owner,
			ActorInstance: l.Instance,
			Message:       fmt.Sprintf("%s took %s on %s: %s", s.who(l), fileList(files[intent]), branchLabel(l.Branch), intent),
		})
	}
}

func (s *State) attachSession(now time.Time, g *Guest, l *Lease, sid SessionID, inst InstanceID, agent string) []string {
	if sid == "" {
		return nil
	}
	own := s.ensureSession(now, g, sid, inst, agent)
	var warnings []string
	for other := range l.Sessions {
		if sess, ok := s.sessions[sessionKey{g.ID, other}]; other != sid && ok && sess.live() {
			warnings = append(warnings, fmt.Sprintf("another of your agent sessions (%s) is also working on %s", sess.Agent, l.Path))
			break
		}
	}
	// Attached to another agent's lease, this session would keep it held after
	// that agent is gone.
	if !heldByOtherAgent(l, own.Instance) {
		l.Sessions[sid] = struct{}{}
	}
	return warnings
}

func (s *State) emitConflict(now time.Time, g *Guest, inst InstanceID, p pathkey.Ref, holders []*Lease) {
	targets := []GuestID{g.ID}
	var names []string
	for _, h := range holders {
		targets = append(targets, h.Owner)
		names = append(names, s.who(h))
	}
	s.emit(now, Event{
		Type:          EventConflictDetected,
		Actor:         g.ID,
		ActorInstance: inst,
		Targets:       targets,
		Keys:          []string{p.Key()},
		Paths:         []string{p.Display()},
		Message:       fmt.Sprintf("%s modified %s, which %s holds; revert it or coordinate", g.Name, p, strings.Join(names, " and ")),
	})
}

// recordDenials makes the denied agent a waiter on each denied path, says so
// when it wasn't one, and reports any hold-and-want cycle that the denial
// completes. on is the branch of the linked work tree it asked from, "" in the clone
// itself. asks says that mora agent wait only asked again.
func (s *State) recordDenials(now time.Time, g *Guest, inst InstanceID, on, why string, asks bool, results []PathResult) {
	var keys, paths []string
	for i := range results {
		pr := &results[i]
		if pr.Outcome != OutcomeDenied {
			continue
		}
		ws := s.waiters[pr.Path.Key()]
		if ws == nil {
			ws = map[waiter]wait{}
			s.waiters[pr.Path.Key()] = ws
		}
		before, waiting := ws[waiter{g.ID, inst}]
		next := wait{path: pr.Path, branch: on, at: now, denied: now, why: cmp.Or(why, before.why), told: before.told}
		if asks {
			next.asked = now
			if waiting {
				next.denied = before.denied
			}
		}
		ws[waiter{g.ID, inst}] = next
		if !waiting || !before.woken.IsZero() {
			keys, paths = append(keys, pr.Path.Key()), append(paths, pr.Path.Display())
		}
		for _, h := range pr.Holders {
			if h.Self {
				continue // the guest's own agents: cycles between them are for the developer to sort out
			}
			if w, yield := s.stalemate(now, g, inst, pr.Path, h.Guest); w != "" {
				pr.Warnings = append(pr.Warnings, w)
				pr.Yield = pr.Yield || yield
			}
		}
	}
	if len(paths) == 0 {
		return
	}
	const show = 5
	files := strings.Join(paths[:min(len(paths), show)], ", ")
	if more := len(paths) - show; more > 0 {
		files += fmt.Sprintf(" and %d more", more)
	}
	msg := fmt.Sprintf("%s is waiting for %s", s.agentName(g.ID, inst), files)
	if why != "" {
		msg += ": " + why
	}
	s.emit(now, Event{Type: EventFileWanted, Actor: g.ID, ActorInstance: inst, Keys: keys, Paths: paths, Message: msg})
}

// stalemate checks whether the agent holding p for holder, which just denied
// g's agent inst, is itself waiting on a file that inst holds. Nothing ever
// blocks, so this is not a deadlock, but neither side will make progress
// until one yields: the newer lease does. It takes the same two agents: one
// agent of a developer waiting while another holds is no cycle.
func (s *State) stalemate(now time.Time, g *Guest, inst InstanceID, p pathkey.Ref, holder GuestID) (warning string, yield bool) {
	theirs := s.ownLease(p.Key(), holder)
	if theirs == nil {
		return "", false
	}
	for _, key := range slices.Sorted(maps.Keys(s.waiters)) {
		if !s.waitsFor(key, theirs) {
			continue
		}
		mine := s.ownLease(key, g.ID)
		if mine == nil || heldByOtherAgent(mine, inst) {
			continue
		}
		yielder := mine
		if newer(theirs, mine) {
			yielder = theirs
		}
		msg := fmt.Sprintf("stalemate: %s holds %s and wants %s, while %s holds %s and wants %s; %s has the newer lease and should release %s",
			s.who(mine), mine.Path, p, s.who(theirs), theirs.Path, mine.Path, s.who(yielder), yielder.Path)
		id := stalemateID(g.ID, mine.Path.Key(), holder, theirs.Path.Key())
		if _, seen := s.stalemates[id]; !seen {
			s.stalemates[id] = now
			s.emit(now, Event{
				Type:          EventConflictDetected,
				Actor:         g.ID,
				ActorInstance: inst,
				Targets:       []GuestID{g.ID, holder},
				Keys:          []string{mine.Path.Key(), theirs.Path.Key()},
				Paths:         []string{mine.Path.Display(), theirs.Path.Display()},
				Message:       msg,
			})
		}
		return msg, yielder == mine
	}
	return "", false
}

func newer(a, b *Lease) bool {
	return cmp.Or(a.GrantedAt.Compare(b.GrantedAt), cmp.Compare(a.ID, b.ID)) > 0
}

func stalemateID(a GuestID, aKey string, b GuestID, bKey string) string {
	x, y := string(a)+"\x00"+aKey, string(b)+"\x00"+bKey
	if x > y {
		x, y = y, x
	}
	return x + "\x01" + y
}

func branchLabel(b string) string { return cmp.Or(b, "an unknown branch") }
