package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mora/internal/api"
)

func TestParseInvite(t *testing.T) {
	tests := []struct {
		link, base, code string
		wantErr          bool
	}{
		{link: "http://192.168.1.20:7420/j/abc123", base: "http://192.168.1.20:7420", code: "abc123"},
		{link: "  http://host:1/j/x  ", base: "http://host:1", code: "x"},
		{link: "https://hub.example/j/code", base: "https://hub.example", code: "code"},
		{link: "192.168.1.20:7420/j/abc", wantErr: true},
		{link: "http://host/x/abc", wantErr: true},
		{link: "http://host/j/", wantErr: true},
		{link: "http://host/j/a/b", wantErr: true},
		{link: "ftp://host/j/abc", wantErr: true},
	}
	for _, tt := range tests {
		base, code, err := ParseInvite(tt.link)
		if (err != nil) != tt.wantErr || base != tt.base || code != tt.code {
			t.Errorf("ParseInvite(%q) = %q, %q, %v", tt.link, base, code, err)
		}
	}
}

func TestDoSendsHeadersAndMapsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.VersionHeader) != api.Version || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/ok":
			json.NewEncoder(w).Encode(api.JoinResponse{Name: "bob"})
		case "/gone":
			w.WriteHeader(http.StatusGone)
			json.NewEncoder(w).Encode(api.ErrorBody{Error: api.ErrorDetail{Code: api.ErrorCodeUnauthorized, Message: "the host ended this session"}})
		case "/plain":
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	c := New(srv.URL+"/", "tok", time.Second)

	var out api.JoinResponse
	if err := c.Do(context.Background(), http.MethodGet, "/ok", nil, &out); err != nil || out.Name != "bob" {
		t.Fatalf("ok: %+v, %v", out, err)
	}
	err := c.Do(context.Background(), http.MethodGet, "/gone", nil, nil)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != api.ErrorCodeUnauthorized || !IsSessionGone(err) || err.Error() != "the host ended this session" {
		t.Fatalf("gone: %v", err)
	}
	if err := c.Do(context.Background(), http.MethodGet, "/plain", nil, nil); err == nil || !strings.Contains(err.Error(), "418") {
		t.Fatalf("plain error: %v", err)
	}

	srv.Close()
	if err := c.Do(context.Background(), http.MethodGet, "/ok", nil, nil); !IsUnreachable(err) {
		t.Fatalf("closed server: %v, want unreachable", err)
	}
}

func TestSessionFindsTheCloneFromSubdirectories(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	sub := filepath.Join(root, "src", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	s := ForRoot(home, root)
	s.Name, s.Token = "bob", "secret"
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	got, err := Find(home, sub)
	if err != nil || got.Name != "bob" || got.Path() != s.Path() {
		t.Fatalf("Find = %+v, %v", got, err)
	}
	if _, err := Find(home, t.TempDir()); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Find elsewhere: %v, want ErrNoSession", err)
	}
	if err := got.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := Find(home, root); !errors.Is(err, ErrNoSession) {
		t.Fatalf("after Remove: %v", err)
	}
}

func TestSessionFileIsPrivate(t *testing.T) {
	if isWindows() {
		t.Skip("Windows has no POSIX file modes")
	}
	s := ForRoot(t.TempDir(), t.TempDir())
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.Path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
}

func TestBreakerAndOffline(t *testing.T) {
	s := &Session{}
	now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	if s.Breaking(now) {
		t.Fatal("breaker open with no failure")
	}
	s.HubDownAt = now
	if !s.Breaking(now.Add(BreakerWindow-time.Second)) || s.Breaking(now.Add(BreakerWindow)) {
		t.Fatal("breaker window is wrong")
	}
	s.AddOffline("a.go", "b.go", "a.go")
	if len(s.Offline) != 2 {
		t.Fatalf("offline = %v, want duplicates dropped", s.Offline)
	}
}

func TestShouldFetch(t *testing.T) {
	s := &Session{}
	now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	if !s.ShouldFetch("abc", now) {
		t.Fatal("first fetch for a commit should be due")
	}
	if s.ShouldFetch("abc", now.Add(FetchWindow-time.Second)) {
		t.Fatal("fetched again inside the window")
	}
	if !s.ShouldFetch("def", now.Add(time.Second)) {
		t.Fatal("another commit has its own window")
	}
	if !s.ShouldFetch("abc", now.Add(FetchWindow)) {
		t.Fatal("fetch should be due again after the window")
	}
	s.ShouldFetch("new", now.Add(time.Hour))
	if len(s.Fetched) != 1 {
		t.Fatalf("old attempts weren't forgotten: %v", s.Fetched)
	}
}

func TestHomeOverride(t *testing.T) {
	t.Setenv(HomeEnv, `/tmp/mora-alt`)
	if h, err := Home(); err != nil || h != `/tmp/mora-alt` {
		t.Fatalf("Home = %q, %v", h, err)
	}
}

// T-HOOK-04
func TestUpdateLeavesARemovedOrReplacedSessionAlone(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	s := ForRoot(home, root)
	s.Name, s.Token = "bob", "first"
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	held, err := Find(home, root) // what a running hook holds
	if err != nil {
		t.Fatal(err)
	}

	held.AddOffline("a.go")
	if err := held.Update(); err != nil {
		t.Fatal(err)
	}
	if got, _ := Find(home, root); got == nil || len(got.Offline) != 1 {
		t.Fatalf("Update on an unchanged session didn't save: %+v", got)
	}

	rejoined := ForRoot(home, root)
	rejoined.Name, rejoined.Token = "bob", "second"
	if err := rejoined.Save(); err != nil {
		t.Fatal(err)
	}
	if err := held.Update(); err != nil {
		t.Fatal(err)
	}
	if got, _ := Find(home, root); got == nil || got.Token != "second" || len(got.Offline) != 0 {
		t.Fatalf("Update overwrote a new join: %+v", got)
	}

	if err := rejoined.Remove(); err != nil {
		t.Fatal(err)
	}
	if err := held.Update(); err != nil {
		t.Fatal(err)
	}
	if _, err := Find(home, root); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Update brought back a removed session: %v", err)
	}
}
