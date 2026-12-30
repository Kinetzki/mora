package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// mergeWithAConflict leaves p in the middle of a merge that both sides changed
// src/a.go in.
func mergeWithAConflict(t *testing.T, p *person) {
	t.Helper()
	gitCmd(t, p.root, "checkout", "-qb", "side")
	writeFile(t, p.root, "src/a.go", "package src // side\n")
	gitCmd(t, p.root, "commit", "-qam", "side")
	gitCmd(t, p.root, "checkout", "-q", "main")
	writeFile(t, p.root, "src/a.go", "package src // main\n")
	gitCmd(t, p.root, "commit", "-qam", "main")
	merge := exec.Command("git", "merge", "--no-edit", "side")
	merge.Dir = p.root
	_ = merge.Run()
	gitCmd(t, p.root, "rev-parse", "--verify", "MERGE_HEAD") // a merge that never started would make the next commit an ordinary one
}

// agentLeaves has an agent of p's change src/a.go and end its session, so the
// file stays blocked for teammates until it is committed.
func agentLeaves(t *testing.T, p *person, content string) {
	t.Helper()
	window := openWindow(p, "claude:1:1", "b1")
	window.edit("b1", "src/a.go")
	writeFile(t, p.root, "src/a.go", content)
	window.hook("post-edit", map[string]any{"session_id": "b1", "tool_name": "Edit", "tool_input": map[string]any{"file_path": "src/a.go"}})
	window.hook("session-end", map[string]any{"session_id": "b1"})
}

func TestACommitFreesWhatItHoldsAMergeToo(t *testing.T) {
	t.Parallel()
	for name, merge := range map[string]bool{"an ordinary commit": false, "a merge resolved by hand": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			alice, bob := pair(t)
			if merge {
				mergeWithAConflict(t, bob)
			}
			agentLeaves(t, bob, "package src // both\n")
			gitCmd(t, bob.root, "commit", "-qam", "done")
			bob.mustRun("git", "post-commit")

			sha := gitCmd(t, bob.root, "rev-parse", "HEAD")[:7]
			if l := leaseOf(t, alice, "src/a.go"); l != nil {
				t.Fatalf("alice is still kept off src/a.go, which bob committed in %s: %+v", sha, l)
			}
			if log := alice.mustRun("log", "src/a.go"); !strings.Contains(log, sha) {
				t.Fatalf("alice's log doesn't name %s: %s", sha, log)
			}
		})
	}
}

// A merge that takes one side of a file as it is doesn't list it: it brought
// nothing new. The change that kept the file blocked is gone all the same.
func TestAMergeFreesAFileThatTookTheOtherSide(t *testing.T) {
	t.Parallel()
	alice, skip := hosting(t)
	mergeWithAConflict(t, alice)
	agentLeaves(t, alice, "package src // side\n")
	writeFile(t, alice.root, "src/b.go", "package src // not committed\n")
	alice.mustRun("agent", "claim", "src/b.go", "--intent", "next")
	skip(3 * time.Minute)
	if l := leaseOf(t, alice, "src/a.go"); l == nil || !l.Parked {
		t.Fatalf("before the merge is committed: %+v, want src/a.go blocked for its changes", l)
	}
	gitCmd(t, alice.root, "add", "src/a.go")
	gitCmd(t, alice.root, "commit", "-qm", "theirs")
	alice.mustRun("git", "post-commit")

	if l := leaseOf(t, alice, "src/a.go"); l != nil {
		t.Fatalf("src/a.go has no changes any more and is still blocked: %+v", l)
	}
	if log := alice.mustRun("log", "src/a.go"); strings.Contains(log, gitCmd(t, alice.root, "rev-parse", "HEAD")[:7]) {
		t.Fatalf("the merge counts as a change to a file it took as it was: %s", log)
	}
	if l := leaseOf(t, alice, "src/b.go"); l == nil {
		t.Fatal("src/b.go isn't committed, and its lease is gone")
	}
}

// Git has made the commit by then, so all that mora can do about a failure is say it.
func TestACommitThatCannotBeReportedIsSaid(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		breakGit func(t *testing.T, root string)
		told     string
	}{
		"git can't read the commit": {func(t *testing.T, root string) {
			writeFile(t, root, ".git/HEAD", strings.Repeat("1", 40)+"\n")
		}, "couldn't read the commit just made, so teammates aren't told about it: "},
		"git can't list its files": {func(t *testing.T, root string) {
			writeFile(t, root, "src/a.go", "package src // changed\n")
			gitCmd(t, root, "commit", "-qam", "change a")
			tree := gitCmd(t, root, "rev-parse", "HEAD^{tree}")
			if err := os.Remove(filepath.Join(root, ".git", "objects", tree[:2], tree[2:])); err != nil {
				t.Fatal(err)
			}
		}, "so teammates aren't told about it: "},
		"git can't list what a merge leaves uncommitted": {func(t *testing.T, root string) {
			gitCmd(t, root, "commit", "-qam", "both")
			gitCmd(t, root, "config", "status.showUntrackedFiles", "nonsense") // only git status reads it
		}, "couldn't list what is still uncommitted: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			alice := newPerson(t, newOrigin(t), "alice")
			startHost(t, alice)
			mergeWithAConflict(t, alice)
			tt.breakGit(t, alice.root)
			if code, _, errOut := alice.run("", "git", "post-commit"); code != ExitOK || !strings.Contains(errOut, tt.told) {
				t.Fatalf("exit %d, %q, want %q", code, errOut, tt.told)
			}
		})
	}
}

func TestACommitThatIsReportedInPartSaysWhatItFreed(t *testing.T) {
	t.Parallel()
	alice := newPerson(t, newOrigin(t), "alice")
	startHost(t, alice)
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) > 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"released":["gen/0000.go"]}`)
	}))
	t.Cleanup(srv.Close)
	pointSessionAt(t, alice, srv.URL)
	for i := range maxHookPaths + 1 {
		writeFile(t, alice.root, fmt.Sprintf("gen/%04d.go", i), "package gen\n")
	}
	gitCmd(t, alice.root, "add", ".")
	gitCmd(t, alice.root, "commit", "-qm", "generate")

	code, _, errOut := alice.run("", "git", "post-commit")
	if code != ExitOK || !strings.Contains(errOut, "released gen/0000.go now that the work is committed") || !strings.Contains(errOut, "500") {
		t.Fatalf("exit %d, %q, want what was freed and what went wrong", code, errOut)
	}
}

func TestACommitOfAnySizeFreesItsFiles(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		files int
		told  string
	}{
		"as many as fit one call":    {maxHookPaths, "released gen/0000.go, gen/0001.go, gen/0002.go, gen/0003.go, gen/0004.go and 195 more now that"},
		"one more":                   {maxHookPaths + 1, "and 196 more now that"},
		"more than what is reported": {maxCommitFiles + 1, "this commit holds 2001 files, and teammates are told about the first 2000"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin := newOrigin(t)
			alice, bob := newPerson(t, origin, "alice"), newPerson(t, origin, "bob")
			link, _ := startHost(t, alice)
			generate := func(from, to int) {
				for i := from; i < to; i++ {
					writeFile(t, bob.root, fmt.Sprintf("gen/%04d.go", i), "package gen\n")
				}
			}
			held := min(tt.files, maxHookPaths+1) // one person can't hold all 2,001
			generate(tt.files-held, tt.files)     // the last ones, which a report cut short leaves out
			bob.mustRun("join", link, "--agents", "none", "--name", "bob")
			generate(0, tt.files-held)
			if n := len(leasesOf(t, alice)); n != held {
				t.Fatalf("bob holds %d files after joining, want %d", n, held)
			}
			gitCmd(t, bob.root, "add", ".")
			gitCmd(t, bob.root, "commit", "-qm", "generate")
			code, _, errOut := bob.run("", "git", "post-commit")
			if code != ExitOK || !strings.Contains(errOut, tt.told) {
				t.Errorf("exit %d, %q, want %q", code, errOut, tt.told)
			}
			if left := leasesOf(t, alice); len(left) > 0 {
				t.Fatalf("%d of %d committed files are still blocked, such as %s", len(left), tt.files, left[0].Path)
			}
		})
	}
}
