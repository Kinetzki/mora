package hub

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
)

// restart puts a hub loaded from what the running one saves in its place, at
// the address its members know.
func (th *testHub) restart(tweaks ...func(*Config)) (moved bool) {
	th.t.Helper()
	data, err := th.h.Save()
	if err != nil {
		th.t.Fatal(err)
	}
	if again, _ := th.h.Save(); !bytes.Equal(data, again) {
		th.t.Fatal("saving twice gives different bytes")
	}
	cfg := th.h.cfg
	cfg.HostName = ""
	for _, tweak := range tweaks {
		tweak(&cfg)
	}
	h, moved, err := Load(cfg, data)
	if err != nil {
		th.t.Fatal(err)
	}
	th.h = h
	th.srv.Config.Handler = h.Handler()
	return moved
}

func TestAHubGoesOnWhereItWas(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	one := windowOf(th.alice, "claude:1:1", "a1")
	one.change("a1", "api.ts")
	bob.claim("db.ts")
	link, _ := th.h.NewInvite(time.Hour, 1)
	used, _ := th.h.NewInvite(time.Hour, 1)
	expired, _ := th.h.NewInvite(time.Minute, 0)
	join := func(code, name string) int {
		return th.do("", http.MethodPost, "/v1/join", api.JoinRequest{Invite: code, Name: name, RepoFingerprint: "fp-1", RepoRoot: "/home/" + name}, nil)
	}
	join(used, "dave")
	th.tick(2 * time.Minute)
	before := th.h.SessionID()

	if th.restart() {
		t.Error("it says that its address changed")
	}

	if th.h.SessionID() != before || th.h.HostName() != "alice" {
		t.Errorf("session %s of %q, want %s of alice", th.h.SessionID(), th.h.HostName(), before)
	}
	st := bob.status()
	if st.You != "bob" || len(st.Guests) != 3 || len(st.Leases) != 2 || !st.Guests[0].Host || !st.Guests[0].Hooks {
		t.Errorf("bob sees %+v", st)
	}
	if got := bob.hook("pre-edit", api.HookRequest{Session: "b1", Agent: "claude", Branch: "main", Paths: []string{"/home/bob/repo/api.ts"}}); !got.Deny {
		t.Error("a file held before the restart is free after it, or bob's clone is forgotten")
	}
	for code, want := range map[string]int{link: http.StatusOK, used: http.StatusForbidden, expired: http.StatusForbidden} {
		if got := join(code, "erin"); got != want {
			t.Errorf("a link: status %d, want %d", got, want)
		}
	}
	if s := th.alice.do(http.MethodPost, "/v1/admin/kick", api.KickRequest{Name: "bob"}, nil); s != http.StatusOK {
		t.Errorf("the host's rights: status %d", s)
	}
	if s := bob.do(http.MethodGet, "/v1/status", nil, nil); s != http.StatusUnauthorized {
		t.Errorf("bob after he was removed: %d", s)
	}
}

func TestSavedHubHoldsNoTokens(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	code, _ := th.h.NewInvite(time.Hour, 0)
	data, err := th.h.Save()
	if err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{"alice's token": th.alice.token, "bob's token": bob.token, "a link": code} {
		if strings.Contains(string(data), secret) {
			t.Errorf("%s is in the saved session", name)
		}
	}
}

func TestTheHostsTokenAfterARestart(t *testing.T) {
	th := newTestHub(t)
	th.restart()
	if got := th.h.HostToken(th.alice.token); got != th.alice.token {
		t.Fatal("a token that still works was replaced")
	}
	fresh := th.h.HostToken("lost")
	if s := th.alice.do(http.MethodGet, "/v1/status", nil, nil); s != http.StatusUnauthorized {
		t.Errorf("the token that was lost still works: %d", s)
	}
	th.alice.token = fresh
	if st := th.alice.status(); st.You != "alice" {
		t.Errorf("with the new one: %+v", st)
	}
}

func TestSettingsMayChangeWithARestart(t *testing.T) {
	th := newTestHub(t)
	th.alice.claim("gen/api.ts")
	moved := th.restart(func(c *Config) { c.PublicURL = "http://192.168.1.99:7421"; c.Version = "v2" })
	if st := th.alice.status(); !moved || st.HubVersion != "v2" {
		t.Errorf("moved %v, version %q", moved, st.HubVersion)
	}
}

func TestStoppingAHubKeepsItsSession(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	if s := bob.do(http.MethodPost, "/v1/admin/stop", nil, nil); s != http.StatusForbidden {
		t.Fatalf("a guest stopping it: %d", s)
	}
	for range 2 {
		if s := th.alice.do(http.MethodPost, "/v1/admin/stop", nil, nil); s != http.StatusOK {
			t.Fatalf("the host stopping it: %d", s)
		}
	}
	select {
	case <-th.h.Stopped():
	default:
		t.Fatal("nobody is told to stop")
	}
	if s := bob.do(http.MethodGet, "/v1/status", nil, nil); s != http.StatusOK {
		t.Fatalf("the session is over for bob: %d", s)
	}
}

func TestLoadRefusesADamagedHub(t *testing.T) {
	th := newTestHub(t)
	good, err := th.h.Save()
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"nothing":            "",
		"cut short":          string(good[:len(good)/2]),
		"no host":            strings.Replace(string(good), `"host":true,`, ``, 1),
		"no state":           `{"repoFingerprint":"fp-1","sessionId":"x"}`,
		"another repository": strings.Replace(string(good), `"repoFingerprint":"fp-1"`, `"repoFingerprint":"fp-2"`, 1),
		"an unknown member":  strings.Replace(string(good), `"members":[`, `"members":[{"id":"g_x","tokenHash":"y"},`, 1),
	} {
		if data == string(good) {
			t.Fatalf("%s: the test changed nothing", name)
		}
		if _, _, err := Load(th.h.cfg, []byte(data)); err == nil {
			t.Errorf("%s: it was loaded", name)
		}
	}
}

func TestTheHostsClosedWindows(t *testing.T) {
	th := newTestHub(t)
	one, two := windowOf(th.alice, "claude:1:1", "a1"), windowOf(th.alice, "claude:2:2", "a2")
	one.change("a1", "one.ts")
	two.change("a2", "two.ts")
	th.restart()
	th.h.EndHostAgents(func(id string) bool { return id == "claude:1:1" })
	th.tick(th.h.cfg.State.Grace)
	if got := th.files(); got != "one.ts left, two.ts held" {
		t.Fatalf("the board = %q", got)
	}
}
