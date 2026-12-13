package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// HomeEnv overrides the state directory. Setting it per terminal lets two
// clones on one machine act as two guests.
const HomeEnv = "MORA_HOME"

// ErrNoSession means the clone hasn't joined a session.
var ErrNoSession = errors.New("this clone hasn't joined a mora session; run mora host or mora join")

// Home returns the directory mora keeps its state in: $MORA_HOME, else ~/.mora.
func Home() (string, error) {
	if h := os.Getenv(HomeEnv); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".mora"), nil
}

// Session is one clone's membership in a hub. It holds the guest token, so
// it lives under Home with owner-only permissions, never in the repo.
type Session struct {
	HubURL            string    `json:"hubUrl"`
	Token             string    `json:"token"`
	Name              string    `json:"name"`
	SessionID         string    `json:"sessionId"`
	RepoRoot          string    `json:"repoRoot"`
	Fingerprint       string    `json:"fingerprint"`
	Host              bool      `json:"host,omitempty"`
	HostName          string    `json:"hostName,omitempty"`
	CrossBranch       string    `json:"crossBranch,omitempty"`
	IntegrationBranch string    `json:"integrationBranch,omitempty"`
	JoinedAt          time.Time `json:"joinedAt"`

	Ended     bool                 `json:"ended,omitempty"`     // the hub said the session is over
	HubDownAt time.Time            `json:"hubDownAt,omitempty"` // last failed call, for the circuit breaker
	Offline   []string             `json:"offline,omitempty"`   // files edited while the hub was unreachable
	Fetched   map[string]time.Time `json:"fetched,omitempty"`   // teammates' commits last fetched for, by sha

	path string
}

// BreakerWindow is how long hooks skip the hub after failing to reach it, so
// an offline hub costs one timeout, not one per edit.
const BreakerWindow = 30 * time.Second

// MaxOffline caps the paths remembered while the hub is down.
const MaxOffline = 500

// Path is where the session is stored.
func (s *Session) Path() string { return s.path }

func sessionFile(home, root string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(root))))
	return filepath.Join(home, "sessions", hex.EncodeToString(sum[:12])+".json")
}

// Find returns the session for the clone containing dir. It only checks
// files, never starts git, so agent hooks can exit fast outside a session.
func Find(home, dir string) (*Session, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for {
		if s, err := loadFile(sessionFile(home, dir)); err == nil {
			return s, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, ErrNoSession
		}
		dir = parent
	}
}

// ForRoot returns a new, unsaved session for the clone at root.
func ForRoot(home, root string) *Session {
	return &Session{RepoRoot: root, path: sessionFile(home, root)}
}

func loadFile(path string) (*Session, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("session file %s is damaged (%v); delete it and join again", path, err)
	}
	s.path = path
	return &s, nil
}

// Save writes the session atomically with owner-only permissions.
func (s *Session) Save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil && !isWindows() {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// Update saves s unless its file was removed or belongs to another membership
// by now. Hooks use it: one can run for seconds, and must not bring back a
// session that mora leave or mora end removed meanwhile, or overwrite the
// token of a new join.
func (s *Session) Update() error {
	cur, err := loadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if cur.Token != s.Token {
		return nil
	}
	return s.Save()
}

// Remove deletes the session file.
func (s *Session) Remove() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Client returns a hub client for this session.
func (s *Session) Client(timeout time.Duration) *Client { return New(s.HubURL, s.Token, timeout) }

// Breaking reports whether the hub failed recently enough to skip calling it.
func (s *Session) Breaking(now time.Time) bool {
	return !s.HubDownAt.IsZero() && now.Sub(s.HubDownAt) < BreakerWindow
}

// FetchWindow is how long hooks wait before fetching again for the same
// missing commit, so a teammate's unpushed work costs one fetch, not one per edit.
const FetchWindow = 30 * time.Second

// ShouldFetch reports whether a fetch for commit is due, and if so records
// the attempt (forgetting attempts older than ten minutes).
func (s *Session) ShouldFetch(commit string, now time.Time) bool {
	if last, ok := s.Fetched[commit]; ok && now.Sub(last) < FetchWindow {
		return false
	}
	if s.Fetched == nil {
		s.Fetched = map[string]time.Time{}
	}
	for k, at := range s.Fetched {
		if now.Sub(at) > 10*time.Minute {
			delete(s.Fetched, k)
		}
	}
	s.Fetched[commit] = now
	return true
}

// AddOffline remembers paths edited while the hub was unreachable.
func (s *Session) AddOffline(paths ...string) {
	for _, p := range paths {
		if !slices.Contains(s.Offline, p) && len(s.Offline) < MaxOffline {
			s.Offline = append(s.Offline, p)
		}
	}
}

func isWindows() bool { return filepath.Separator == '\\' }
