package hub

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mora/internal/api"
	"mora/internal/state"
)

var t0 = time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)

// testHub is a hub behind an httptest server with a clock tests move by hand.
type testHub struct {
	t     *testing.T
	h     *Hub
	srv   *httptest.Server
	mu    sync.Mutex
	now   time.Time
	alice *client // the host
}

type client struct {
	th       *testHub
	token    string
	name     string
	agent    string // the running agent the calls come from; "" for the developer
	wakes    bool   // that agent is started again once files it was denied are free
	tree     string // the header that names the work tree the calls are about; "" for the clone itself
	complete bool   // a call lists all files modified there
}

func newTestHub(t *testing.T, tweaks ...func(*Config)) *testHub {
	t.Helper()
	th := &testHub{t: t, now: t0}
	cfg := Config{
		State:             state.DefaultConfig(),
		RepoFingerprint:   "fp-1",
		IntegrationBranch: "origin/main",
		Now:               th.clock,
	}
	for _, tweak := range tweaks {
		tweak(&cfg)
	}
	th.h = New(cfg)
	th.srv = httptest.NewServer(th.h.Handler())
	t.Cleanup(th.srv.Close)
	th.h.cfg.PublicURL = th.srv.URL
	token, err := th.h.AddHost("alice", "C:/work/alice")
	if err != nil {
		t.Fatal(err)
	}
	th.alice = &client{th: th, token: token, name: "alice"}
	return th
}

func (th *testHub) clock() time.Time {
	th.mu.Lock()
	defer th.mu.Unlock()
	return th.now
}

func (th *testHub) tick(d time.Duration) {
	th.mu.Lock()
	defer th.mu.Unlock()
	th.now = th.now.Add(d)
}

// pass lets time go by with the hub running, whose sweeper calls in all the while.
// After a tick alone it looks as if the machine had slept.
func (th *testHub) pass(d time.Duration) {
	for ; d > 0; d -= 10 * time.Second {
		th.tick(min(d, 10*time.Second))
		th.h.mu.Lock()
		th.h.st.Advance(th.clock())
		th.h.mu.Unlock()
	}
}

// join redeems a fresh invite as name, with a clone at root.
func (th *testHub) join(name, root string) *client {
	th.t.Helper()
	code, _ := th.h.NewInvite(time.Hour, 0)
	var resp api.JoinResponse
	status := th.do("", http.MethodPost, "/v1/join", api.JoinRequest{Invite: code, Name: name, RepoFingerprint: "fp-1", RepoRoot: root}, &resp)
	if status != http.StatusOK {
		th.t.Fatalf("join %s: status %d", name, status)
	}
	return &client{th: th, token: resp.Token, name: name}
}

func (th *testHub) do(token, method, path string, body, out any) int {
	th.t.Helper()
	return (&client{th: th, token: token}).do(method, path, body, out)
}

// do sends a JSON request and decodes the response into out (if non-nil).
func (c *client) do(method, path string, body, out any) int {
	th := c.th
	th.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			th.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, th.srv.URL+path, rd)
	if err != nil {
		th.t.Fatal(err)
	}
	req.Header.Set(api.VersionHeader, api.Version)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.agent != "" {
		req.Header.Set(api.AgentHeader, c.agent)
	}
	if c.wakes {
		req.Header.Set(api.WakesHeader, "1")
	}
	if c.tree != "" {
		req.Header.Set(api.TreeHeader, c.tree)
	}
	if c.complete {
		req.Header.Set(api.CompleteHeader, "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		th.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			th.t.Fatalf("decode %s: %v", path, err)
		}
	}
	return resp.StatusCode
}

func (c *client) claim(paths ...string) api.ClaimResponse {
	c.th.t.Helper()
	var resp api.ClaimResponse
	if s := c.do(http.MethodPost, "/v1/claim", api.ClaimRequest{Paths: paths, Intent: c.name + "'s task", Branch: "main"}, &resp); s != http.StatusOK {
		c.th.t.Fatalf("%s claim: status %d", c.name, s)
	}
	return resp
}

func (c *client) hook(event string, req api.HookRequest) api.HookResponse {
	c.th.t.Helper()
	var resp api.HookResponse
	if s := c.do(http.MethodPost, "/v1/hook/"+event, req, &resp); s != http.StatusOK {
		c.th.t.Fatalf("%s hook %s: status %d", c.name, event, s)
	}
	return resp
}

func (c *client) status() api.StatusResponse {
	c.th.t.Helper()
	var resp api.StatusResponse
	if s := c.do(http.MethodGet, "/v1/status", nil, &resp); s != http.StatusOK {
		c.th.t.Fatalf("status: %d", s)
	}
	return resp
}

func errorCode(t *testing.T, th *testHub, token, method, path string, body any) (int, string) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, th.srv.URL+path, bytes.NewReader(b))
	req.Header.Set(api.VersionHeader, api.Version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var e api.ErrorBody
	_ = json.NewDecoder(resp.Body).Decode(&e)
	return resp.StatusCode, e.Error.Code
}

func TestJoin(t *testing.T) {
	th := newTestHub(t)
	code, _ := th.h.NewInvite(time.Hour, 1)
	tests := []struct {
		name     string
		req      api.JoinRequest
		wantCode int
	}{
		{name: "wrong repository", req: api.JoinRequest{Invite: code, Name: "bob", RepoFingerprint: "other"}, wantCode: http.StatusConflict},
		{name: "unknown invite", req: api.JoinRequest{Invite: "nope", Name: "bob", RepoFingerprint: "fp-1"}, wantCode: http.StatusForbidden},
		{name: "name taken", req: api.JoinRequest{Invite: code, Name: "ALICE", RepoFingerprint: "fp-1"}, wantCode: http.StatusConflict},
		{name: "ok", req: api.JoinRequest{Invite: code, Name: "bob", RepoFingerprint: "fp-1"}, wantCode: http.StatusOK},
		{name: "single-use invite is spent", req: api.JoinRequest{Invite: code, Name: "carol", RepoFingerprint: "fp-1"}, wantCode: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, _ := errorCode(t, th, "", http.MethodPost, "/v1/join", tt.req); got != tt.wantCode {
				t.Fatalf("status = %d, want %d", got, tt.wantCode)
			}
		})
	}

	t.Run("expired invite", func(t *testing.T) {
		code, _ := th.h.NewInvite(time.Minute, 0)
		th.tick(2 * time.Minute)
		if got, _ := errorCode(t, th, "", http.MethodPost, "/v1/join", api.JoinRequest{Invite: code, Name: "dave", RepoFingerprint: "fp-1"}); got != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", got)
		}
	})
	t.Run("an invite works until it expires and no longer", func(t *testing.T) {
		code, expires := th.h.NewInvite(time.Minute, 0)
		for _, tt := range []struct {
			name string
			left time.Duration
			want int
		}{{"erin", time.Millisecond, http.StatusOK}, {"frank", 0, http.StatusForbidden}} {
			th.tick(expires.Add(-tt.left).Sub(th.clock()))
			if got, _ := errorCode(t, th, "", http.MethodPost, "/v1/join", api.JoinRequest{Invite: code, Name: tt.name, RepoFingerprint: "fp-1"}); got != tt.want {
				t.Errorf("%s joins %s before it expires: status = %d, want %d", tt.name, tt.left, got, tt.want)
			}
		}
	})
}

func TestRequestGuards(t *testing.T) {
	th := newTestHub(t)
	tests := []struct {
		name     string
		mutate   func(r *http.Request)
		body     string
		wantCode int
	}{
		{name: "no version header", mutate: func(r *http.Request) { r.Header.Del(api.VersionHeader) }, wantCode: http.StatusUpgradeRequired},
		{name: "old version", mutate: func(r *http.Request) { r.Header.Set(api.VersionHeader, "0") }, wantCode: http.StatusUpgradeRequired},
		{name: "no token", mutate: func(r *http.Request) { r.Header.Del("Authorization") }, wantCode: http.StatusUnauthorized},
		{name: "bad token", mutate: func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, wantCode: http.StatusUnauthorized},
		{name: "cross-origin", mutate: func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }, wantCode: http.StatusForbidden},
		{name: "unknown field", body: `{"paths":["a.go"],"sneaky":true}`, wantCode: http.StatusBadRequest},
		{name: "trailing data", body: `{"paths":["a.go"]} {}`, wantCode: http.StatusBadRequest},
		{name: "invalid path", body: `{"paths":["../etc/passwd"]}`, wantCode: http.StatusBadRequest},
		{name: "too large", body: `{"paths":["` + strings.Repeat("a", api.MaxBodyBytes) + `"]}`, wantCode: http.StatusRequestEntityTooLarge},
		{name: "fine", body: `{"paths":["a.go"],"intent":"x"}`, wantCode: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := tt.body
			if body == "" {
				body = `{"paths":["a.go"]}`
			}
			req, _ := http.NewRequest(http.MethodPost, th.srv.URL+"/v1/claim", strings.NewReader(body))
			req.Header.Set(api.VersionHeader, api.Version)
			req.Header.Set("Authorization", "Bearer "+th.alice.token)
			if tt.mutate != nil {
				tt.mutate(req)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tt.wantCode {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.wantCode)
			}
		})
	}
}

func TestClaimDenyReleaseOverHTTP(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	th.alice.claim("src/auth.ts")

	denied := bob.claim("src/auth.ts")
	if denied.Granted || denied.Paths[0].Outcome != "denied" || denied.Paths[0].Holders[0].Name != "alice" {
		t.Fatalf("bob's claim = %+v, want denied by alice", denied)
	}

	var rel api.ReleaseResponse
	th.alice.do(http.MethodPost, "/v1/release", api.ReleaseRequest{Paths: []string{"src/auth.ts"}, Summary: "rotated tokens"}, &rel)
	if len(rel.Released) != 1 {
		t.Fatalf("release = %+v", rel)
	}
	granted := bob.claim("src/auth.ts")
	if !granted.Granted || len(granted.Paths[0].Records) != 1 || granted.Paths[0].Records[0].Summary != "rotated tokens" {
		t.Fatalf("bob's second claim = %+v, want granted with alice's record", granted)
	}
	if n := granted.Notices.Events; len(n) == 0 {
		t.Fatal("bob got no notices about alice's release")
	}
}

func TestAbsolutePathsAreRelativizedPerGuest(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", `C:\work\bob`)

	res := bob.claim(`c:\Work\Bob\src\a.go`)

	if !res.Granted || res.Paths[0].Path != "src/a.go" {
		t.Fatalf("claim = %+v, want src/a.go", res.Paths)
	}
	if got, _ := errorCode(t, th, bob.token, http.MethodPost, "/v1/claim", api.ClaimRequest{Paths: []string{`C:\work\alice\a.go`}}); got != http.StatusBadRequest {
		t.Fatalf("path outside bob's clone: status %d, want 400", got)
	}
}

func TestRelativize(t *testing.T) {
	tests := []struct {
		root, in, want string
		wantErr        bool
	}{
		{root: "/home/bob/repo", in: "src/a.go", want: "src/a.go"},
		{root: "/home/bob/repo", in: "./src/a.go", want: "src/a.go"},
		{root: "/home/bob/repo", in: "/home/bob/repo/src/a.go", want: "src/a.go"},
		{root: "/home/bob/repo/", in: "/home/bob/repo/a.go", want: "a.go"},
		{root: `C:\work\bob`, in: `C:\work\bob\src\a.go`, want: "src/a.go"},
		{root: `C:\work\bob`, in: `c:/WORK/bob/a.go`, want: "a.go"},
		{root: "/home/bob/repo", in: "/home/bob/repo2/a.go", wantErr: true},
		{root: "/home/bob/repo", in: "/etc/passwd", wantErr: true},
		{root: "", in: "/abs/a.go", wantErr: true},
		{root: "/home/bob/repo", in: `src\a.go`, want: "src/a.go"},
	}
	for _, tt := range tests {
		got, err := relativize(tt.root, tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("relativize(%q, %q) = %q, %v; want %q, err %v", tt.root, tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestHooks(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	th.alice.claim("src/auth.ts")

	t.Run("session start briefs the agent", func(t *testing.T) {
		resp := bob.hook("session-start", api.HookRequest{Session: "s1", Agent: "claude-code", Branch: "main"})
		for _, want := range []string{"claim_scope", `- alice on main, "alice's task": src/auth.ts`} {
			if !strings.Contains(resp.Context, want) {
				t.Errorf("briefing lacks %q:\n%s", want, resp.Context)
			}
		}
	})
	t.Run("pre-edit on a held file is denied", func(t *testing.T) {
		resp := bob.hook("pre-edit", api.HookRequest{Session: "s1", Agent: "claude-code", Branch: "main", Paths: []string{"src/auth.ts"}})
		if !resp.Deny || !strings.Contains(resp.Reason, "held by alice") {
			t.Fatalf("response = %+v, want a denial naming alice", resp)
		}
	})
	t.Run("pre-edit on a free file auto-claims", func(t *testing.T) {
		resp := bob.hook("pre-edit", api.HookRequest{Session: "s1", Agent: "claude-code", Branch: "main", Paths: []string{"src/db.ts"}})
		if resp.Deny || len(resp.Paths) != 1 || resp.Paths[0].Outcome != "granted" {
			t.Fatalf("response = %+v, want granted", resp)
		}
	})
	t.Run("post-edit on a held file reports a conflict", func(t *testing.T) {
		resp := bob.hook("post-edit", api.HookRequest{Session: "s1", Agent: "claude-code", Branch: "main", Paths: []string{"src/auth.ts"}})
		if !strings.Contains(resp.Context, "CONFLICT") {
			t.Fatalf("context = %q, want a conflict warning", resp.Context)
		}
	})
	t.Run("prompt delivers notices", func(t *testing.T) {
		th.alice.do(http.MethodPost, "/v1/release", api.ReleaseRequest{Paths: []string{"src/auth.ts"}, Summary: "done with auth"}, nil)
		resp := bob.hook("prompt", api.HookRequest{Session: "s1", Agent: "claude-code"})
		if !strings.Contains(resp.Context, "done with auth") {
			t.Fatalf("context = %q, want alice's release", resp.Context)
		}
	})
	t.Run("stop and session end", func(t *testing.T) {
		bob.hook("stop", api.HookRequest{Session: "s1", Dirty: []string{"src/db.ts", "../bad"}, Diffstat: map[string]string{"src/db.ts": "+3 -1"}, Complete: true})
		bob.hook("session-end", api.HookRequest{Session: "s1"})
		th.tick(3 * time.Minute)
		var found bool
		for _, l := range th.alice.status().Leases {
			if l.Path == "src/db.ts" {
				found = l.Parked
			}
		}
		if !found {
			t.Fatal("bob's edited file should be parked after his session ended")
		}
	})
	t.Run("unknown event", func(t *testing.T) {
		if got, _ := errorCode(t, th, bob.token, http.MethodPost, "/v1/hook/explode", api.HookRequest{}); got != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", got)
		}
	})
	t.Run("status shows who has hooks", func(t *testing.T) {
		for _, g := range th.alice.status().Guests {
			if g.Name == "bob" && !g.Hooks || g.Name == "alice" && g.Hooks {
				t.Fatalf("guest %+v has the wrong hooks flag", g)
			}
		}
	})
}

func TestGitEndpoints(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	bob.hook("pre-edit", api.HookRequest{Session: "s1", Paths: []string{"a.go"}, Branch: "main"})

	var warn api.CheckFilesResponse
	th.alice.do(http.MethodPost, "/v1/git/pre-commit", api.CheckFilesRequest{Paths: []string{"a.go", "b.go"}}, &warn)
	if len(warn.Warnings) != 1 || !strings.Contains(warn.Warnings[0], "a.go is held by bob") {
		t.Fatalf("pre-commit warnings = %v", warn.Warnings)
	}

	var commit api.CommitResponse
	if s := bob.do(http.MethodPost, "/v1/git/commit", api.CommitRequest{Sha: "abc1234", Branch: "main", Files: []api.CommitFile{{Path: "a.go", Blob: "b10b"}, {Path: "../x"}}}, &commit); s != http.StatusOK {
		t.Fatalf("commit status %d", s)
	}
	var push api.CheckFilesResponse
	if s := bob.do(http.MethodPost, "/v1/git/pre-push", api.PushRequest{Shas: []string{"abc1234"}, Paths: []string{"a.go"}}, &push); s != http.StatusOK {
		t.Fatalf("pre-push status %d", s)
	}
	var log api.LogResponse
	th.alice.do(http.MethodGet, "/v1/log?path=a.go", nil, &log)
	if len(log.Records) != 1 || log.Records[0].Commit != "abc1234" || !log.Records[0].Pushed {
		t.Fatalf("log = %+v, want bob's pushed commit", log.Records)
	}
}

func TestFeed(t *testing.T) {
	th := newTestHub(t)
	th.alice.claim("a.go")

	var feed api.FeedResponse
	th.alice.do(http.MethodGet, "/v1/feed?after=0&limit=50", nil, &feed)
	if len(feed.Events) == 0 || feed.Last != feed.Events[len(feed.Events)-1].Seq {
		t.Fatalf("feed = %+v", feed)
	}
	var later api.FeedResponse
	th.alice.do(http.MethodGet, "/v1/feed?after="+itoa(feed.Last), nil, &later)
	if len(later.Events) != 0 || later.Last != feed.Last {
		t.Fatalf("polling past the end = %+v, want nothing new", later)
	}
}

func TestAdminEndpoints(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")

	if got, _ := errorCode(t, th, bob.token, http.MethodPost, "/v1/admin/kick", api.KickRequest{Name: "alice"}); got != http.StatusForbidden {
		t.Fatalf("bob kicking: status %d, want 403", got)
	}

	t.Run("host only from the host machine", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/invite", strings.NewReader(`{}`))
		req.RemoteAddr = "192.168.1.50:51000"
		req.Header.Set(api.VersionHeader, api.Version)
		req.Header.Set("Authorization", "Bearer "+th.alice.token)
		rec := httptest.NewRecorder()
		th.h.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 from a LAN address", rec.Code)
		}
	})

	var inv api.InviteResponse
	if s := th.alice.do(http.MethodPost, "/v1/admin/invite", api.InviteRequest{ExpiresSecs: 600, Uses: 1}, &inv); s != http.StatusOK || !strings.Contains(inv.URL, "/j/"+inv.Code) {
		t.Fatalf("invite = %+v, status %d", inv, s)
	}
	if s := th.alice.do(http.MethodPost, "/v1/admin/invite", api.InviteRequest{Revoke: inv.Code[:6]}, nil); s != http.StatusOK {
		t.Fatalf("revoke status %d", s)
	}
	if got, _ := errorCode(t, th, "", http.MethodPost, "/v1/join", api.JoinRequest{Invite: inv.Code, Name: "carol", RepoFingerprint: "fp-1"}); got != http.StatusForbidden {
		t.Fatalf("joining with a revoked invite: status %d", got)
	}

	if s := th.alice.do(http.MethodPost, "/v1/admin/invite", api.InviteRequest{Revoke: "all"}, nil); s != http.StatusOK {
		t.Fatalf("revoking them all: status %d", s)
	}
	for name, tt := range map[string]struct {
		path   string
		body   any
		status int
		want   string
	}{
		"an invite that is over":    {"/v1/admin/invite", api.InviteRequest{ExpiresSecs: -1}, http.StatusBadRequest, "can't be negative"},
		"an invite for minus two":   {"/v1/admin/invite", api.InviteRequest{Uses: -2}, http.StatusBadRequest, "can't be negative"},
		"a file held till long ago": {"/v1/claim", api.ClaimRequest{Paths: []string{"a.go"}, Intent: "x", HoldSecs: -1}, http.StatusBadRequest, "negative"},
		"an invite nobody made":     {"/v1/admin/invite", api.InviteRequest{Revoke: "nope"}, http.StatusNotFound, `not found: no invite "nope"`},
		"every invite, with none":   {"/v1/admin/invite", api.InviteRequest{Revoke: "all"}, http.StatusNotFound, "not found: no invite link is open"},
		"somebody who isn't there":  {"/v1/admin/kick", api.KickRequest{Name: "carol"}, http.StatusNotFound, `not found: nobody named "carol"`},
	} {
		if status, detail := th.alice.refusal(tt.path, tt.body); status != tt.status || !strings.Contains(detail.Message, tt.want) {
			t.Errorf("%s: %d %q, want %d %q", name, status, detail.Message, tt.status, tt.want)
		}
	}

	if s := th.alice.do(http.MethodPost, "/v1/admin/kick", api.KickRequest{Name: "BOB"}, nil); s != http.StatusOK {
		t.Fatalf("kick status %d", s)
	}
	if got, _ := errorCode(t, th, bob.token, http.MethodGet, "/v1/status", nil); got != http.StatusUnauthorized {
		t.Fatalf("kicked bob: status %d, want 401", got)
	}

	if s := th.alice.do(http.MethodPost, "/v1/admin/end", nil, nil); s != http.StatusOK {
		t.Fatalf("end status %d", s)
	}
	select {
	case <-th.h.Done():
	default:
		t.Fatal("Done not closed after end")
	}
	if got, _ := errorCode(t, th, th.alice.token, http.MethodGet, "/v1/status", nil); got != http.StatusGone {
		t.Fatalf("after end: status %d, want 410", got)
	}
}

func TestLeave(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	bob.claim("a.go")

	if s := bob.do(http.MethodPost, "/v1/leave", nil, nil); s != http.StatusOK {
		t.Fatalf("leave status %d", s)
	}
	if got := th.alice.status(); len(got.Leases) != 0 || len(got.Guests) != 1 {
		t.Fatalf("status after leave = %+v", got)
	}
	if got, _ := errorCode(t, th, th.alice.token, http.MethodPost, "/v1/leave", nil); got != http.StatusBadRequest {
		t.Fatalf("host leaving: status %d, want 400", got)
	}
}

func TestInvitePage(t *testing.T) {
	th := newTestHub(t)
	resp, err := http.Get(th.srv.URL + "/j/somecode")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "mora join "+th.srv.URL+"/j/somecode") {
		t.Fatalf("page = %q", body)
	}
}

// TestConcurrentClaims hammers one file from many goroutines; exactly one
// guest may end up holding it.
func TestConcurrentClaims(t *testing.T) {
	th := newTestHub(t)
	var guests []*client
	for _, name := range []string{"bob", "carol", "dave", "erin", "frank", "grace"} {
		guests = append(guests, th.join(name, "/repo/"+name))
	}
	var wg sync.WaitGroup
	granted := make(chan string, len(guests)*5)
	for _, g := range guests {
		for range 5 {
			wg.Go(func() {
				var resp api.ClaimResponse
				g.do(http.MethodPost, "/v1/claim", api.ClaimRequest{Paths: []string{"hot.go"}, Intent: "race"}, &resp)
				if resp.Granted && resp.Paths[0].Outcome == "granted" {
					granted <- g.name
				}
			})
		}
	}
	wg.Wait()
	close(granted)
	var winners []string
	for name := range granted {
		winners = append(winners, name)
	}
	if len(winners) != 1 {
		t.Fatalf("new leases granted to %v, want exactly one", winners)
	}
	if leases := th.alice.status().Leases; len(leases) != 1 || leases[0].Name != winners[0] {
		t.Fatalf("leases = %+v", leases)
	}
}

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }

// T-HUB-01
func TestHandlerPanicReleasesTheLock(t *testing.T) {
	th := newTestHub(t)
	boom := th.h.authed(func(http.ResponseWriter, *http.Request, *member) (any, error) { panic("boom") })
	req := httptest.NewRequest(http.MethodPost, "/v1/claim", strings.NewReader("{}"))
	req.Header.Set(api.VersionHeader, api.Version)
	req.Header.Set("Authorization", "Bearer "+th.alice.token)

	func() {
		defer func() { _ = recover() }() // net/http recovers a handler's panic the same way
		boom(httptest.NewRecorder(), req)
	}()

	if !th.h.mu.TryLock() {
		t.Fatal("the hub's lock is still held after a handler panicked: every later request would hang")
	}
	th.h.mu.Unlock()
	if got := th.alice.status(); got.SessionID == "" {
		t.Fatal("the hub stopped answering")
	}
}

// T-HUB-02
func TestSettleRefusesAnOversizedList(t *testing.T) {
	th := newTestHub(t)
	ids := make([]uint64, state.DefaultConfig().MaxPathsPerCall+1)
	for i := range ids {
		ids[i] = uint64(i + 1)
	}
	if got, code := errorCode(t, th, th.alice.token, http.MethodPost, "/v1/settle", api.SettleRequest{Records: ids}); got != http.StatusConflict || code != api.ErrorCodeLimit {
		t.Fatalf("status %d, code %q; want 409 limit", got, code)
	}
	if s := th.alice.do(http.MethodPost, "/v1/settle", api.SettleRequest{Records: ids[:3]}, nil); s != http.StatusOK {
		t.Fatalf("settling unknown records: status %d, want 200 (they were pruned already)", s)
	}
}

// T-HUB-03
func TestOnlyAnAgentHookMarksAGuestProtected(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	hooks := func() bool {
		for _, g := range th.alice.status().Guests {
			if g.Name == "bob" {
				return g.Hooks
			}
		}
		t.Fatal("bob isn't in the session")
		return false
	}

	bob.hook("post-edit", api.HookRequest{Agent: "rehydrate", Branch: "main", Paths: []string{"wip.go"}}) // what mora join sends
	if hooks() {
		t.Fatal("mora join's own report made bob look protected, though no agent hook has run")
	}
	bob.hook("prompt", api.HookRequest{Session: "conv-1", Agent: "claude", Branch: "main"})
	if !hooks() {
		t.Fatal("an agent's hook called in, but bob still shows as unprotected")
	}
}

// T-HUB-04
func TestBriefingKeepsATeammatesChangeBehindNewerRecords(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	bob.hook("post-edit", api.HookRequest{Session: "b1", Agent: "claude", Branch: "main", Paths: []string{"f.go"}})
	if s := bob.do(http.MethodPost, "/v1/release", api.ReleaseRequest{Paths: []string{"f.go"}, Summary: "renamed Load to Open"}, nil); s != http.StatusOK {
		t.Fatalf("release: status %d", s)
	}
	for _, sha := range []string{"aaaa111", "bbbb222", "cccc333"} {
		th.tick(time.Minute)
		commit := api.CommitRequest{Sha: sha, Branch: "main", Files: []api.CommitFile{{Path: "f.go", Blob: "b10b"}}}
		if s := th.alice.do(http.MethodPost, "/v1/git/commit", commit, nil); s != http.StatusOK {
			t.Fatalf("commit: status %d", s)
		}
	}

	brief := th.alice.hook("session-start", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main", Dirty: []string{"f.go"}}).Context

	if !strings.Contains(brief, "renamed Load to Open") {
		t.Fatalf("alice's own three commits pushed bob's change out of her briefing:\n%s", brief)
	}
}

// T-HUB-05
func TestBriefingDoesNotMistakeAGuestNamedYouForTheReader(t *testing.T) {
	th := newTestHub(t)
	you := th.join("you", "/home/you/repo")
	you.claim("src/auth.go")

	brief := th.alice.hook("session-start", api.HookRequest{Session: "a1", Agent: "claude", Branch: "main"}).Context

	if strings.Contains(brief, "No teammate holds any file") || strings.Contains(brief, "Files you hold") {
		t.Fatalf("a teammate's file is listed as alice's own:\n%s", brief)
	}
}

// T-HUB-06
func TestKickRevokesInvites(t *testing.T) {
	th := newTestHub(t)
	code, _ := th.h.NewInvite(time.Hour, 0)
	joinBob := api.JoinRequest{Invite: code, Name: "bob", RepoFingerprint: "fp-1", RepoRoot: "/home/bob/repo"}
	if s := th.do("", http.MethodPost, "/v1/join", joinBob, nil); s != http.StatusOK {
		t.Fatalf("join: status %d", s)
	}

	var kicked api.KickResponse
	if s := th.alice.do(http.MethodPost, "/v1/admin/kick", api.KickRequest{Name: "bob"}, &kicked); s != http.StatusOK || kicked.InvitesRevoked != 1 {
		t.Fatalf("kick: status %d, %+v; want the one open invite revoked", s, kicked)
	}

	if got, _ := errorCode(t, th, "", http.MethodPost, "/v1/join", joinBob); got != http.StatusForbidden {
		t.Fatalf("rejoining with the old link: status %d, want 403", got)
	}
	var inv api.InviteResponse
	if s := th.alice.do(http.MethodPost, "/v1/admin/invite", api.InviteRequest{}, &inv); s != http.StatusOK {
		t.Fatalf("new invite: status %d", s)
	}
	joinBob.Invite = inv.Code
	if s := th.do("", http.MethodPost, "/v1/join", joinBob, nil); s != http.StatusOK {
		t.Fatalf("joining with a link made after the kick: status %d", s)
	}
}
