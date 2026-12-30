package adapters

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// backups lists every backup file under root, relative to it.
func backups(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, backupSuffix) {
			rel, _ := filepath.Rel(root, path)
			found = append(found, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// T-ADAPT-01
func TestConfigWritesReplaceTheFileWholeAndPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp.json")
	const original = `{"mcpServers":{"github":{"command":"gh-mcp"}}}`
	mustWrite(t, path, original)
	// A second name for the old file shows whether its bytes were written
	// over in place, which a crash halfway through would leave as half a file.
	oldName := filepath.Join(t.TempDir(), "old-name")
	if err := os.Link(path, oldName); err != nil {
		t.Skipf("no hard links here: %v", err)
	}

	if _, err := setJSONKey(path, []string{"mcpServers", mcpServerName}, map[string]any{"url": "http://192.168.1.20:7420/mcp"}); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"mcp.json", "mcp.json" + backupSuffix}; !slices.Equal(names, want) {
		t.Fatalf("directory holds %v, want %v and no leftover temp file", names, want)
	}
	servers := readJSON(t, path)["mcpServers"].(map[string]any)
	if servers["github"] == nil || servers[mcpServerName] == nil {
		t.Fatalf("servers = %v, want the user's and mora's", servers)
	}
	if data, err := os.ReadFile(oldName); err != nil || string(data) != original {
		t.Fatalf("the old file now reads %q, %v; the new content must be written beside it and renamed in", data, err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v; a file that now holds the token must be owner-only", info.Mode().Perm())
		}
	}
}

// T-ADAPT-02
func TestConfigWritesGoThroughASymlink(t *testing.T) {
	dotfiles, home := t.TempDir(), t.TempDir()
	target, link := filepath.Join(dotfiles, "mcp.json"), filepath.Join(home, "mcp.json")
	mustWrite(t, target, `{"mcpServers":{}}`)
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("can't create symlinks here: %v", err)
	}

	if _, err := setJSONKey(link, []string{"mcpServers", mcpServerName}, map[string]any{"url": "http://192.168.1.20:7420/mcp"}); err != nil {
		t.Fatal(err)
	}

	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the config path is no longer a link (%v, %v): a dotfile manager just lost its file", info, err)
	}
	if raw, _ := os.ReadFile(target); !strings.Contains(string(raw), "7420") {
		t.Fatalf("the link's target wasn't updated: %s", raw)
	}
}

// T-ADAPT-03
func TestFirstInstallLeavesNoBackupOfMorasOwnFiles(t *testing.T) {
	env := testEnv(t)
	for _, a := range All() {
		for range 2 {
			if _, err := a.Install(env); err != nil {
				t.Fatalf("%s: %v", a.Name(), err)
			}
		}
		if _, err := a.Uninstall(env); err != nil {
			t.Fatalf("%s: %v", a.Name(), err)
		}
	}
	for _, root := range []string{env.RepoRoot, env.UserHome} {
		if found := backups(t, root); len(found) != 0 {
			t.Fatalf("backups %v of files mora itself created; they hold nothing of the user's, and some hold the token", found)
		}
	}
}

// T-ADAPT-04
func TestAUsersFileIsBackedUpOnceAsItWas(t *testing.T) {
	env := testEnv(t)
	settings := claudeSettings(env)
	const original = `{"permissions":{"allow":["Bash(go test:*)"]}}`
	mustWrite(t, settings, original)

	for range 2 {
		if _, err := (Claude{}).Install(env); err != nil {
			t.Fatal(err)
		}
	}

	if got, err := os.ReadFile(settings + backupSuffix); err != nil || string(got) != original {
		t.Fatalf("backup = %q, %v; want the file exactly as the user had it", got, err)
	}
	if found := backups(t, env.RepoRoot); len(found) != 1 {
		t.Fatalf("backups = %v, want only the settings file's", found)
	}
}

// T-ADAPT-05
func TestInstallThenUninstallLeavesTheUsersJSONAsItWas(t *testing.T) {
	env := testEnv(t)
	settings := claudeSettings(env)
	const original = `{"budget":12345678901234567890,"hooks":{` +
		`"PreToolUse":[{"matcher":"X","hooks":[]},{"matcher":"Y"},{"matcher":"Bash","hooks":[{"type":"command","command":"a && b > c"},{"type":"command","command":"./hooks/log.sh mora hook claude stop"}]}],` +
		`"Notification":{"not":"an array"}}}`
	mustWrite(t, settings, original)
	decode := func(data []byte) any {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("%v in %s", err, data)
		}
		return v
	}

	if _, err := (Claude{}).Install(env); err != nil {
		t.Fatal(err)
	}
	if _, err := (Claude{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decode(after), decode([]byte(original))) {
		t.Fatalf("the user's settings changed:\nbefore %s\nafter  %s", original, after)
	}
	if !strings.Contains(string(after), "a && b > c") {
		t.Fatalf("the user's command was rewritten with escapes: %s", after)
	}
}

// T-ADAPT-06
func TestCursorCleanupLeavesOtherServersNamedVibe(t *testing.T) {
	tests := []struct {
		name, url string
		removed   bool
	}{
		{name: "a hub on the LAN", url: "http://192.168.1.20:7420/mcp", removed: true},
		{name: "a hosted product", url: "https://api.example.com/mcp"},
		{name: "plain http to a host name", url: "http://example.com/mcp"},
		{name: "an address with no port", url: "http://192.168.1.20/mcp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := testEnv(t)
			mcpPath := cursorMCPPath(env)
			mustWrite(t, mcpPath, `{"mcpServers":{"vibe":{"url":"`+tt.url+`","headers":{"Authorization":"Bearer sk-live"}}}}`)

			if _, err := (Cursor{}).Install(env); err != nil {
				t.Fatal(err)
			}

			_, still := readJSON(t, mcpPath)["mcpServers"].(map[string]any)["vibe"]
			if still == tt.removed {
				t.Fatalf("server at %s: still there = %v, want removed = %v", tt.url, still, tt.removed)
			}
		})
	}
}

// T-ADAPT-07
func TestClaudeShellHooksCoverPowerShell(t *testing.T) {
	env := testEnv(t)
	if _, err := (Claude{}).Install(env); err != nil {
		t.Fatal(err)
	}
	hooks := readJSON(t, claudeSettings(env))["hooks"].(map[string]any)
	for event, command := range map[string]string{"PreToolUse": "mora hook claude pre-shell", "PostToolUse": "mora hook claude post-shell"} {
		found := false
		for _, g := range hooks[event].([]any) {
			group := g.(map[string]any)
			if group["hooks"].([]any)[0].(map[string]any)["command"] != command {
				continue
			}
			found = true
			if tools := strings.Split(group["matcher"].(string), "|"); !slices.Contains(tools, "Bash") || !slices.Contains(tools, "PowerShell") {
				t.Fatalf("%s matcher = %v, want both shells Claude Code has", event, tools)
			}
		}
		if !found {
			t.Fatalf("%s has no %q hook: its command string must never change", event, command)
		}
	}
}

func TestManagedFiles(t *testing.T) {
	for _, p := range []string{".mcp.json", ".claude/settings.local.json", ".codex/hooks.json", ".cursor/hooks.json", ".claude/settings.local.json.mora-bak",
		".claude/rules/mora.md", ".cursor/rules/mora.mdc", "AGENTS.md", "AGENTS.md.mora-bak"} {
		if !Managed(p) {
			t.Errorf("Managed(%q) = false", p)
		}
	}
	for _, p := range []string{"src/.mcp.json", ".claude/settings.json", "main.go", ".claude/rules/style.md", "docs/AGENTS.md"} {
		if Managed(p) {
			t.Errorf("Managed(%q) = true", p)
		}
	}
}
