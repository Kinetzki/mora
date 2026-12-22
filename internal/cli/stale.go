package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"mora/internal/api"
	"mora/internal/gitx"
)

// fetcher downloads a teammate's branch so their commit can be looked up. It
// reports whether the answer is now conclusive: the fetch worked, or the
// remote has no such branch. nil never fetches.
type fetcher func(branch, commit string) bool

// fetchBranch fetches one teammate branch from the clone's remote. It never
// pulls: files and local branches stay as they are.
func fetchBranch(repo *gitx.Repo, branch string, timeout time.Duration) bool {
	if !gitx.ValidBranchName(branch) {
		return false
	}
	remote := repo.RemoteFor()
	if remote == "" {
		return false
	}
	err := repo.FetchBranch(remote, branch, timeout)
	return err == nil || errors.Is(err, gitx.ErrNoRemoteBranch)
}

// staleWarnings checks teammates' change records against this clone and says
// what to do before editing. It never blocks. When a teammate's commit is
// missing it fetches their branch first, so the advice is definite: pull it,
// or wait for them to push. settled lists records whose commit already
// reached the integration branch, for the hub to retire.
func staleWarnings(repo *gitx.Repo, results []api.PathResult, myBranch, integration string, fetch fetcher) (warnings []string, settled []uint64) {
	for _, pr := range results {
		if len(pr.Records) == 0 {
			continue
		}
		r := pr.Records[0] // newest
		who := fmt.Sprintf("%s changed %s", r.Name, pr.Path)
		if r.Summary != "" {
			who += fmt.Sprintf(" (%q)", r.Summary)
		}
		if r.Commit == "" && pr.Outcome == "shared" {
			warnings = append(warnings, who+", but it isn't committed yet. It is a shared file: if the two versions clash, regenerate it instead of merging it by hand.")
			continue
		}
		if r.Commit == "" {
			warnings = append(warnings, who+", but it isn't committed yet; edits on both sides will conflict, so coordinate with "+r.Name+".")
			continue
		}
		if !isHex(r.Commit) || (r.Blob != "" && !isHex(r.Blob)) {
			continue // the hub validates these; never hand anything else to git
		}
		short := r.Commit[:min(len(r.Commit), 7)]
		inHead := (r.Blob != "" && repo.BlobAt("HEAD", pr.Path) == r.Blob) || (repo.HasCommit(r.Commit) && repo.IsAncestor(r.Commit, "HEAD"))
		conclusive := false
		if !inHead && !repo.HasCommit(r.Commit) && fetch != nil {
			conclusive = fetch(r.Branch, r.Commit)
		}
		has := repo.HasCommit(r.Commit)
		if integration != "" && has && repo.IsAncestor(r.Commit, integration) {
			settled = append(settled, r.ID)
		}
		switch {
		case inHead:
		case !has && conclusive:
			warnings = append(warnings, fmt.Sprintf("%s in commit %s on %s, but %s hasn't pushed it, so you can't get it yet. Ask %s to push before you edit, or your changes will conflict.", who, short, r.Branch, r.Name, r.Name))
		case !has:
			warnings = append(warnings, fmt.Sprintf("%s in commit %s on %s, which your clone doesn't have and mora couldn't fetch. Run git fetch, then merge or rebase; if it's still missing, %s hasn't pushed it yet.", who, short, r.Branch, r.Name))
		case r.Branch == myBranch:
			warnings = append(warnings, fmt.Sprintf("%s in commit %s on your branch, which your HEAD doesn't include yet. Run git pull --rebase before editing.", who, short))
		case integration != "" && repo.IsAncestor(r.Commit, integration):
			warnings = append(warnings, fmt.Sprintf("%s in commit %s, already merged into %s. Rebase or merge %s first.", who, short, integration, integration))
		default:
			warnings = append(warnings, fmt.Sprintf("%s in commit %s on %s, not merged yet. Editing it on your branch will likely conflict at merge: coordinate with %s, wait for the merge, or build on %s.", who, short, r.Branch, r.Name, r.Branch))
		}
	}
	return warnings, settled
}

func isHex(s string) bool {
	return len(s) >= 4 && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') })
}
