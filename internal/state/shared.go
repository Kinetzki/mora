package state

import (
	"fmt"
	"time"

	"mora/internal/pathkey"
)

// DefaultShared are files that tools write and everybody's work touches. Two
// people adding a dependency would block each other on the lockfile, and no
// claim makes its two versions meet: it gets regenerated.
var DefaultShared = []string{
	"go.sum", "go.work.sum",
	"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb", "deno.lock",
	"Cargo.lock", "Gemfile.lock", "composer.lock", "mix.lock", "pubspec.lock", "Podfile.lock", "Package.resolved",
	"poetry.lock", "Pipfile.lock", "pdm.lock", "uv.lock",
	"packages.lock.json", "gradle.lockfile", ".terraform.lock.hcl", "flake.lock",
	"*.pb.go", "*_pb2.py", "*_pb2.pyi", "*_pb2_grpc.py", "*.g.dart", "*.generated.*",
}

// shared reports whether p is a file nobody can hold (Config.Shared).
func (s *State) shared(p pathkey.Ref) bool { return s.cfg.Shared.Match(p) }

// editShared records that the guest changed a shared file. There is no lease
// to tell teammates of it, so its uncommitted change record does: everyone
// hears of the first edit, and again only once that change was committed or
// reverted and a new one begins.
func (s *State) editShared(now time.Time, g *Guest, inst InstanceID, branch string, tree, p pathkey.Ref) PathResult {
	pr := PathResult{Path: p, Outcome: OutcomeShared, Records: s.othersRecords(p.Key(), g.ID)}
	if s.latestUncommitted(p.Key(), g.ID, tree) != nil {
		return pr
	}
	s.addRecord(now, &Record{Path: p, Guest: g.ID, Branch: branch, Tree: tree})
	s.emit(now, Event{
		Type:          EventChangeRecorded,
		Actor:         g.ID,
		ActorInstance: inst,
		Keys:          []string{p.Key()},
		Paths:         []string{p.Display()},
		Message:       fmt.Sprintf("%s changed %s, a shared file that is never locked", s.agentName(g.ID, inst), p),
	})
	for _, r := range pr.Records {
		if r.Commit == "" {
			pr.Warnings = append(pr.Warnings, fmt.Sprintf(
				"%s has uncommitted changes to %s too. It is shared, so nobody holds it; if the two versions clash, regenerate it instead of merging it by hand", r.Name, p))
			break
		}
	}
	return pr
}
