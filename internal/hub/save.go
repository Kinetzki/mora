package hub

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"mora/internal/api"
	"mora/internal/state"
)

// savedHub is a hub as JSON: who may call it, the open links, and its state. It
// holds hashes of tokens and links, never the tokens themselves.
type savedHub struct {
	SessionID       string          `json:"sessionId"`
	HostID          state.GuestID   `json:"hostId"`
	HostName        string          `json:"hostName"`
	RepoFingerprint string          `json:"repoFingerprint"`
	PublicURL       string          `json:"publicUrl"`
	Members         []savedMember   `json:"members"`
	Invites         []savedInvite   `json:"invites,omitempty"`
	State           json.RawMessage `json:"state"`
}

type savedMember struct {
	ID        state.GuestID `json:"id"`
	TokenHash string        `json:"tokenHash"`
	Host      bool          `json:"host,omitempty"`
	RepoRoot  string        `json:"repoRoot"`
	HooksSeen bool          `json:"hooksSeen,omitempty"`
	LastSeen  time.Time     `json:"lastSeen"`
}

type savedInvite struct {
	Hash    string    `json:"hash"`
	ID      string    `json:"id"`
	Expires time.Time `json:"expires"`
	Uses    int       `json:"uses,omitempty"`
}

// Save returns the hub as JSON, from which Load makes one that goes on where
// this one is. Unchanged, it gives the same bytes.
func (h *Hub) Save() ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, err := h.st.Save()
	if err != nil {
		return nil, err
	}
	out := savedHub{
		SessionID:       h.sessionID,
		HostID:          h.hostID,
		HostName:        h.cfg.HostName,
		RepoFingerprint: h.cfg.RepoFingerprint,
		PublicURL:       h.cfg.PublicURL,
		State:           st,
	}
	for _, id := range slices.Sorted(maps.Keys(h.members)) {
		m := h.members[id]
		out.Members = append(out.Members, savedMember{m.id, m.tokenHash, m.host, m.repoRoot, m.hooksSeen, m.lastSeen.Truncate(time.Minute)})
	}
	now := h.cfg.Now()
	for _, hash := range slices.Sorted(maps.Keys(h.invites)) {
		if inv := h.invites[hash]; now.Before(inv.expires) {
			out.Invites = append(out.Invites, savedInvite{hash, inv.id, inv.expires, inv.uses})
		}
	}
	return json.Marshal(out)
}

// Load makes a hub from what Save wrote. cfg brings the settings, which may have
// changed since; everything else is as it was. moved reports that the hub is at
// another address now, where only the host's own clone finds it.
func Load(cfg Config, data []byte) (h *Hub, moved bool, err error) {
	var in savedHub
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, false, fmt.Errorf("the saved session is damaged: %w", err)
	}
	if in.RepoFingerprint != cfg.RepoFingerprint {
		return nil, false, errors.New("the saved session is of another repository")
	}
	h = New(cfg)
	if h.st, err = state.Load(cfg.State, in.State, h.cfg.Now()); err != nil {
		return nil, false, err
	}
	for _, v := range in.Members {
		if _, err := h.st.Guest(v.ID); err != nil || v.TokenHash == "" {
			return nil, false, fmt.Errorf("the saved session is damaged: it has a member %q that its state doesn't know", v.ID)
		}
		m := &member{id: v.ID, tokenHash: v.TokenHash, host: v.Host, repoRoot: v.RepoRoot, hooksSeen: v.HooksSeen, lastSeen: v.LastSeen}
		h.members[m.id], h.tokens[m.tokenHash] = m, m
	}
	if m := h.members[in.HostID]; m == nil || !m.host || in.SessionID == "" {
		return nil, false, errors.New("the saved session is damaged: it has no host")
	}
	for _, v := range in.Invites {
		h.invites[v.Hash] = &invite{id: v.ID, expires: v.Expires, uses: v.Uses}
	}
	h.sessionID, h.hostID = in.SessionID, in.HostID
	h.cfg.HostName = cmp.Or(in.HostName, h.nameOf(in.HostID))
	return h, in.PublicURL != cfg.PublicURL, nil
}

// HostToken returns the host's token: the one given when it is still theirs, as
// it is in the clone's session file, or else a new one in its place. Replacing it
// needlessly would lock out the host's commands that are running.
func (h *Hub) HostToken(current string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.members[h.hostID]
	if hashToken(current) == m.tokenHash {
		return current
	}
	token := randomToken()
	delete(h.tokens, m.tokenHash)
	m.tokenHash = hashToken(token)
	h.tokens[m.tokenHash] = m
	return token
}

// HostName is the host's display name.
func (h *Hub) HostName() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.HostName
}

// EndHostAgents ends the conversations of the host's agents that gone reports.
// Their windows run on the hub's own machine, so it can tell.
func (h *Hub) EndHostAgents(gone func(id string) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.EndAgents(h.cfg.Now(), h.hostID, func(id state.InstanceID) bool { return gone(string(id)) })
}

// Stopped is closed when the host asked this hub to make way for a new one that
// goes on with the session.
func (h *Hub) Stopped() <-chan struct{} { return h.stopped }

func (h *Hub) handleStop(_ http.ResponseWriter, _ *http.Request, _ *member) (any, error) {
	select {
	case <-h.stopped:
	default:
		close(h.stopped)
	}
	return api.Empty{}, nil
}
