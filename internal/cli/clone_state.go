package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"mora/internal/gitx"
)

// maxHashedBytes is how much of the modified files is read for one look at them.
const maxHashedBytes = 32 << 20

// fileState is what is kept of a modified file, to tell whether it changed
// again. Content decides where it was read: git stash and formatters rewrite
// files without changing them, which moves only the time.
type fileState struct {
	Size  int64  `json:"size"` // -1 for a deleted file
	MTime int64  `json:"mtime"`
	Sum   string `json:"sum,omitempty"` // "" when the file wasn't read
}

// stateOfFile reads the file's state, with its content when it is at most
// maxRead bytes.
func stateOfFile(root, path string, maxRead int64) fileState {
	full := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if err != nil {
		return fileState{Size: -1}
	}
	st := fileState{Size: info.Size(), MTime: info.ModTime().UnixNano()}
	if info.Mode().IsRegular() && st.Size <= maxRead {
		if data, err := os.ReadFile(full); err == nil {
			sum := sha256.Sum256(data)
			st.Sum = hex.EncodeToString(sum[:])
		}
	}
	return st
}

func (before fileState) changed(root, path string) bool {
	switch now := stateOfFile(root, path, -1); {
	case now.Size != before.Size:
		return true
	case now.MTime == before.MTime:
		return false
	case before.Sum == "":
		return true
	}
	return stateOfFile(root, path, before.Size).Sum != before.Sum
}

func statesOf(root string, paths []string) map[string]fileState {
	states := make(map[string]fileState, len(paths))
	budget := int64(maxHashedBytes)
	for _, p := range paths {
		st := stateOfFile(root, p, budget)
		if st.Sum != "" {
			budget -= st.Size
		}
		states[p] = st
	}
	return states
}

// cloneState is what a clone's files were like at one moment: a commit, and the
// files that differed from it.
type cloneState struct {
	Head  string               `json:"head"`
	Files map[string]fileState `json:"files"`
}

func stateOfClone(repo *gitx.Repo) (cloneState, error) {
	head, err := repo.Head()
	if err != nil {
		return cloneState{}, err
	}
	dirty, err := repo.Dirty()
	if err != nil {
		return cloneState{}, err
	}
	return cloneState{Head: head, Files: statesOf(repo.Root, dirty)}, nil
}

// changedSince lists the files whose content isn't what it was. Committing them
// as they were is no change, and neither is touching them.
func (was cloneState) changedSince(repo *gitx.Repo) ([]string, error) {
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	dirty, err := repo.Dirty()
	if err != nil {
		return nil, err
	}
	others := dirty // files that were as in the commit then
	if head != was.Head {
		moved, err := repo.ChangedBetween(was.Head, head)
		if err != nil {
			return nil, err
		}
		others = append(others, moved...)
	}
	changed := map[string]bool{}
	for _, p := range others {
		if _, then := was.Files[p]; !then {
			changed[p] = true
		}
	}
	for p, before := range was.Files {
		if before.changed(repo.Root, p) {
			changed[p] = true
		}
	}
	return slices.Sorted(maps.Keys(changed)), nil
}
