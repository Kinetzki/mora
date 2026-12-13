package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Config edits preserve everything mora doesn't own. The first time mora
// changes a file someone else wrote it keeps a copy next to it as
// <file>.mora-bak.

// managedFiles are the files inside a clone that mora install writes.
// AGENTS.md is the team's own file with mora's block in it; it counts, because
// install puts the same block in every clone.
var managedFiles = []string{
	".mcp.json", ".claude/settings.local.json", ".codex/hooks.json", ".cursor/hooks.json",
	".claude/rules/mora.md", ".cursor/rules/mora.mdc", "AGENTS.md",
}

// Managed reports whether a repo-relative path is one mora install writes, or
// a backup it left. Such a file shows up as modified in every teammate's
// clone, and none of it is their work.
func Managed(rel string) bool {
	return slices.Contains(managedFiles, rel) || strings.HasSuffix(rel, backupSuffix)
}

const backupSuffix = ".mora-bak"

// ownMarks are what a config file contains once mora has written to it.
var ownMarks = []string{"mora hook ", `"` + mcpServerName + `"`, "mcp_servers." + mcpServerName, ruleMark}

// readJSONObject reads a JSON object file; a missing file is an empty object.
func readJSONObject(path string) (map[string]any, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, true, nil
	}
	// UseNumber keeps the user's numbers as written: a float64 would round
	// the large ones when the file is written back.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	err = dec.Decode(&obj)
	if err == nil {
		if _, more := dec.Token(); more != io.EOF {
			err = errors.New("text after the closing brace")
		}
	}
	if err != nil {
		return nil, true, fmt.Errorf("%s is not valid JSON (%v); fix or move it, then try again", path, err)
	}
	return obj, true, nil
}

// writeJSONObject writes obj, or removes the file when mora created it and
// nothing is left in it.
func writeJSONObject(path string, obj map[string]any, existed bool) (Change, error) {
	if len(obj) == 0 && !existed {
		return Change{Path: path, Action: "nothing to remove"}, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // these files hold shell commands: keep && and > readable
	enc.SetIndent("", "  ")
	if err := enc.Encode(obj); err != nil {
		return Change{}, err
	}
	data := buf.Bytes()
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return Change{Path: path, Action: "unchanged"}, nil
	}
	if err := writeFile(path, data, existed); err != nil {
		return Change{}, err
	}
	return Change{Path: path, Action: "updated"}, nil
}

// writeFile replaces path's content with data, owner-only, and all at once: a
// crash leaves the old file or the new one, never half of either. An existing
// file that mora hasn't written to before is backed up first, once.
func writeFile(path string, data []byte, existed bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if existed {
		if err := backUp(path); err != nil {
			return err
		}
	}
	// Dotfile managers link config files into a repository of their own.
	// Renaming onto the link would replace it with a plain file.
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".mora-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// Some of these files hold the session token. Windows has no mode bits;
	// there the user's profile directory is what keeps them private.
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// backUp copies path to <path>.mora-bak unless a backup exists, or the file
// already carries something mora wrote: that copy would be no original, and
// could hold the session token.
func backUp(path string) error {
	backup := path + backupSuffix
	if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return nil // nothing readable to keep
	}
	for _, mark := range ownMarks {
		if bytes.Contains(old, []byte(mark)) {
			return nil
		}
	}
	return os.WriteFile(backup, old, 0o600)
}

// writeHooks replaces mora's entries in a Claude Code or Codex style hooks
// file ({"hooks": {"Event": [{"matcher": …, "hooks": [{"command": …}]}]}}).
// Entries whose command starts with "mora hook <agent> " (or "vibe hook
// <agent> ", from before the rename) are mora's; nil ours removes them.
func writeHooks(path string, ours map[string][]any, agent string) ([]Change, error) {
	root, existed, err := readJSONObject(path)
	if err != nil {
		return nil, err
	}
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	for event, groups := range hooks {
		list, ok := groups.([]any)
		if !ok {
			continue // not a shape mora writes, so not mora's to tidy
		}
		var kept []any
		for _, g := range list {
			group, ok := g.(map[string]any)
			if !ok {
				kept = append(kept, g)
				continue
			}
			inner, _ := group["hooks"].([]any)
			keepInner := slices.DeleteFunc(slices.Clone(inner), func(h any) bool { return isOurs(h, agent) })
			switch {
			case len(keepInner) == len(inner): // none of it is mora's: leave the group as written
			case len(keepInner) == 0:
				continue
			default:
				group["hooks"] = keepInner
			}
			kept = append(kept, group)
		}
		if len(kept) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = kept
		}
	}
	for _, event := range slices.Sorted(maps.Keys(ours)) {
		list, _ := hooks[event].([]any)
		hooks[event] = append(list, ours[event]...)
	}
	if len(hooks) == 0 {
		delete(root, "hooks")
	} else {
		root["hooks"] = hooks
	}
	change, err := writeJSONObject(path, root, existed)
	if err != nil {
		return nil, err
	}
	return []Change{change}, nil
}

// writeCursorHooks does the same for Cursor's flat format
// ({"version": 1, "hooks": {"event": [{"command": …}]}}).
func writeCursorHooks(path string, ours map[string][]any, agent string) ([]Change, error) {
	root, existed, err := readJSONObject(path)
	if err != nil {
		return nil, err
	}
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	for event, entries := range hooks {
		list, ok := entries.([]any)
		if !ok {
			continue // not a shape mora writes, so not mora's to tidy
		}
		kept := slices.DeleteFunc(slices.Clone(list), func(h any) bool { return isOurs(h, agent) })
		if len(kept) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = kept
		}
	}
	for _, event := range slices.Sorted(maps.Keys(ours)) {
		list, _ := hooks[event].([]any)
		hooks[event] = append(list, ours[event]...)
	}
	if len(hooks) == 0 {
		delete(root, "hooks")
		if len(root) == 1 && root["version"] != nil {
			delete(root, "version")
		}
	} else {
		root["hooks"] = hooks
		if root["version"] == nil {
			root["version"] = 1
		}
	}
	change, err := writeJSONObject(path, root, existed)
	if err != nil {
		return nil, err
	}
	return []Change{change}, nil
}

func isOurs(h any, agent string) bool {
	m, ok := h.(map[string]any)
	if !ok {
		return false
	}
	cmd, _ := m["command"].(string)
	return strings.HasPrefix(cmd, commandPrefix(agent)) || strings.HasPrefix(cmd, legacyCommandPrefix(agent))
}

// setJSONKey sets (or, for a nil value, deletes) a nested key in a JSON file.
func setJSONKey(path string, keys []string, value any) (Change, error) {
	root, existed, err := readJSONObject(path)
	if err != nil {
		return Change{}, err
	}
	obj := root
	for _, k := range keys[:len(keys)-1] {
		next, _ := obj[k].(map[string]any)
		if next == nil {
			if value == nil {
				return Change{Path: path, Action: "nothing to remove"}, nil
			}
			next = map[string]any{}
			obj[k] = next
		}
		obj = next
	}
	last := keys[len(keys)-1]
	if value == nil {
		if _, ok := obj[last]; !ok {
			return Change{Path: path, Action: "nothing to remove"}, nil
		}
		delete(obj, last)
	} else {
		obj[last] = value
	}
	return writeJSONObject(path, root, existed)
}
