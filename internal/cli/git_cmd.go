package cli

import (
	"bufio"
	"context"
	"net/http"
	"slices"
	"strings"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

const maxPushCommits = 200

// runGit serves `mora git <hook>`, called from the git hooks mora installs.
// Like agent hooks it never blocks git: problems are printed and ignored.
func runGit(ctx context.Context, env *Env, args []string) error {
	if len(args) == 0 {
		return usagef("usage: mora git pre-commit|post-commit|pre-push")
	}
	repo, _, err := openRepo(env)
	if err != nil {
		return nil
	}
	sess, err := client.Find(env.Home, repo.Root)
	if err != nil || sess.Ended {
		return nil
	}
	if sess.Breaking(env.Now()) {
		return nil // the hub just failed to answer: don't make every git command wait for it again
	}
	c := sess.Client(hookTimeout)
	c.Agent = env.agentID() // when an agent runs git, the hub warns it about other agents' files it is committing
	quiet := func(err error) error {
		switch {
		case client.IsUnreachable(err):
			sess.HubDownAt = env.Now()
			if err := sess.Update(); err != nil {
				warnf(env, "mora: couldn't update %s: %v\n", sess.Path(), err)
			}
		case err != nil && !client.IsSessionGone(err):
			warnf(env, "mora: %v\n", err)
		}
		return nil
	}
	switch args[0] {
	case "post-commit":
		head, err := repo.Head()
		if err != nil {
			return nil
		}
		files, err := repo.CommitFiles(head)
		if err != nil || len(files) == 0 {
			return nil
		}
		req := api.CommitRequest{Sha: head, Branch: repo.Branch()}
		for _, f := range files[:min(len(files), maxHookPaths)] {
			req.Files = append(req.Files, api.CommitFile{Path: f.Path, Blob: f.Blob})
		}
		var resp api.CommitResponse
		if err := c.Do(ctx, http.MethodPost, "/v1/git/commit", req, &resp); err != nil {
			return quiet(err)
		}
		if len(resp.Released) > 0 {
			warnf(env, "mora: released %s now that the work is committed\n", strings.Join(resp.Released, ", "))
		}
	case "pre-commit":
		staged, err := repo.Staged()
		if err != nil || len(staged) == 0 {
			return nil
		}
		var resp api.CheckFilesResponse
		if err := c.Do(ctx, http.MethodPost, "/v1/git/pre-commit", api.CheckFilesRequest{Paths: staged}, &resp); err != nil {
			return quiet(err)
		}
		printGitWarnings(env, "commit", resp.Warnings)
	case "pre-push":
		shas, paths := pushedChanges(env, repo)
		if len(shas) == 0 {
			return nil
		}
		var resp api.CheckFilesResponse
		if err := c.Do(ctx, http.MethodPost, "/v1/git/pre-push", api.PushRequest{Shas: shas, Paths: paths}, &resp); err != nil {
			return quiet(err)
		}
		printGitWarnings(env, "push", resp.Warnings)
	default:
		return usagef("unknown git hook %q", args[0])
	}
	return nil
}

func printGitWarnings(env *Env, action string, warnings []string) {
	if len(warnings) == 0 {
		return
	}
	warnf(env, "mora: this %s touches files someone else holds: a teammate, or another agent working in this clone. Coordinate with them; mora won't block git:\n", action)
	for _, w := range warnings {
		warnf(env, "  %s\n", w)
	}
}

// pushedChanges reads pre-push's stdin ("<local ref> <local sha> <remote ref>
// <remote sha>" per line) and returns the commits being pushed and the files
// they touch. If stdin can't be read to the end, it warns and returns what it
// got: the push goes ahead either way.
func pushedChanges(env *Env, repo *gitx.Repo) (shas, paths []string) {
	sc := bufio.NewScanner(env.Stdin)
	defer func() {
		if err := sc.Err(); err != nil {
			warnf(env, "mora: couldn't read the refs being pushed (%v), so this check may miss some files\n", err)
		}
	}()
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 || isZeroSHA(f[1]) {
			continue // malformed, or deleting a remote branch
		}
		var commits []string
		var err error
		if isZeroSHA(f[3]) {
			commits, err = repo.RevList(maxPushCommits, f[1], "--not", "--remotes")
		} else {
			commits, err = repo.RevList(maxPushCommits, f[3]+".."+f[1])
		}
		if err != nil {
			continue
		}
		for _, sha := range commits {
			if slices.Contains(shas, sha) || len(shas) >= maxPushCommits {
				continue
			}
			shas = append(shas, sha)
			files, err := repo.CommitFiles(sha)
			if err != nil {
				continue
			}
			for _, file := range files {
				if !slices.Contains(paths, file.Path) && len(paths) < maxHookPaths {
					paths = append(paths, file.Path)
				}
			}
		}
	}
	return shas, paths
}

func isZeroSHA(s string) bool { return strings.Trim(s, "0") == "" }
