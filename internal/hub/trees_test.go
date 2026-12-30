package hub

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"mora/internal/api"
)

// in is c calling about a linked work tree of its clone, as an escaped path.
func (c *client) in(tree string) *client {
	w := *c
	w.tree = url.PathEscape(tree)
	return &w
}

func TestATurnEndsTheChangesOfItsOwnWorkTreeOnly(t *testing.T) {
	th := newTestHub(t)
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:2:2", "b1")
	feat := bob.in(".claude/worktrees/größe 1") // names outside ASCII have to survive the header
	bob.hook("pre-edit", api.HookRequest{Session: "b1", Agent: "claude", Branch: "main", Paths: []string{"src/main.go"}})
	feat.hook("pre-edit", api.HookRequest{Session: "b1", Agent: "claude", Branch: "feat", Paths: []string{"src/feat.go"}})
	bob.endTurn("b1", api.SourceFinished, "src/main.go")
	th.pass(3 * time.Minute)

	user := *feat
	user.agent = ""
	stop := func(c *client, req api.HookRequest) []string {
		t.Helper()
		trees := c.hook("stop", req).Trees
		slices.Sort(trees)
		return trees
	}
	if got, want := stop(bob, api.HookRequest{Dirty: []string{"src/main.go"}, Complete: true}), []string{"", ".claude/worktrees/größe 1"}; !slices.Equal(got, want) {
		t.Errorf("changes are in %q, want %q", got, want)
	}
	if got, want := th.files(), "src/feat.go left, src/main.go left"; got != want {
		t.Fatalf("after the clone's snapshot: %s, want %s", got, want)
	}
	stop(&user, api.HookRequest{}) // a list that isn't complete proves nothing
	if got, want := th.files(), "src/feat.go left, src/main.go left"; got != want {
		t.Fatalf("after an incomplete one of the work tree: %s, want %s", got, want)
	}
	user.complete = true
	if got := stop(&user, api.HookRequest{}); !slices.Equal(got, []string{""}) {
		t.Errorf("changes are in %q, want only the clone itself", got)
	}
	if got, want := th.files(), "src/main.go left"; got != want {
		t.Fatalf("after a complete one: %s, want %s", got, want)
	}
}

func TestAListOfModifiedFilesShowsNobodyAtWork(t *testing.T) {
	th := newTestHub(t)
	if s := th.alice.do(http.MethodPost, "/v1/task", api.TaskRequest{Description: "review by hand"}, nil); s != http.StatusOK {
		t.Fatalf("task: status %d", s)
	}
	th.tick(th.h.cfg.State.MaxAge - time.Minute)
	th.alice.hook("stop", api.HookRequest{Complete: true})
	th.tick(2 * time.Minute)
	if tasks := th.alice.status().Tasks; len(tasks) != 0 {
		t.Errorf("a list of files kept a task alive: %+v", tasks)
	}
}

func TestASessionInAWorkTreeLeavesTheClonesBranchAlone(t *testing.T) {
	th := newTestHub(t)
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:2:2", "b1") // on main
	feat := bob.in(".claude/worktrees/feat")
	feat.hook("session-start", api.HookRequest{Session: "b1", Agent: "claude", Branch: "feat", Source: "resume"})
	feat.hook("prompt", api.HookRequest{Session: "b1", Agent: "claude", Branch: "feat"})
	feat.hook("post-edit", api.HookRequest{Session: "b1", Agent: "claude", Branch: "feat", Paths: []string{"src/feat.go"}})
	feat.hook("shell-diff", api.HookRequest{Session: "b1", Agent: "claude", Branch: "feat", Paths: []string{"src/gen.go"}})
	for path, body := range map[string]any{
		"/v1/claim":      api.ClaimRequest{Paths: []string{"src/next.go"}, Intent: "x", Branch: "feat"},
		"/v1/wait":       api.WaitRequest{Paths: []string{"src/next.go"}, Branch: "feat"},
		"/v1/git/commit": api.CommitRequest{Sha: "abc1234", Branch: "feat", Files: []api.CommitFile{{Path: "src/done.go"}}},
	} {
		if s := feat.do(http.MethodPost, path, body, nil); s != http.StatusOK {
			t.Fatalf("%s: status %d", path, s)
		}
	}
	// A call that names no branch is on the one the clone was last seen on.
	if s := bob.do(http.MethodPost, "/v1/claim", api.ClaimRequest{Paths: []string{"src/main.go"}, Intent: "x"}, nil); s != http.StatusOK {
		t.Fatalf("claim: status %d", s)
	}
	for _, l := range bob.status().Leases {
		if want := map[bool]string{true: "main", false: "feat"}[l.Path == "src/main.go"]; l.Branch != want {
			t.Errorf("%s is held on %s, want %s", l.Path, l.Branch, want)
		}
	}
}

// Taken for one about the clone itself, such a call could free what is still
// changed there.
func TestAWorkTreeThatCannotBeReadFailsTheCall(t *testing.T) {
	th := newTestHub(t)
	bob := windowOf(th.join("bob", "/home/bob/repo"), "claude:2:2", "b1")
	bob.hook("pre-edit", api.HookRequest{Session: "b1", Agent: "claude", Branch: "main", Paths: []string{"src/a.go"}})
	bob.endTurn("b1", api.SourceFinished, "src/a.go")
	th.pass(3 * time.Minute)

	files := []string{"src/a.go"}
	calls := map[string]any{
		"/v1/hook/stop":          api.HookRequest{Session: "b1", Complete: true},
		"/v1/hook/pre-edit":      api.HookRequest{Session: "b1", Branch: "feat", Paths: files},
		"/v1/hook/session-start": api.HookRequest{Session: "b1", Branch: "feat"},
		"/v1/claim":              api.ClaimRequest{Paths: files, Intent: "x"},
		"/v1/wait":               api.WaitRequest{Paths: files},
		"/v1/git/commit":         api.CommitRequest{Sha: "abc1234", Branch: "feat", Files: []api.CommitFile{{Path: "src/a.go"}}},
	}
	for _, tree := range []string{"%zz", "..%2Fother", "%2Fetc", "C%3A%2Fx", "a%2F%2Fb", "a%0Ab", "%E2%80%AEa"} {
		who := *bob
		who.tree, who.complete = tree, true
		for path, body := range calls {
			if s := who.do(http.MethodPost, path, body, nil); s != http.StatusBadRequest {
				t.Errorf("%s about %s: status %d, want 400", path, tree, s)
			}
		}
		cs, err := connectMCPAs(t, th, bearerTransport{token: bob.token, agent: bob.agent, tree: tree})
		if err != nil {
			t.Fatal(err)
		}
		if text, failed := callText(t, cs, "claim_scope", map[string]any{"paths": files, "intent": "x"}); !failed {
			t.Errorf("claim_scope about %s: %s", tree, text)
		}
	}
	if got, want := th.files(), "src/a.go left"; got != want {
		t.Fatalf("afterwards: %s, want %s", got, want)
	}
}
