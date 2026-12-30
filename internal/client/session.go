package client

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	Fetched   map[string]time.Time `json:"fetched,omitempty"`   // teammates' commits last fetched for, by sha

	// Tree is the linked work tree inside the clone that this command runs in, as
	// its path there; "" for the clone itself.
	Tree string `json:"-"`

	path string
}

// BreakerWindow is how long hooks skip the hub after failing to reach it, so
// an offline hub costs one timeout, not one per edit.
const BreakerWindow = 30 * time.Second

// MaxOffline caps the paths remembered while the hub is down.
const MaxOffline = 5000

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
	var data []byte
	err := onceFree(func() (err error) {
		data, err = os.ReadFile(path)
		return err
	})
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
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return ReplaceFile(s.path, data)
}

// ReplaceFile writes a file that is complete or not there at all, readable by its
// owner only.
func ReplaceFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".session-*")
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
	return onceFree(func() error { return os.Rename(tmp.Name(), path) })
}

// RemoveFile deletes a file that others may be reading. One that isn't there is fine.
func RemoveFile(path string) error {
	err := onceFree(func() error { return os.Remove(path) })
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// onceFree tries again while Windows refuses use of a file because another process
// has it open, which is over in a moment. Every hook reads the session file, and a
// session that ends just then must not leave it behind.
func onceFree(use func() error) error {
	const sharingViolation = syscall.Errno(32)
	for try := 0; ; try++ {
		err := use()
		if !isWindows() || try == 20 || !errors.Is(err, os.ErrPermission) && !errors.Is(err, sharingViolation) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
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

// Remove deletes the session file and the offline edits noted beside it.
func (s *Session) Remove() error {
	return cmp.Or(RemoveFile(s.path), RemoveFile(s.offlineFile()))
}

// Client returns a hub client for this session.
func (s *Session) Client(timeout time.Duration) *Client {
	c := New(s.HubURL, s.Token, timeout)
	c.Tree = s.Tree
	return c
}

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

// offlineFile notes the files edited while the hub was unreachable, one JSON
// string per line. It is only ever appended to, and separate from the session
// file, because an agent's parallel tool calls run their hooks at the same
// moment: saving a whole list, each would drop what the others had noted.
func (s *Session) offlineFile() string { return strings.TrimSuffix(s.path, ".json") + ".offline" }

// OfflineEdits are files edited while the hub was unreachable.
type OfflineEdits struct {
	Paths []string
	read  []byte // the part of the file they came from
}

// AddOffline notes paths edited while the hub was unreachable. Like Update it
// leaves nothing behind for a session that was removed meanwhile.
func (s *Session) AddOffline(paths ...string) error {
	if _, err := os.Stat(s.path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	noted, err := s.Offline(MaxOffline)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(noted.Paths))
	for _, p := range noted.Paths {
		seen[p] = true
	}
	var add []byte
	for _, p := range paths {
		if seen[p] {
			continue
		}
		if len(seen) >= MaxOffline {
			return fmt.Errorf("more than %d files were edited while the hub was unreachable; %s won't be claimed when it is back", MaxOffline, p)
		}
		seen[p] = true
		line, err := json.Marshal(p)
		if err != nil {
			return err
		}
		add = append(append(add, line...), '\n')
	}
	if len(add) == 0 {
		return nil
	}
	f, err := os.OpenFile(s.offlineFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(add); err != nil { // one write, so parallel hooks don't mix lines
		f.Close()
		return err
	}
	return f.Close()
}

// Offline returns the first limit files noted with AddOffline. They stay noted
// until DropOffline.
func (s *Session) Offline(limit int) (OfflineEdits, error) {
	data, err := os.ReadFile(s.offlineFile())
	if errors.Is(err, os.ErrNotExist) {
		return OfflineEdits{}, nil
	}
	if err != nil {
		return OfflineEdits{}, err
	}
	var out OfflineEdits
	seen := map[string]bool{}
	n := 0
	for line := range bytes.Lines(data) {
		var p string
		if json.Unmarshal(line, &p) == nil && p != "" && !seen[p] { // a line cut short by a crash is skipped
			if len(out.Paths) == limit {
				break
			}
			seen[p] = true
			out.Paths = append(out.Paths, p)
		}
		n += len(line)
	}
	out.read = data[:n]
	return out, nil
}

// DropOffline forgets edits that have been reported, and keeps any noted since
// they were read.
func (s *Session) DropOffline(e OfflineEdits) error {
	data, err := os.ReadFile(s.offlineFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	rest, ok := bytes.CutPrefix(data, e.read)
	switch {
	case !ok:
		return nil // another hook reported them at the same time and dropped them first
	case len(rest) == 0:
		return RemoveFile(s.offlineFile())
	}
	return ReplaceFile(s.offlineFile(), rest)
}

func isWindows() bool { return filepath.Separator == '\\' }
