package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

// place is the clone that joined, or a linked git work tree inside it, which is
// where Claude Code makes its worktrees (.claude/worktrees/<name>). A file has one
// path, and so one lease, in all of them. The branch and the changes are each
// place's own.
type place struct {
	repo *gitx.Repo
	name string // its path in the clone; "" for the clone itself
}

// placeOf finds the work tree of clone that the canonical directory dir is in.
func placeOf(clone *gitx.Repo, dir string) place {
	tree := clone.Tree(dir)
	if tree == clone {
		return place{repo: clone}
	}
	return place{tree, filepath.ToSlash(tree.Root[len(clone.Root)+1:])}
}

// post sends a hook event about this place to the hub.
func (at place) post(ctx context.Context, c *client.Client, event string, req api.HookRequest) (resp api.HookResponse, err error) {
	c.Tree = at.name
	if at.name != "" && req.Complete {
		c.Complete, req.Complete = true, false
	}
	err = c.Do(ctx, http.MethodPost, "/v1/hook/"+event, req, &resp)
	return resp, err
}

// uncommitted is what the stop event says about a place: the files modified there.
func (at place) uncommitted() (api.HookRequest, error) {
	dirty, err := at.repo.Dirty()
	if err != nil {
		return api.HookRequest{}, err
	}
	capped := capPaths(dirty)
	return api.HookRequest{Dirty: capped, Diffstat: at.repo.Numstat(capped), Complete: len(capped) == len(dirty)}, nil
}

// changesIn is uncommitted for the work tree that the hub knows by name, "" being
// the clone itself. One that was removed took its changes along. Git runs in it only
// when it is a work tree of this repository: the name comes from the hub.
func changesIn(clone *gitx.Repo, name string) (at place, left api.HookRequest, err error) {
	root := filepath.Join(clone.Root, filepath.FromSlash(name))
	if at = placeOf(clone, root); at.name == name {
		left, err = at.uncommitted()
		return at, left, err
	}
	at = place{&gitx.Repo{Root: root}, name}
	if _, err := os.Lstat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
		return at, left, errors.New("it is no work tree of this clone any more")
	}
	return at, api.HookRequest{Complete: true}, nil
}

type filesAt struct {
	place
	paths []string
}

// locate sorts files by the place each is in, and leaves out those outside the clone
// or inside .git. They are absolute or relative to cwd.
func locate(clone *gitx.Repo, cwd string, files []string) []filesAt {
	var found []filesAt
	for _, f := range files {
		repo, rel, ok := clone.Locate(cwd, f)
		if !ok {
			continue
		}
		i := slices.IndexFunc(found, func(at filesAt) bool { return at.repo.Root == repo.Root })
		if i < 0 {
			i = len(found)
			found = append(found, filesAt{place: placeOf(clone, repo.Root)})
		}
		if !slices.Contains(found[i].paths, rel) {
			found[i].paths = append(found[i].paths, rel)
		}
	}
	return found
}
