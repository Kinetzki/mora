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

// PlanOverlap is a file in a new plan that someone else holds or plans to touch.
type PlanOverlap struct {
	Path     pathkey.Ref
	Holders  []Holder
	Planners []string // names of other guests whose plans include the file
}

// BroadcastPlan announces the files a guest intends to touch. It blocks
// nothing; it tells everyone, and returns the overlaps to the caller.
func (s *State) BroadcastPlan(now time.Time, guest GuestID, files []pathkey.Ref, summary string) ([]PlanOverlap, error) {
	s.advance(now)
	g, err := s.guest(guest)
	if err != nil {
		return nil, err
	}
	files, err = s.uniquePaths(files)
	if err != nil {
		return nil, err
	}
	summary = s.clean(summary)
	s.plans[g.ID] = &Plan{Guest: g.ID, Name: g.Name, Files: files, Summary: summary, Deadline: now.Add(s.cfg.PlanTTL)}

	var overlaps []PlanOverlap
	keys := make([]string, 0, len(files))
	paths := make([]string, 0, len(files))
	for _, f := range files {
		keys, paths = append(keys, f.Key()), append(paths, f.Display())
		if s.shared(f) {
			continue // everyone may change it, so two plans for it don't overlap
		}
		var others []*Lease
		for _, l := range s.leases[f.Key()] {
			if l.Owner != g.ID {
				others = append(others, l)
			}
		}
		var planners []string
		for _, id := range slices.Sorted(maps.Keys(s.plans)) {
			if id != g.ID && slices.ContainsFunc(s.plans[id].Files, func(p pathkey.Ref) bool { return p.Key() == f.Key() }) {
				planners = append(planners, s.plans[id].Name)
			}
		}
		if len(others) > 0 || len(planners) > 0 {
			overlaps = append(overlaps, PlanOverlap{Path: f, Holders: s.describe(now, others, g.ID), Planners: planners})
		}
	}
	s.emit(now, Event{
		Type:    EventIntentUpdated,
		Actor:   g.ID,
		Keys:    keys,
		Paths:   paths,
		Message: fmt.Sprintf("%s plans to change %s: %s", g.Name, fileCount(len(files)), summary),
	})
	return overlaps, nil
}

// LeaseInfo is one lease as the board shows it.
type LeaseInfo struct {
	Path     pathkey.Ref
	Owner    GuestID
	Name     string
	Instance string // which of the owner's running agents holds it, such as "claude 2"; "" for the developer
	Agent    string
	Branch   string
	Intent   string
	Auto     bool
	Source   Source
	Edited   bool
	Parked   bool
	HeldFor  time.Duration
	Left     time.Duration
	Waiting  int // guests denied this path recently
}

// Board is the whole session at a glance: what check_workspace_intents and
// mora status show.
type Board struct {
	Leases  []LeaseInfo // ordered by path, then holder name
	Plans   []Plan      // ordered by guest name
	Tasks   []TaskInfo  // ordered by guest name, then agent label
	Roles   []RoleInfo  // ordered by guest name, then agent label
	Records []Record    // newest first
}

// Board returns the current leases, plans, tasks, roles and up to recordLimit recent
// unsettled change records.
func (s *State) Board(now time.Time, recordLimit int) Board {
	s.advance(now)
	var b Board
	for _, key := range slices.Sorted(maps.Keys(s.leases)) {
		for _, l := range s.leases[key] {
			b.Leases = append(b.Leases, LeaseInfo{
				Path:     l.Path,
				Owner:    l.Owner,
				Name:     s.name(l.Owner),
				Instance: s.instances[instanceKey{l.Owner, l.Instance}],
				Agent:    l.Agent,
				Branch:   l.Branch,
				Intent:   l.Intent,
				Auto:     l.Auto,
				Source:   l.Source,
				Edited:   l.Edited,
				Parked:   l.Parked,
				HeldFor:  now.Sub(l.GrantedAt),
				Left:     l.Deadline.Sub(now),
				Waiting:  len(s.waiters[key]),
			})
		}
	}
	slices.SortStableFunc(b.Leases, func(x, y LeaseInfo) int {
		return cmp.Or(strings.Compare(x.Path.Key(), y.Path.Key()), strings.Compare(x.Name, y.Name))
	})
	for _, p := range s.plans {
		cp := *p
		cp.Files = slices.Clone(p.Files)
		b.Plans = append(b.Plans, cp)
	}
	slices.SortFunc(b.Plans, func(x, y Plan) int { return strings.Compare(x.Name, y.Name) })
	b.Tasks = s.taskInfos(now)
	b.Roles = s.roleInfos(now)
	b.Records = s.recentRecords("", recordLimit, false)
	return b
}

// Records returns change records for one path, or for the whole session when
// p is the zero Ref, newest first, including settled ones. limit <= 0 means all.
func (s *State) Records(now time.Time, p pathkey.Ref, limit int) []Record {
	s.advance(now)
	return s.recentRecords(p.Key(), limit, true)
}

func (s *State) recentRecords(key string, limit int, includeSettled bool) []Record {
	var out []Record
	add := func(rs []*Record) {
		for _, r := range rs {
			if includeSettled || !r.Settled {
				out = append(out, *r)
			}
		}
	}
	if key != "" {
		add(s.records[key])
	} else {
		for _, rs := range s.records {
			add(rs)
		}
	}
	slices.SortFunc(out, func(a, b Record) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.ID, a.ID))
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
