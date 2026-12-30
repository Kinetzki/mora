package adapters

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GitHooks are the git hooks mora installs: pre-commit and pre-push warn
// about files someone else holds; post-commit reports the commit so leases
// and change records learn where the work now lives.
var GitHooks = []string{"pre-commit", "post-commit", "pre-push"}

const gitHookMarker = "# mora: managed hook (mora uninstall git removes it)"

// The marker and set-aside suffix of the hooks vibe, mora's former name,
// installed. Its hooks count as mora's, and a hook it set aside moves to
// .pre-mora so it keeps running first.
const (
	legacyGitHookMarker = "# vibe-team: managed hook (vibe uninstall git removes it)"
	legacyAside         = ".pre-" + legacyName
)

func isOurGitHook(script []byte) bool {
	return strings.Contains(string(script), gitHookMarker) || strings.Contains(string(script), legacyGitHookMarker)
}

// gitHookScript runs any hook mora displaced first and keeps its exit code,
// then mora, which never blocks. Without mora on PATH it does nothing.
func gitHookScript(name string) string {
	if name == "pre-push" {
		// The refs being pushed arrive on stdin, and both hooks need them exactly as git
		// sent them, which is nothing when all is pushed already. $(...) drops the line
		// end after the last one, so a dot stands behind it.
		return "#!/bin/sh\n" + gitHookMarker + "\n" +
			"input=$(cat; printf .)\n" +
			"input=${input%.}\n" +
			"if [ -x \"$0.pre-mora\" ]; then\n  printf '%s' \"$input\" | \"$0.pre-mora\" \"$@\" || exit $?\nfi\n" +
			"if command -v mora >/dev/null 2>&1; then\n  printf '%s' \"$input\" | mora git pre-push \"$@\" || true\nfi\n"
	}
	return "#!/bin/sh\n" + gitHookMarker + "\n" +
		"if [ -x \"$0.pre-mora\" ]; then\n  \"$0.pre-mora\" \"$@\" || exit $?\nfi\n" +
		"if command -v mora >/dev/null 2>&1; then\n  mora git " + name + " \"$@\" || true\nfi\n"
}

// InstallGitHooks writes mora's hooks into hooksDir, moving any existing
// hook aside to <name>.pre-mora so it still runs first.
func InstallGitHooks(hooksDir string) ([]Change, error) {
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return nil, err
	}
	var changes []Change
	for _, name := range GitHooks {
		path := filepath.Join(hooksDir, name)
		existing, err := os.ReadFile(path)
		switch {
		case err == nil && isOurGitHook(existing):
			// ours already; rewrite below in case the script changed
			if moved, err := moveLegacyAside(path); err != nil {
				return changes, err
			} else if moved {
				changes = append(changes, Change{Path: path + ".pre-mora", Action: "moved your " + name + " hook here from " + legacyAside + "; it still runs first"})
			}
		case err == nil:
			aside := path + ".pre-mora"
			if _, err := os.Stat(aside); err == nil {
				return changes, fmt.Errorf("both %s and %s exist; merge them by hand", path, aside)
			}
			if err := os.Rename(path, aside); err != nil {
				return changes, err
			}
			changes = append(changes, Change{Path: aside, Action: "moved your existing " + name + " hook here; it still runs first"})
		case !errors.Is(err, os.ErrNotExist):
			return changes, err
		}
		if err := os.WriteFile(path, []byte(gitHookScript(name)), 0o755); err != nil {
			return changes, err
		}
		changes = append(changes, Change{Path: path, Action: "installed"})
	}
	return changes, nil
}

// UninstallGitHooks removes mora's hooks and restores any it displaced.
func UninstallGitHooks(hooksDir string) ([]Change, error) {
	var changes []Change
	for _, name := range GitHooks {
		path := filepath.Join(hooksDir, name)
		data, err := os.ReadFile(path)
		if err != nil || !isOurGitHook(data) {
			continue
		}
		if _, err := moveLegacyAside(path); err != nil {
			return changes, err
		}
		if err := os.Remove(path); err != nil {
			return changes, err
		}
		changes = append(changes, Change{Path: path, Action: "removed"})
		if _, err := os.Stat(path + ".pre-mora"); err == nil {
			if err := os.Rename(path+".pre-mora", path); err != nil {
				return changes, err
			}
			changes = append(changes, Change{Path: path, Action: "restored your original hook"})
		}
	}
	return changes, nil
}

// moveLegacyAside renames a hook vibe set aside (<hook>.pre-vibe) to
// <hook>.pre-mora, which mora's script runs. It reports whether it moved one.
func moveLegacyAside(path string) (bool, error) {
	legacy := path + legacyAside
	if _, err := os.Stat(legacy); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if _, err := os.Stat(path + ".pre-mora"); err == nil {
		return false, fmt.Errorf("both %s and %s.pre-mora exist; merge them by hand", legacy, path)
	}
	return true, os.Rename(legacy, path+".pre-mora")
}
