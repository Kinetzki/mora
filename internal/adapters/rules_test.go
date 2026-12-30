package adapters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func changeFor(t *testing.T, changes []Change, path string) Change {
	t.Helper()
	for _, c := range changes {
		if c.Path == path {
			return c
		}
	}
	t.Fatalf("no change reported for %s in %v", path, changes)
	return Change{}
}

func TestInstallWritesEachAgentsRules(t *testing.T) {
	env := testEnv(t)
	tests := []struct {
		agent  Adapter
		path   string
		starts string
	}{
		{Claude{}, Claude{}.rulesPath(env), "<!-- managed by mora"},
		{Cursor{}, Cursor{}.rulesPath(env), "---\ndescription: "},
		{Codex{}, Codex{}.rulesPath(env), rulesBegin + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.agent.Name(), func(t *testing.T) {
			changes, err := tt.agent.Install(env)
			if err != nil {
				t.Fatal(err)
			}
			if c := changeFor(t, changes, tt.path); !strings.Contains(c.Action, "safe to commit") {
				t.Fatalf("install reported %q; the developer should hear the file can be committed", c)
			}
			text, err := os.ReadFile(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(text), tt.starts) || strings.Count(string(text), ruleText) != 1 {
				t.Fatalf("%s =\n%s", tt.path, text)
			}
			if strings.Contains(string(text), env.Token) || strings.Contains(string(text), "192.168.1.20") {
				t.Fatalf("%s names the hub or the token; it is meant to be committed:\n%s", tt.path, text)
			}

			changes, err = tt.agent.Install(env)
			if err != nil {
				t.Fatal(err)
			}
			if c := changeFor(t, changes, tt.path); c.Action != "unchanged" {
				t.Fatalf("a second install reported %q; the file would churn in every clone", c)
			}

			if _, err := tt.agent.Uninstall(env); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(tt.path); !os.IsNotExist(err) {
				t.Fatalf("%s is still there after uninstall (%v)", tt.path, err)
			}
		})
	}
}

func TestCursorRulesAlwaysApply(t *testing.T) {
	front, body, ok := strings.Cut(strings.TrimPrefix(cursorRules(), "---\n"), "\n---\n")
	if !ok || !strings.Contains("\n"+front+"\n", "\nalwaysApply: true\n") {
		t.Fatalf("frontmatter = %q; without alwaysApply Cursor loads the rule only when it thinks it fits", front)
	}
	if !strings.Contains(body, ruleText) {
		t.Fatalf("body = %q", body)
	}
}

func TestRulesInAgentsFileLeaveTheTeamsTextAlone(t *testing.T) {
	env := testEnv(t)
	path := Codex{}.rulesPath(env)
	const before = "# Team rules\n\nUse tabs."
	mustWrite(t, path, before)

	for range 2 {
		if _, err := (Codex{}).Install(env); err != nil {
			t.Fatal(err)
		}
	}
	text, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(text), before+"\n\n"+rulesBegin) || strings.Count(string(text), rulesBegin) != 1 {
		t.Fatalf("AGENTS.md after two installs =\n%s", text)
	}
	if got, err := os.ReadFile(path + backupSuffix); err != nil || string(got) != before {
		t.Fatalf("backup = %q, %v; want the file as the team had it", got, err)
	}

	// The team writes below mora's block, and an older mora wrote other rules.
	const after = "\n## Reviews\n\nTwo approvals.\n"
	older := strings.Replace(string(text), ruleText, "Old rules.\n", 1) + after
	mustWrite(t, path, older)
	os.Remove(path + backupSuffix)
	if _, err := (Codex{}).Install(env); err != nil {
		t.Fatal(err)
	}
	text, _ = os.ReadFile(path)
	if !strings.HasPrefix(string(text), before) || !strings.HasSuffix(string(text), after) ||
		strings.Count(string(text), ruleText) != 1 || strings.Contains(string(text), "Old rules.") {
		t.Fatalf("AGENTS.md after an upgrade =\n%s", text)
	}
	if found := backups(t, env.RepoRoot); len(found) != 0 {
		t.Fatalf("backups %v of a file that already held mora's block", found)
	}

	if _, err := (Codex{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}
	text, _ = os.ReadFile(path)
	if strings.Contains(string(text), "mora") || !strings.HasPrefix(string(text), before) || !strings.HasSuffix(string(text), after) {
		t.Fatalf("AGENTS.md after uninstall =\n%s", text)
	}
}

// A bad merge or a hand edit can lose one of mora's two marker lines.
func TestALostMarkerCostsNoneOfTheTeamsText(t *testing.T) {
	const team, more = "# Our rules\n\nNever push to main.\n", "\n## Reviews\n\nTwo approvals.\n"
	block := rulesBegin + "\n" + ruleText + rulesEnd + "\n"
	for name, before := range map[string]string{
		"the end marker":                     rulesBegin + "\n" + team + more,
		"the begin marker":                   team + rulesEnd + "\n" + more,
		"an end marker, with a block behind": rulesBegin + "\n" + team + more + "\n" + block,
		"a begin marker, with a block after": team + rulesEnd + "\n" + more + "\n" + block,
	} {
		t.Run(name, func(t *testing.T) {
			env := testEnv(t)
			path := Codex{}.rulesPath(env)
			mustWrite(t, path, before)
			kept := func(did string, blocks int) {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				text := string(data)
				if !strings.Contains(text, team) || !strings.Contains(text, more) || strings.Count(text, ruleText) != blocks {
					t.Fatalf("AGENTS.md after %s, want the team's text and mora's rules %d times:\n%s", did, blocks, text)
				}
			}
			for _, did := range []string{"an install", "a second install"} {
				if _, err := (Codex{}).Install(env); err != nil {
					t.Fatal(err)
				}
				kept(did, 1)
			}
			if _, err := (Codex{}).Uninstall(env); err != nil {
				t.Fatal(err)
			}
			kept("an uninstall", 0)
		})
	}
}

func TestRulesFilesThatAreNotMorasAreKept(t *testing.T) {
	env := testEnv(t)
	path := Claude{}.rulesPath(env)
	const own = "# mora\n\nNotes about the mora command, written by the team.\n"
	mustWrite(t, path, own)

	if _, err := (Claude{}).Uninstall(env); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != own {
		t.Fatalf("uninstall changed a rules file mora never wrote: %q", got)
	}

	if _, err := (Claude{}).Install(env); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path + backupSuffix); err != nil || string(got) != own {
		t.Fatalf("backup = %q, %v; install replaced the team's file without keeping it", got, err)
	}
}

func TestAnOlderRulesFileIsReplacedWithoutABackup(t *testing.T) {
	env := testEnv(t)
	for _, path := range []string{Claude{}.rulesPath(env), Cursor{}.rulesPath(env)} {
		mustWrite(t, path, wholeFileNote("claude")+"Rules from an older mora.\n")
	}
	for _, a := range []Adapter{Claude{}, Cursor{}} {
		if _, err := a.Install(env); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{Claude{}.rulesPath(env), Cursor{}.rulesPath(env)} {
		if got, _ := os.ReadFile(path); !strings.Contains(string(got), ruleText) || strings.Contains(string(got), "older mora") {
			t.Fatalf("%s = %q", filepath.Base(path), got)
		}
	}
	if found := backups(t, env.RepoRoot); len(found) != 0 {
		t.Fatalf("backups %v of mora's own rules; they would sit untracked in every clone", found)
	}
}
