package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Config edits preserve everything mora doesn't own. The first time mora
// changes an existing file it keeps a copy next to it as <file>.mora-bak.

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
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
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
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return Change{}, err
	}
	data = append(data, '\n')
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return Change{Path: path, Action: "unchanged"}, nil
	}
	if err := writeFile(path, data, existed); err != nil {
		return Change{}, err
	}
	return Change{Path: path, Action: "updated"}, nil
}

// writeFile writes data, backing up an existing file once and keeping it private.
func writeFile(path string, data []byte, existed bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if existed {
		backup := path + ".mora-bak"
		if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
			if old, err := os.ReadFile(path); err == nil {
				if err := os.WriteFile(backup, old, 0o600); err != nil {
					return err
				}
			}
		}
	}
	return os.WriteFile(path, data, 0o600)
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
		list, _ := groups.([]any)
		var kept []any
		for _, g := range list {
			group, ok := g.(map[string]any)
			if !ok {
				kept = append(kept, g)
				continue
			}
			inner, _ := group["hooks"].([]any)
			var keepInner []any
			for _, h := range inner {
				if !isOurs(h, agent) {
					keepInner = append(keepInner, h)
				}
			}
			if len(keepInner) == 0 && len(inner) > 0 {
				continue
			}
			group["hooks"] = keepInner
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
		list, _ := entries.([]any)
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
