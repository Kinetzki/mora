package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/client"
)

// stubHub answers every request with reply and records the paths asked for.
func stubHub(t *testing.T, reply any) (url string, calls func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
		json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func sessionOf(t *testing.T, p *person) *client.Session {
	t.Helper()
	sess, err := client.Find(p.home, p.root)
	if err != nil {
		t.Fatalf("%s's session: %v", p.name, err)
	}
	return sess
}

// T-CLI-01
func TestInvitePrintsAShortCodeWhole(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	for _, code := range []string{"", "abc", "abcdef"} {
		url, _ := stubHub(t, api.InviteResponse{Code: code, URL: "http://127.0.0.1:7420/j/" + code, ExpiresAt: time.Now().Add(time.Hour)})
		pointSessionAt(t, alice, url)
		exit, out, errOut := alice.run("", "invite")
		if exit != ExitOK || !strings.Contains(out, "mora invite --revoke "+code+")") {
			t.Fatalf("invite with the code %q: exit %d, stdout %q, stderr %q", code, exit, out, errOut)
		}
	}
}

func TestWhatACommandSaysWhenItCouldNotDoItsPart(t *testing.T) {
	t.Parallel()
	alice, bob := pair(t)
	if code, _, errOut := alice.run("", "kick", "nobody"); code != ExitError || !strings.Contains(errOut, `not found: nobody named "nobody"`) {
		t.Errorf("kicking somebody who isn't there: exit %d, %q", code, errOut)
	}
	alice.mustRun("invite", "--revoke", "all")
	if code, _, errOut := alice.run("", "invite", "--revoke", "all"); code != ExitError || !strings.Contains(errOut, "no invite link is open") {
		t.Errorf("revoking what isn't there: exit %d, %q", code, errOut)
	}

	hubURL, sess := sessionOf(t, bob).HubURL, *sessionOf(t, bob)
	const released = "Your files were released"
	pointSessionAt(t, bob, "http://127.0.0.1:1")
	if code, out, errOut := bob.run("", "leave"); code != ExitOK || !strings.Contains(errOut, "will expire on their own") || !strings.Contains(out, "Left the session.") || strings.Contains(out, released) {
		t.Errorf("leaving while the hub is away: exit %d, %q, %q", code, out, errOut)
	}
	rejoin := func() {
		t.Helper()
		back := sess
		back.HubURL = hubURL
		if err := back.Save(); err != nil {
			t.Fatal(err)
		}
	}
	rejoin()
	if out := bob.mustRun("leave"); !strings.Contains(out, released) {
		t.Errorf("leaving: %q", out)
	}
	rejoin()
	if out := bob.mustRun("leave"); !strings.Contains(out, "over already") || strings.Contains(out, released) {
		t.Errorf("leaving again: %q", out)
	}
}

// T-CLI-02
func TestGitHooksSkipAHubThatJustFailed(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	url, calls := stubHub(t, api.CheckFilesResponse{})
	pointSessionAt(t, alice, url)
	writeFile(t, alice.root, "src/b.go", "package src // changed\n")
	gitCmd(t, alice.root, "add", "src/b.go")

	alice.mustRun("git", "pre-commit")
	if got := calls(); len(got) != 1 {
		t.Fatalf("calls with the breaker closed = %v, want the pre-commit check", got)
	}
	sess := sessionOf(t, alice)
	sess.HubDownAt = time.Now()
	if err := sess.Save(); err != nil {
		t.Fatal(err)
	}
	alice.mustRun("git", "pre-commit")
	if got := calls(); len(got) != 1 {
		t.Fatalf("calls with the breaker open = %v; a git hook must not wait for a hub that just failed", got)
	}
}

// T-CLI-03
func TestGitHookOpensTheBreakerWhenTheHubIsUnreachable(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	pointSessionAt(t, alice, "http://127.0.0.1:1")
	writeFile(t, alice.root, "src/b.go", "package src // changed\n")
	gitCmd(t, alice.root, "commit", "-qam", "change b")

	if code, _, errOut := alice.run("", "git", "post-commit"); code != ExitOK || errOut != "" {
		t.Fatalf("post-commit with the hub down: exit %d, stderr %q; want it quiet", code, errOut)
	}
	if sess := sessionOf(t, alice); !sess.Breaking(time.Now()) {
		t.Fatalf("hubDownAt = %v; the next git hook would wait for the dead hub again", sess.HubDownAt)
	}
}

// T-CLI-04
func TestJoinDoesNotClaimMorasOwnFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	for _, name := range []string{".mcp.json", ".claude/settings.local.json", ".codex/hooks.json", ".cursor/hooks.json", "notes.json.mora-bak"} {
		writeFile(t, bob.root, name, "{}\n")
	}
	writeFile(t, bob.root, "src/b.go", "package src // bob's work in progress\n")

	out := bob.mustRun("join", link, "--agents", "none", "--name", "bob")
	if !strings.Contains(out, "1 file(s) you already have modified are off limits to teammates") {
		t.Fatalf("join output: %s\nwant only src/b.go protected", out)
	}
	var st api.StatusResponse
	if err := json.Unmarshal([]byte(alice.mustRun("status", "--json")), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Leases) != 1 || st.Leases[0].Path != "src/b.go" {
		t.Fatalf("leases = %+v; mora's wiring files are in every clone and are nobody's work", st.Leases)
	}
}

// T-CLI-05
func TestGitHooksInALinkedWorktreeGoWhereGitRunsThem(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	worktree := filepath.Join(t.TempDir(), "wt")
	gitCmd(t, bob.root, "worktree", "add", "-q", "-b", "feature", worktree)
	inWorktree := *bob
	inWorktree.root = worktree

	inWorktree.mustRun("join", link, "--agents", "none", "--name", "bob")
	hooks := gitCmd(t, worktree, "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	data, err := os.ReadFile(filepath.Join(hooks, "post-commit"))
	if err != nil || !strings.Contains(string(data), "mora git post-commit") {
		t.Fatalf("%s/post-commit = %q, %v; git runs a worktree's hooks from there", hooks, data, err)
	}
	if _, out, _ := inWorktree.run("", "doctor"); !strings.Contains(out, "git hooks are installed") {
		t.Fatalf("doctor in the worktree:\n%s", out)
	}
}

func TestAgentTaskSaysWhatASessionIsWorkingOn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	link, _ := startHost(t, alice)
	bob.mustRun("join", link, "--agents", "none", "--name", "bob")

	if code, _, errOut := bob.run("", "agent", "task"); code != ExitUsage || !strings.Contains(errOut, "mora agent task") {
		t.Fatalf("task with no description: exit %d, stderr %q", code, errOut)
	}
	if out := bob.mustRun("agent", "task", "rate", "limits", "for", "the", "bidding", "API"); !strings.Contains(out, "Task recorded.") {
		t.Fatalf("task: %s", out)
	}
	if out := alice.mustRun("status"); !strings.Contains(out, "Working on:") || !strings.Contains(out, "rate limits for the bidding API") {
		t.Fatalf("alice's status doesn't show bob's task:\n%s", out)
	}

	bob.mustRun("agent", "claim", "src/b.go", "--intent", "rate limits")
	code, out, errOut := bob.run("", "agent", "task", "checkout page layout", "--json")
	var res api.TaskResponse
	if err := json.Unmarshal([]byte(out), &res); code != ExitOK || err != nil {
		t.Fatalf("task --json: exit %d, %v, stdout %q, stderr %q", code, err, out, errOut)
	}
	if res.Previous != "rate limits for the bidding API" || len(res.Holding) != 1 || res.Holding[0] != "src/b.go" {
		t.Fatalf("response = %+v; want the last task and the file still held from it", res)
	}
	var st api.StatusResponse
	if err := json.Unmarshal([]byte(alice.mustRun("status", "--json")), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Tasks) != 1 || st.Tasks[0].Name != "bob" || st.Tasks[0].Task != "checkout page layout" {
		t.Fatalf("tasks = %+v, want bob's one current task", st.Tasks)
	}
}
