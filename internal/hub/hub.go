// Package hub serves one mora session: the HTTP API that the mora CLI,
// agent hooks and git hooks call, and the MCP endpoint agents use directly.
// All session state lives in a state.State behind one mutex; the hub adds
// authentication, invites, path handling and the text agents read.
package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
	"mora/internal/state"
)

// Config describes one session.
type Config struct {
	State             state.Config
	HostName          string
	RepoFingerprint   string // guests from a different repo are refused
	IntegrationBranch string // e.g. origin/main; stale-base warnings measure against it
	PublicURL         string // base URL guests use, e.g. http://192.168.1.20:7420
	Version           string // of the mora that runs this hub, for the board
	Now               func() time.Time
}

// Hub is safe for concurrent use.
type Hub struct {
	cfg       Config
	sessionID string
	hostID    state.GuestID

	mu      sync.Mutex
	st      *state.State
	members map[state.GuestID]*member
	tokens  map[string]*member // by sha256 of the token
	invites map[string]*invite // by sha256 of the code
	ended   bool
	done    chan struct{}
	stopped chan struct{}

	mcp *mcp.Server
}

type member struct {
	id        state.GuestID
	tokenHash string
	host      bool
	repoRoot  string // the guest's clone, for relativizing absolute paths
	hooksSeen bool   // an agent hook called in, so their edits are gated
	lastSeen  time.Time
}

type invite struct {
	id      string // short public id, for listing and revoking
	expires time.Time
	uses    int // remaining; 0 means unlimited
}

// DefaultInviteTTL is how long an invite link works unless the host says otherwise.
const DefaultInviteTTL = 8 * time.Hour

// New creates a hub with no guests. Call AddHost before serving.
func New(cfg Config) *Hub {
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().Round(0) }
	}
	h := &Hub{
		cfg:       cfg,
		sessionID: randomID(6),
		st:        state.New(cfg.State),
		members:   map[state.GuestID]*member{},
		tokens:    map[string]*member{},
		invites:   map[string]*invite{},
		done:      make(chan struct{}),
		stopped:   make(chan struct{}),
	}
	h.mcp = h.newMCPServer()
	return h
}

// Done is closed when the session ends, from End or the admin end endpoint.
func (h *Hub) Done() <-chan struct{} { return h.done }

// SessionID identifies the session. A hub that goes on with a saved one keeps it.
func (h *Hub) SessionID() string { return h.sessionID }

// AddHost registers the host as the session's admin and returns their token.
func (h *Hub) AddHost(name, repoRoot string) (token string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m, token, err := h.addMember(name, repoRoot, true)
	if err != nil {
		return "", err
	}
	h.cfg.HostName, h.hostID = h.nameOf(m.id), m.id
	return token, nil
}

// ConsoleFeed returns events after seq as the host sees them, for the host's
// terminal. It reads the hub directly, so it keeps working after End.
func (h *Hub) ConsoleFeed(after uint64) (events []api.Event, last uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	es, _, err := h.st.Feed(h.cfg.Now(), h.hostID, after, 500)
	if err != nil || len(es) == 0 {
		return nil, after
	}
	return h.toEvents(es), es[len(es)-1].Seq
}

// NewInvite creates an invite code valid for ttl and uses joins (0: unlimited).
func (h *Hub) NewInvite(ttl time.Duration, uses int) (code string, expires time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.newInvite(ttl, uses)
}

func (h *Hub) newInvite(ttl time.Duration, uses int) (code string, expires time.Time) {
	code = randomToken()
	expires = h.cfg.Now().Add(ttl)
	h.invites[hashToken(code)] = &invite{id: code[:6], expires: expires, uses: uses}
	return code, expires
}

// InviteURL is the link a guest passes to mora join.
func (h *Hub) InviteURL(code string) string {
	return strings.TrimSuffix(h.cfg.PublicURL, "/") + "/j/" + code
}

// RevokeInvite removes the invite with the given full code or its 6-character
// public id, or every invite for "all". It returns how many it removed.
func (h *Hub) RevokeInvite(id string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.revokeInvite(id)
}

func (h *Hub) revokeInvite(id string) int {
	n := 0
	for hash, inv := range h.invites {
		if id == "all" || id == inv.id || hash == hashToken(id) {
			delete(h.invites, hash)
			n++
		}
	}
	return n
}

// End stops the session: every later request gets 410 Gone.
func (h *Hub) End() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.end()
}

// end is End for callers that hold h.mu.
func (h *Hub) end() {
	if !h.ended {
		h.ended = true
		close(h.done)
	}
}

// Sweep applies lease expiry on a timer, so expiry events reach the feed even
// when nobody calls in. It returns when ctx is done.
func (h *Hub) Sweep(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.mu.Lock()
			h.st.Advance(h.cfg.Now())
			h.mu.Unlock()
		}
	}
}

// join redeems an invite. The caller holds h.mu.
func (h *Hub) join(inviteCode, name, fingerprint, repoRoot string) (*member, string, error) {
	inv, ok := h.invites[hashToken(inviteCode)]
	now := h.cfg.Now()
	if !ok || !now.Before(inv.expires) {
		return nil, "", errBadInvite
	}
	if h.cfg.RepoFingerprint != "" && fingerprint != h.cfg.RepoFingerprint {
		return nil, "", errWrongRepo
	}
	m, token, err := h.addMember(name, repoRoot, false)
	if err != nil {
		return nil, "", err
	}
	if inv.uses > 0 {
		if inv.uses--; inv.uses == 0 {
			delete(h.invites, hashToken(inviteCode))
		}
	}
	return m, token, nil
}

func (h *Hub) addMember(name, repoRoot string, host bool) (*member, string, error) {
	id := state.GuestID("g_" + randomID(5))
	if _, err := h.st.AddGuest(h.cfg.Now(), id, name, host); err != nil {
		return nil, "", err
	}
	token := randomToken()
	m := &member{id: id, tokenHash: hashToken(token), host: host, repoRoot: repoRoot, lastSeen: h.cfg.Now()}
	h.members[id] = m
	h.tokens[m.tokenHash] = m
	return m, token, nil
}

func (h *Hub) removeMember(m *member, reason string) error {
	if err := h.st.RemoveGuest(h.cfg.Now(), m.id, reason); err != nil {
		return err
	}
	delete(h.members, m.id)
	delete(h.tokens, m.tokenHash)
	return nil
}

// authenticate maps a bearer token to a member. The caller holds h.mu.
func (h *Hub) authenticate(token string) (*member, bool) {
	m, ok := h.tokens[hashToken(token)]
	if ok {
		m.lastSeen = h.cfg.Now()
	}
	return m, ok
}

func (h *Hub) nameOf(id state.GuestID) string {
	if g, err := h.st.Guest(id); err == nil {
		return g.Name
	}
	return string(id)
}

var (
	errBadInvite = errors.New("invite is invalid or expired; ask the host for a new link")
	errWrongRepo = errors.New("this clone is a different repository from the host's")
)

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return hex.EncodeToString(b)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
