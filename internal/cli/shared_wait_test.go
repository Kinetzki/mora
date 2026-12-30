package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/pathkey"
)

func TestSharedFilesFromTheRepository(t *testing.T) {
	tests := map[string]struct {
		file    string // "" means there is none
		shared  string
		locked  string
		wantErr string
	}{
		"no file":              {"", "go.sum", "docs/CHANGELOG.md", ""},
		"adds":                 {`{"shared": ["docs/CHANGELOG.md", "gen/"]}`, "gen/a/b.ts", "src/a.go", ""},
		"keeps the defaults":   {`{"shared": ["gen/"]}`, "web/package-lock.json", "src/a.go", ""},
		"takes a default out":  {`{"shared": ["!go.sum"]}`, "yarn.lock", "go.sum", ""},
		"byte order mark":      {"\xef\xbb\xbf{\"shared\": [\"gen/\"]}\r\n", "gen/a.ts", "src/a.go", ""},
		"empty object":         {`{}`, "go.sum", "src/a.go", ""},
		"misspelt field":       {`{"shraed": ["gen/"]}`, "", "", `unknown field "shraed"`},
		"wrong type":           {`{"shared": "gen/"}`, "", "", "it should look like"},
		"not JSON":             {`shared: gen/`, "", "", "it should look like"},
		"more after the end":   {`{"shared": []} {"shared": ["gen/"]}`, "", "", "more text after"},
		"pattern that escapes": {`{"shared": ["../secrets"]}`, "", "", `"../secrets"`},
		"too many":             {`{"shared": [` + strings.Repeat(`"a",`, 200) + `"a"]}`, "", "", "201 shared patterns"},
		"too large":            {`{"shared": ["` + strings.Repeat("a", 70<<10) + `"]}`, "", "", "larger than 64 KB"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.file != "" {
				writeFile(t, dir, repoConfigName, tt.file)
			}
			ps, _, err := sharedFiles(dir)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), repoConfigName) {
					t.Fatalf("err = %v, want one naming %s and saying %q", err, repoConfigName, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !ps.Match(pathkey.MustParse(tt.shared)) || ps.Match(pathkey.MustParse(tt.locked)) {
				t.Fatalf("%s should be shared and %s shouldn't", tt.shared, tt.locked)
			}
		})
	}
}

func TestHostRefusesABrokenRepoConfigBeforeStartingAHub(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	writeFile(t, alice.root, repoConfigName, `{"sharde": []}`)
	var out, errOut syncBuffer
	env := alice.env("", &out, &errOut)
	env.StartHub = func(string, []string, string) (*hubProcess, error) {
		t.Fatal("a hub was started")
		return nil, nil
	}
	if code := Main(context.Background(), env, []string{"host", "--listen", "127.0.0.1", "--agents", "none"}); code != ExitError || !strings.Contains(errOut.String(), `.mora.json: json: unknown field "sharde"`) {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
}

func TestADependencyAddedOnBothSidesBlocksNobody(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := newOrigin(t)
	alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
	writeFile(t, alice.root, repoConfigName, `{"shared": ["docs/CHANGELOG.md"]}`)
	link, _ := startHost(t, alice)
	writeFile(t, bob.root, "go.sum", "bob's dependency\n") // modified before joining
	if out := bob.mustRun("join", link, "--agents", "none", "--name", "bob"); strings.Contains(out, "Claimed") {
		t.Fatalf("join says it claimed a file nobody can hold:\n%s", out)
	}

	edit := func(file string) string {
		code, out, errOut := alice.run(hookPayload(t, alice.root, file), "hook", "claude", "pre-edit")
		if code != ExitOK || strings.Contains(out, "deny") {
			t.Fatalf("alice editing %s: exit %d, %s, %s", file, code, out, errOut)
		}
		return out
	}
	if out := edit("go.sum"); !strings.Contains(out, "bob changed go.sum, but it isn't committed yet. It is a shared file") {
		t.Fatalf("alice isn't told about bob's go.sum: %q", out)
	}
	bob.mustRun("agent", "claim", "docs/CHANGELOG.md", "--intent", "release notes")
	edit("docs/CHANGELOG.md")
	for _, f := range []string{"go.sum", "docs/CHANGELOG.md"} {
		if l := leaseOf(t, bob, f); l != nil {
			t.Fatalf("%s is shared, but %s holds it", f, l.Name)
		}
	}
	if out := alice.mustRun("agent", "check", "go.sum"); !strings.Contains(out, "shared:  go.sum") {
		t.Fatalf("check = %q", out)
	}
	if out := bob.mustRun("agent", "release", "go.sum", "--summary", "added a driver"); !strings.Contains(out, "the summary was recorded") {
		t.Fatalf("release = %q", out)
	}
	if out := alice.mustRun("log", "go.sum"); !strings.Contains(out, "added a driver") {
		t.Fatalf("log = %q", out)
	}
}

type waitResult struct {
	code     int
	out, err string
}

func startWait(p *person, args ...string) <-chan waitResult {
	return inBackground(p, append([]string{"agent", "wait"}, args...)...)
}

func inBackground(p *person, args ...string) <-chan waitResult {
	done := make(chan waitResult, 1)
	go func() {
		code, out, errOut := p.run("", args...)
		done <- waitResult{code, out, errOut}
	}()
	return done
}

func waitFor(t *testing.T, done <-chan waitResult) waitResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(20 * time.Second):
		t.Fatal("the command in the background didn't return")
		return waitResult{}
	}
}

// inLine blocks until someone waits for file.
func inLine(t *testing.T, p *person, file string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if l := leaseOf(t, p, file); l != nil && l.Waiting > 0 {
			return
		}
	}
	t.Fatalf("nobody waits for %s", file)
}

func TestWaitReturnsWhenTheFileIsFree(t *testing.T) {
	alice, bob := pair(t)
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")

	done := startWait(bob, "src/a.go", "src/b.go")
	inLine(t, alice, "src/a.go")
	select {
	case r := <-done:
		t.Fatalf("returned while alice holds the file: %+v", r)
	default:
	}
	alice.mustRun("agent", "release", "src/a.go", "--summary", "Foo is now Bar")
	r := waitFor(t, done)
	if r.code != ExitOK || !strings.Contains(r.out, "free:    src/a.go") || !strings.Contains(r.out, "Claim them before you edit") {
		t.Fatalf("exit %d\n%s\n%s", r.code, r.out, r.err)
	}
	if out := alice.mustRun("status"); strings.Contains(out, "HOLDER") {
		t.Fatalf("waiting claimed something:\n%s", out)
	}
}

func TestWaitGivesUp(t *testing.T) {
	alice, bob := pair(t)
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "rename Foo")
	if code, out, _ := bob.run("", "agent", "wait", "src/a.go", "--timeout", "0s"); code != ExitDenied || !strings.Contains(out, "held by alice") || !strings.Contains(out, "Still blocked after") {
		t.Fatalf("out of time: exit %d, %s", code, out)
	}
	if code, _, _ := bob.run("", "agent", "wait"); code != ExitUsage {
		t.Fatalf("no file named: exit %d", code)
	}
	if code, _, _ := bob.run("", "agent", "wait", "src/a.go", "--timeout", "-1s"); code != ExitUsage {
		t.Fatalf("negative timeout: exit %d", code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut syncBuffer
	stopped := make(chan int, 1)
	go func() { stopped <- Main(ctx, bob.env("", &out, &errOut), []string{"agent", "wait", "src/a.go"}) }()
	inLine(t, alice, "src/a.go")
	cancel()
	if code := <-stopped; code == ExitOK {
		t.Fatal("an interrupted wait exited 0, which means the file is free")
	}

	done := startWait(bob, "src/a.go")
	time.Sleep(200 * time.Millisecond)
	alice.mustRun("kick", "bob")
	if r := waitFor(t, done); r.code != ExitNotJoined {
		t.Fatalf("after leaving the session: exit %d, %s", r.code, r.err)
	}

	pointSessionAt(t, alice, "http://127.0.0.1:1")
	if code, _, _ := alice.run("", "agent", "wait", "src/a.go"); code != ExitUnreachable {
		t.Fatalf("no hub: exit %d", code)
	}
}

func TestWaitEndsForTheAgentThatHasToYield(t *testing.T) {
	alice, bob := pair(t)
	alice.mustRun("agent", "claim", "src/a.go", "--intent", "backend")
	bob.mustRun("agent", "claim", "src/b.go", "--intent", "frontend")
	bobs := startWait(bob, "src/a.go")
	inLine(t, alice, "src/a.go")
	alices := startWait(alice, "src/b.go")

	r := waitFor(t, bobs)
	if r.code != ExitDenied || !strings.Contains(r.err, "should release src/b.go") || !strings.Contains(r.out, "release your file first") {
		t.Fatalf("bob: exit %d\n%s\n%s", r.code, r.out, r.err)
	}
	bob.mustRun("agent", "release", "src/b.go", "--summary", "gave way")
	if r := waitFor(t, alices); r.code != ExitOK {
		t.Fatalf("alice: exit %d\n%s\n%s", r.code, r.out, r.err)
	}
}

// Two windows of one developer: the wait has to see the other one's lease,
// which never blocks the developer themselves.
func TestAWindowCanWaitForTheOtherWindow(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	window1, window2 := *alice, *alice
	window1.agent, window2.agent = "claude:4100:1", "claude:4200:2"
	cs1, cs2 := connectMCPProxy(t, &window1), connectMCPProxy(t, &window2)
	claim := map[string]any{"paths": []string{"src/a.go"}, "intent": "backend"}
	callText(t, cs1, "claim_scope", claim)
	if got := callText(t, cs2, "claim_scope", claim); !strings.Contains(got, "as a background shell command and pick the task up again when it exits: mora agent wait src/a.go\n") {
		t.Fatalf("the denial doesn't say how to wait:\n%s", got)
	}
	done := startWait(&window2, "src/a.go")
	time.Sleep(300 * time.Millisecond)
	select {
	case r := <-done:
		t.Fatalf("window 2 didn't wait for window 1: %+v", r)
	default:
	}
	if got := callText(t, cs1, "check_workspace_intents", nil); !strings.Contains(got, `alice (claude 2) needs src/a.go for: "backend"`) {
		t.Fatalf("window 1 isn't told that window 2 waits:\n%s", got)
	}
	if got := callText(t, cs1, "release_scope", map[string]any{"paths": []string{"src/a.go"}, "summary": "done"}); strings.Contains(got, "needs src/a.go") {
		t.Fatalf("asked for a file it just released:\n%s", got)
	}
	if r := waitFor(t, done); r.code != ExitOK {
		t.Fatalf("window 2: exit %d, %s, %s", r.code, r.out, r.err)
	}
}

// A file can be free and still hold what another session has not committed.
func TestWaitForTheCommit(t *testing.T) {
	t.Parallel()
	alice, bob := pair(t)
	author, other := openWindow(alice, "claude:1:1", "a1"), openWindow(alice, "claude:2:2", "a2")
	author.mustRun("agent", "claim", "src/a.go", "src/b.go", "--intent", "rename Foo")
	writeFile(t, alice.root, "src/a.go", "package src // in progress\n")
	author.hook("post-edit", map[string]any{"session_id": "a1", "tool_name": "Edit", "tool_input": map[string]any{"file_path": "src/a.go"}})
	author.mustRun("agent", "release", "--all")

	files := []string{"src/a.go", "src/b.go"}
	other.mustRun(append([]string{"agent", "wait"}, files...)...)
	for who, tt := range map[*person]string{
		other: "src/a.go has uncommitted changes in this clone",
		bob:   "alice hasn't committed the changes to src/a.go yet",
	} {
		code, out, errOut := who.run("", append([]string{"agent", "wait", "--committed", "--timeout", "0s"}, files...)...)
		if code != ExitDenied || !strings.Contains(errOut, tt) || strings.Contains(errOut, "src/b.go") || !strings.Contains(out, "Still not committed after") {
			t.Errorf("%s before the commit: exit %d\n%s\n%s", who.name, code, out, errOut)
		}
		code, out, _ = who.run("", append([]string{"agent", "wait", "--committed", "--timeout", "0s", "--json"}, files...)...)
		var got api.ClaimResponse
		if err := json.Unmarshal([]byte(out), &got); err != nil || code != ExitDenied || got.Granted || len(got.Paths) != 2 || !slices.Contains(got.Paths[0].Warnings, tt) {
			t.Errorf("%s with --json: exit %d, %v\n%s", who.name, code, err, out)
		}
	}

	others, bobs := startWait(other, append(files, "--committed")...), startWait(bob, append(files, "--committed")...)
	time.Sleep(300 * time.Millisecond)
	gitCmd(t, alice.root, "commit", "-qam", "rename Foo")
	alice.mustRun("git", "post-commit")
	for name, done := range map[string]<-chan waitResult{"alice's other window": others, "bob": bobs} {
		if r := waitFor(t, done); r.code != ExitOK || !strings.Contains(r.out, "all changes to them are committed. Claim them before you edit") {
			t.Errorf("%s after the commit: %+v", name, r)
		}
	}

	if err := os.WriteFile(filepath.Join(alice.root, ".git", "index"), []byte("not an index"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := other.run("", "agent", "wait", "--committed", "src/a.go"); code != ExitError || strings.Contains(out, "are committed") || errOut == "" {
		t.Errorf("git can't tell: exit %d, %q, %q", code, out, errOut)
	}
}

// A wait gives up when the hub has been silent for a minute. That counts from the
// first question without an answer: the machine may have slept since the last one.
func TestWaitRidesOutAShortOutage(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		hub    string        // what becomes of each question: "." gets an answer, "x" loses its connection
		passes time.Duration // on bob's clock with each that does
		code   int
	}{
		"the connection drops once":     {".x", 0, ExitOK},
		"the machine slept for an hour": {".x", time.Hour, ExitOK},
		"for most of a minute":          {".xx", 50 * time.Second, ExitOK},
		"for more than a minute":        {".xxx", 40 * time.Second, ExitUnreachable},
		"two, with an answer between":   {".x.x", 70 * time.Second, ExitOK},
		"the hub was never there":       {"x", 0, ExitUnreachable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, bob := pair(t)
			var calls, passed atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				switch n := int(calls.Add(1)); {
				case n > len(tt.hub):
					w.Write([]byte(`{"granted": true, "paths": [{"path": "src/a.go", "outcome": "granted"}]}`))
				case tt.hub[n-1] == '.':
					w.Write([]byte(`{"granted": false, "paths": [{"path": "src/a.go", "outcome": "denied"}]}`))
				default:
					passed.Add(int64(tt.passes))
					panic(http.ErrAbortHandler)
				}
			}))
			t.Cleanup(srv.Close)
			pointSessionAt(t, bob, srv.URL)
			bob.now = func() time.Time { return time.Now().Add(time.Duration(passed.Load())) }

			wantCalls := int64(len(tt.hub))
			if tt.code == ExitOK {
				wantCalls++
			}
			if r := waitFor(t, startWait(bob, "src/a.go", "--timeout", "4h")); r.code != tt.code || calls.Load() != wantCalls {
				t.Fatalf("exit %d after %d questions, want %d after %d: %s", r.code, calls.Load(), tt.code, wantCalls, r.err)
			}
		})
	}
}

func TestWaitExplainsAnOlderHost(t *testing.T) {
	_, bob := pair(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	pointSessionAt(t, bob, srv.URL)
	if code, _, errOut := bob.run("", "agent", "wait", "src/a.go"); code != ExitError || !strings.Contains(errOut, "the host's mora is older") {
		t.Fatalf("exit %d, %s", code, errOut)
	}
}
