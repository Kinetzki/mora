package adapters

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GitHooks are the git hooks vibe installs: pre-commit and pre-push warn
// about files someone else holds; post-commit reports the commit so leases
// and change records learn where the work now lives.
var GitHooks = []string{"pre-commit", "post-commit", "pre-push"}

const gitHookMarker = "# vibe-team: managed hook (vibe uninstall git removes it)"

// gitHookScript runs any hook vibe displaced first and keeps its exit code,
// then vibe, which never blocks. Without vibe on PATH it does nothing.
func gitHookScript(name string) string {
	if name == "pre-push" { // the refs being pushed arrive on stdin; both hooks need them
		return "#!/bin/sh\n" + gitHookMarker + "\n" +
			"input=$(cat)\n" +
			"if [ -x \"$0.pre-vibe\" ]; then\n  printf '%s\\n' \"$input\" | \"$0.pre-vibe\" \"$@\" || exit $?\nfi\n" +
			"if command -v vibe >/dev/null 2>&1; then\n  printf '%s\\n' \"$input\" | vibe git pre-push \"$@\" || true\nfi\n"
	}
	return "#!/bin/sh\n" + gitHookMarker + "\n" +
		"if [ -x \"$0.pre-vibe\" ]; then\n  \"$0.pre-vibe\" \"$@\" || exit $?\nfi\n" +
		"if command -v vibe >/dev/null 2>&1; then\n  vibe git " + name + " \"$@\" || true\nfi\n"
}

// InstallGitHooks writes vibe's hooks into hooksDir, moving any existing
// hook aside to <name>.pre-vibe so it still runs first.
func InstallGitHooks(hooksDir string) ([]Change, error) {
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return nil, err
	}
	var changes []Change
	for _, name := range GitHooks {
		path := filepath.Join(hooksDir, name)
		existing, err := os.ReadFile(path)
		switch {
		case err == nil && strings.Contains(string(existing), gitHookMarker):
			// ours already; rewrite below in case the script changed
		case err == nil:
			aside := path + ".pre-vibe"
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

// UninstallGitHooks removes vibe's hooks and restores any it displaced.
func UninstallGitHooks(hooksDir string) ([]Change, error) {
	var changes []Change
	for _, name := range GitHooks {
		path := filepath.Join(hooksDir, name)
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), gitHookMarker) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return changes, err
		}
		changes = append(changes, Change{Path: path, Action: "removed"})
		if _, err := os.Stat(path + ".pre-vibe"); err == nil {
			if err := os.Rename(path+".pre-vibe", path); err != nil {
				return changes, err
			}
			changes = append(changes, Change{Path: path, Action: "restored your original hook"})
		}
	}
	return changes, nil
}
