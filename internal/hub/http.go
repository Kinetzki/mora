package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
	"mora/internal/pathkey"
	"mora/internal/state"
)

// Handler returns the hub's HTTP API.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /j/{code}", h.handleInvitePage)
	mux.HandleFunc("POST /v1/join", h.public(h.handleJoin))

	mux.HandleFunc("GET /v1/status", h.authed(h.handleStatus))
	mux.HandleFunc("POST /v1/claim", h.authed(h.handleClaim))
	mux.HandleFunc("POST /v1/wait", h.authed(h.handleWait))
	mux.HandleFunc("POST /v1/release", h.authed(h.handleRelease))
	mux.HandleFunc("POST /v1/plan", h.authed(h.handlePlan))
	mux.HandleFunc("POST /v1/task", h.authed(h.handleTask))
	mux.HandleFunc("POST /v1/role", h.authed(h.handleRole))
	mux.HandleFunc("POST /v1/listen", h.authed(h.handleListen))
	mux.HandleFunc("POST /v1/wake", h.authed(h.handleWake))
	mux.HandleFunc("POST /v1/lane", h.authed(h.handleLane))
	mux.HandleFunc("POST /v1/lane/leave", h.authed(h.handleLeaveLane))
	mux.HandleFunc("POST /v1/message", h.authed(h.handleMessage))
	mux.HandleFunc("POST /v1/tell", h.authed(h.handleTell))
	mux.HandleFunc("POST /v1/inbox", h.authed(h.handleInbox))
	mux.HandleFunc("GET /v1/log", h.authed(h.handleLog))
	mux.HandleFunc("GET /v1/feed", h.authed(h.handleFeed))
	mux.HandleFunc("POST /v1/settle", h.authed(h.handleSettle))
	mux.HandleFunc("POST /v1/leave", h.authed(h.handleLeave))
	mux.HandleFunc("POST /v1/hook/{event}", h.authed(h.handleHook))
	mux.HandleFunc("POST /v1/git/commit", h.authed(h.handleCommit))
	mux.HandleFunc("POST /v1/git/pre-commit", h.authed(h.handlePreCommit))
	mux.HandleFunc("POST /v1/git/pre-push", h.authed(h.handlePrePush))

	mux.HandleFunc("POST /v1/admin/invite", h.admin(h.handleInvite))
	mux.HandleFunc("POST /v1/admin/kick", h.admin(h.handleKick))
	mux.HandleFunc("POST /v1/admin/end", h.admin(h.handleEnd))
	mux.HandleFunc("POST /v1/admin/stop", h.admin(h.handleStop))

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return h.mcp },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: api.MaxBodyBytes})
	verify := auth.RequireBearerToken(h.verifyMCPToken, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})
	mux.Handle("/mcp", h.guard(verify(mcpHandler)))
	return mux
}

// guard rejects browser cross-origin requests and requests after End.
// Agents, the CLI and git hooks send no Origin header.
func (h *Hub) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			if u, err := url.Parse(origin); err != nil || !strings.EqualFold(u.Host, r.Host) {
				writeError(w, http.StatusForbidden, api.ErrorCodeForbidden, "cross-origin requests are not allowed")
				return
			}
		}
		h.mu.Lock()
		ended := h.ended
		h.mu.Unlock()
		if ended {
			writeError(w, http.StatusGone, api.ErrorCodeUnauthorized, "the host ended this session")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, m *member) (any, error)

// public serves unauthenticated JSON endpoints (only join).
func (h *Hub) public(fn func(w http.ResponseWriter, r *http.Request) (any, error)) http.HandlerFunc {
	return h.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.checkVersion(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, api.MaxBodyBytes)
		out, err := fn(w, r)
		h.respond(w, out, err)
	})).ServeHTTP
}

// authed serves JSON endpoints that need a guest token. The body is read
// before taking h.mu, so a slow client can't stall the hub; the handler then
// runs with h.mu held and must not block.
func (h *Hub) authed(fn handlerFunc) http.HandlerFunc {
	return h.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.checkVersion(w, r) {
			return
		}
		token, ok := bearer(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, api.ErrorCodeUnauthorized, "missing bearer token")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, api.MaxBodyBytes))
		if err != nil {
			h.respond(w, nil, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		out, member, err := h.locked(token, w, r, fn)
		if !member {
			writeError(w, http.StatusUnauthorized, api.ErrorCodeUnauthorized, "not a member of this session; join again with a new invite")
			return
		}
		h.respond(w, out, err)
	})).ServeHTTP
}

// locked runs fn for the token's member with h.mu held. The unlock is
// deferred because net/http recovers a handler's panic and keeps serving: a
// lock left held would hang every later request, mora end included.
func (h *Hub) locked(token string, w http.ResponseWriter, r *http.Request, fn handlerFunc) (out any, member bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m, ok := h.authenticate(token)
	if !ok {
		return nil, false, nil
	}
	out, err = fn(w, r, m)
	return out, true, err
}

// admin serves host-only endpoints, reachable only from the host machine.
func (h *Hub) admin(fn handlerFunc) http.HandlerFunc {
	return h.authed(func(w http.ResponseWriter, r *http.Request, m *member) (any, error) {
		if !m.host || !isLoopback(r.RemoteAddr) {
			return nil, state.ErrNotAdmin
		}
		return fn(w, r, m)
	})
}

func (h *Hub) checkVersion(w http.ResponseWriter, r *http.Request) bool {
	if v := r.Header.Get(api.VersionHeader); v != api.Version {
		writeError(w, http.StatusUpgradeRequired, api.ErrorCodeUpgrade,
			fmt.Sprintf("this hub speaks protocol %s but your mora sent %q; install the same mora version as the host", api.Version, v))
		return false
	}
	return true
}

func (h *Hub) verifyMCPToken(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m, ok := h.authenticate(token)
	if !ok {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{UserID: string(m.id)}, nil
}

func (h *Hub) respond(w http.ResponseWriter, out any, err error) {
	if err != nil {
		status, code := classify(err)
		writeError(w, status, code, err.Error())
		return
	}
	if out == nil {
		out = api.Empty{}
	}
	writeJSON(w, http.StatusOK, out)
}

// classify maps domain errors to HTTP statuses and API error codes.
func classify(err error) (int, string) {
	var maxBytes *http.MaxBytesError
	switch {
	case errors.As(err, &maxBytes):
		return http.StatusRequestEntityTooLarge, api.ErrorCodeBadRequest
	case errors.Is(err, state.ErrUnknownGuest):
		return http.StatusUnauthorized, api.ErrorCodeUnauthorized
	case errors.Is(err, state.ErrNotAdmin), errors.Is(err, state.ErrRoleLocked), errors.Is(err, state.ErrNotYourRole), errors.Is(err, errReadOnly), errors.Is(err, errNotTheUser):
		return http.StatusForbidden, api.ErrorCodeForbidden
	case errors.Is(err, state.ErrUnknownRecord), errors.Is(err, state.ErrNoRecipient):
		return http.StatusNotFound, api.ErrorCodeNotFound
	case errors.Is(err, state.ErrNameTaken), errors.Is(err, errWrongRepo), errors.Is(err, state.ErrStuck):
		return http.StatusConflict, api.ErrorCodeConflict
	case errors.Is(err, errBadInvite):
		return http.StatusForbidden, api.ErrorCodeForbidden
	case errors.Is(err, state.ErrLeaseLimit), errors.Is(err, state.ErrGuestLimit), errors.Is(err, state.ErrTooManyPaths),
		errors.Is(err, state.ErrMessageLimit):
		return http.StatusConflict, api.ErrorCodeLimit
	case errors.Is(err, state.ErrNoPaths), errors.Is(err, state.ErrBadName), errors.Is(err, state.ErrBadSessionID),
		errors.Is(err, state.ErrBadObjectID), errors.Is(err, state.ErrInvalidRequest), errors.Is(err, pathkey.ErrInvalid),
		errors.Is(err, errBadRequest):
		return http.StatusBadRequest, api.ErrorCodeBadRequest
	}
	return http.StatusInternalServerError, api.ErrorCodeInternal
}

var errBadRequest = errors.New("bad request")

// decode reads a strict JSON body: unknown fields and trailing data are errors.
func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return err
		}
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%w: trailing data after JSON body", errBadRequest)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client went away; nothing useful to do
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, api.ErrorBody{Error: api.ErrorDetail{Code: code, Message: msg}})
}

func bearer(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// parsePaths turns client paths into lease keys. Agents sometimes send
// absolute paths; those are made relative to the guest's clone.
func (m *member) parsePaths(raw []string) ([]pathkey.Ref, error) {
	out := make([]pathkey.Ref, 0, len(raw))
	for _, p := range raw {
		rel, err := relativize(m.repoRoot, p)
		if err != nil {
			return nil, err
		}
		ref, err := pathkey.Parse(rel)
		if err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, nil
}

// usablePaths is parsePaths for reports of what a tool call or a clone holds:
// one path the hub can't key must not leave the others uncoordinated. text
// tells the agent which were left out, and is "" when none were.
func (m *member) usablePaths(raw []string) (refs []pathkey.Ref, text string) {
	const show = 5
	var left []string
	for _, p := range raw {
		ref, err := m.parsePaths([]string{p})
		if err != nil {
			left = append(left, "- "+err.Error())
			continue
		}
		refs = append(refs, ref...)
	}
	if len(left) == 0 {
		return refs, ""
	}
	if over := len(left) - show; over > 0 {
		left = append(left[:show], fmt.Sprintf("- and %d more", over))
	}
	return refs, "mora can't coordinate these files, so nobody is told about changes to them:\n" + strings.Join(left, "\n")
}

// relativize converts p to a slash-separated path relative to root when it is
// absolute, and strips a leading "./" otherwise. Comparison ignores case,
// which matches Windows and macOS clones.
func relativize(root, p string) (string, error) {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	if !isAbs(p) {
		return strings.TrimPrefix(p, "./"), nil
	}
	root = strings.TrimSuffix(strings.ReplaceAll(root, `\`, "/"), "/")
	if root == "" {
		return "", fmt.Errorf("%w %q: absolute, and the hub doesn't know your clone's location", pathkey.ErrInvalid, p)
	}
	if len(p) > len(root) && strings.EqualFold(p[:len(root)], root) && p[len(root)] == '/' {
		return p[len(root)+1:], nil
	}
	return "", fmt.Errorf("%w %q: outside your clone %s", pathkey.ErrInvalid, p, root)
}

func isAbs(p string) bool {
	return strings.HasPrefix(p, "/") || len(p) >= 2 && p[1] == ':'
}

func secs(d time.Duration) int64 { return int64(d.Round(time.Second) / time.Second) }
