package hub

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"mora/internal/api"
	"mora/internal/pathkey"
	"mora/internal/state"
)

const (
	channelCLI = "cli"
	channelMCP = "mcp"
)

func sessionChannel(id string) string { return "session:" + id }

func (h *Hub) handleInvitePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "This is a mora invite.\n\nIn your clone of the repository, run:\n\n  mora join %s\n",
		strings.TrimSuffix(h.cfg.PublicURL, "/")+r.URL.Path)
}

func (h *Hub) handleJoin(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req api.JoinRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m, token, err := h.join(req.Invite, req.Name, req.RepoFingerprint, req.RepoRoot)
	if err != nil {
		return nil, err
	}
	return api.JoinResponse{
		GuestID:           string(m.id),
		Name:              h.nameOf(m.id),
		Token:             token,
		SessionID:         h.sessionID,
		HostName:          h.cfg.HostName,
		CrossBranch:       h.cfg.State.CrossBranch.String(),
		IntegrationBranch: h.cfg.IntegrationBranch,
	}, nil
}

// status builds the board as the member sees it.
func (h *Hub) status(m *member, recordLimit int) api.StatusResponse {
	now := h.cfg.Now()
	board := h.st.Board(now, recordLimit)
	resp := api.StatusResponse{
		SessionID:         h.sessionID,
		HostName:          h.cfg.HostName,
		HubVersion:        h.cfg.Version,
		You:               h.nameOf(m.id),
		CrossBranch:       h.cfg.State.CrossBranch.String(),
		IntegrationBranch: h.cfg.IntegrationBranch,
		Leases:            toLeases(board.Leases),
		Plans:             toPlans(board.Plans, now),
		Tasks:             toTasks(board.Tasks),
		Roles:             toRoles(board.Roles),
		Lanes:             toLanes(h.st.Lanes(now, m.id)),
		Records:           toRecords(board.Records),
	}
	for _, g := range h.st.Guests() {
		mm := h.members[g.ID]
		if mm == nil {
			continue
		}
		resp.Guests = append(resp.Guests, api.Guest{Name: g.Name, Host: mm.host, Hooks: mm.hooksSeen, LastSeenS: secs(now.Sub(mm.lastSeen))})
	}
	return resp
}

func (h *Hub) handleStatus(_ http.ResponseWriter, _ *http.Request, m *member) (any, error) {
	resp := h.status(m, 20)
	resp.Notices = h.notices(m, channelCLI, "", nil, false, 0)
	return resp, nil
}

func (h *Hub) handleClaim(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.ClaimRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	paths, err := m.parsePaths(req.Paths)
	if err != nil {
		return nil, err
	}
	if req.HoldSecs < 0 {
		return nil, fmt.Errorf("%w: files can't be held for a negative time", errBadRequest)
	}
	tree, err := treeOf(r.Header)
	if err != nil {
		return nil, err
	}
	// The claim is the developer's, whichever agent runs the command. Only a
	// read-only role follows that agent.
	if reason := h.readOnlyReason(m, h.callingAgent(m, r)); reason != "" && !req.DryRun {
		return nil, fmt.Errorf("%w: %s", errReadOnly, reason)
	}
	res, err := h.st.Claim(h.cfg.Now(), state.ClaimRequest{
		Guest:  m.id,
		Agent:  "cli",
		Branch: req.Branch,
		Tree:   tree,
		Paths:  paths,
		Intent: req.Intent,
		Source: state.SourceCLI,
		Hold:   time.Duration(req.HoldSecs) * time.Second,
		DryRun: req.DryRun,
	})
	if err != nil {
		return nil, err
	}
	return api.ClaimResponse{Granted: res.Granted, Paths: toPathResults(res.Paths), Notices: h.notices(m, channelCLI, "", nil, false, 0)}, nil
}

func (h *Hub) handleWait(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.WaitRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	paths, err := m.parsePaths(req.Paths)
	if err != nil {
		return nil, err
	}
	tree, err := treeOf(r.Header)
	if err != nil {
		return nil, err
	}
	res, err := h.st.Claim(h.cfg.Now(), state.ClaimRequest{
		Guest:    m.id,
		Instance: h.callingAgent(m, r), // so the guest's other agents count as holders too
		Branch:   req.Branch,
		Tree:     tree,
		Paths:    paths,
		DryRun:   true,
		Wait:     true,
	})
	if err != nil {
		return nil, err
	}
	return api.WaitResponse{
		Granted: res.Granted,
		Yield:   slices.ContainsFunc(res.Paths, func(pr state.PathResult) bool { return pr.Yield }),
		Paths:   toPathResults(res.Paths),
	}, nil
}

func (h *Hub) handleRelease(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.ReleaseRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Force && !isLoopback(r.RemoteAddr) {
		return nil, state.ErrNotAdmin
	}
	res, err := h.release(m, req, "") // people release for the developer, whichever agent holds the file
	if err != nil {
		return nil, err
	}
	res.Notices = h.notices(m, channelCLI, "", nil, false, 0)
	return res, nil
}

func (h *Hub) release(m *member, req api.ReleaseRequest, inst state.InstanceID) (api.ReleaseResponse, error) {
	var paths []pathkey.Ref
	if !req.All {
		var err error
		if paths, err = m.parsePaths(req.Paths); err != nil {
			return api.ReleaseResponse{}, err
		}
	}
	res, err := h.st.Release(h.cfg.Now(), state.ReleaseRequest{Guest: m.id, Instance: inst, Paths: paths, All: req.All, Summary: req.Summary, Force: req.Force})
	if err != nil {
		return api.ReleaseResponse{}, err
	}
	return api.ReleaseResponse{
		Released:    displays(res.Released),
		Recorded:    displays(res.Recorded),
		Uncommitted: displays(res.Uncommitted),
		Unpushed:    displays(res.Unpushed),
	}, nil
}

// shareNudge tells a releasing agent which changes teammates can't get until
// they are committed and pushed; "" when there are none.
func shareNudge(res api.ReleaseResponse) string {
	var lines []string
	if len(res.Uncommitted) > 0 {
		lines = append(lines, "Teammates can't get your changes to "+strings.Join(res.Uncommitted, ", ")+" until you commit and push them. Commit and push now, or tell the user to.")
	}
	if len(res.Unpushed) > 0 {
		lines = append(lines, strings.Join(res.Unpushed, ", ")+" is committed, but mora hasn't seen it pushed. Push it so teammates can pull it.")
	}
	return strings.Join(lines, "\n")
}

func (h *Hub) handlePlan(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.PlanRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	overlaps, err := h.plan(m, req)
	if err != nil {
		return nil, err
	}
	return api.PlanResponse{Overlaps: overlaps, Notices: h.notices(m, channelCLI, "", nil, false, 0)}, nil
}

func (h *Hub) plan(m *member, req api.PlanRequest) ([]api.PlanOverlap, error) {
	paths, err := m.parsePaths(req.Paths)
	if err != nil {
		return nil, err
	}
	overlaps, err := h.st.BroadcastPlan(h.cfg.Now(), m.id, paths, req.Summary)
	if err != nil {
		return nil, err
	}
	out := make([]api.PlanOverlap, 0, len(overlaps))
	for _, o := range overlaps {
		out = append(out, api.PlanOverlap{Path: o.Path.Display(), Holders: toHolders(o.Holders), Planners: o.Planners})
	}
	return out, nil
}

// handleTask serves mora agent task, for agents that only have a shell. The
// task goes to the agent the command ran under when that agent has called in
// before, and to the developer otherwise.
func (h *Hub) handleTask(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.TaskRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	resp, err := h.task(m, h.callingAgent(m, r), req.Description)
	if err != nil {
		return nil, err
	}
	resp.Notices = h.notices(m, channelCLI, "", nil, false, 0)
	return resp, nil
}

func (h *Hub) task(m *member, inst state.InstanceID, description string) (api.TaskResponse, error) {
	now := h.cfg.Now()
	if err := h.st.AgentActive(now, m.id, inst, ""); err != nil {
		return api.TaskResponse{}, err
	}
	res, err := h.st.StartTask(now, m.id, inst, description)
	if err != nil {
		return api.TaskResponse{}, err
	}
	others := othersText(h.status(m, 0), h.st.InstanceLabel(m.id, inst))
	return api.TaskResponse{Previous: res.Previous, Holding: displays(res.Holding), Others: others}, nil
}

// handleMessage serves mora agent message, for agents that only have a shell.
func (h *Hub) handleMessage(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.MessageRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return h.message(m, h.callingAgent(m, r), req)
}

func (h *Hub) message(m *member, inst state.InstanceID, req api.MessageRequest) (api.MessageResponse, error) {
	now := h.cfg.Now()
	if err := h.st.AgentActive(now, m.id, inst, ""); err != nil {
		return api.MessageResponse{}, err
	}
	msg := state.MessageRequest{Guest: m.id, Instance: inst, To: req.To, Text: req.Text}
	if req.HolderOf != "" {
		refs, err := m.parsePaths([]string{req.HolderOf})
		if err != nil {
			return api.MessageResponse{}, err
		}
		msg.HolderOf = refs[0]
	}
	sent, err := h.st.SendMessage(now, msg)
	if err != nil {
		return api.MessageResponse{}, err
	}
	return api.MessageResponse{Sent: toRecipients(sent)}, nil
}

var errNotTheUser = errors.New("only a person can say something as the user, in a terminal outside their coding agent. A session tells another one something with message_session, or mora agent message")

// handleTell serves mora tell, with which a person tells their own sessions
// something. What an agent sends must never pass for that: the sessions act on it.
// An agent the hub hasn't heard of is still known by its program.
func (h *Hub) handleTell(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.TellRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	program, _, _ := strings.Cut(string(instanceOf(r.Header)), ":")
	if h.callingAgent(m, r) != "" || program == "claude" || program == "codex" {
		return nil, errNotTheUser
	}
	told, err := h.st.Tell(h.cfg.Now(), m.id, req.To, req.Text)
	if err != nil {
		return nil, err
	}
	return api.MessageResponse{Sent: toRecipients(told)}, nil
}

// handleInbox serves mora agent inbox. Agents with hooks or MCP don't need it:
// their messages come with the next reply.
func (h *Hub) handleInbox(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	return h.inbox(m, h.callingAgent(m, r), false), nil
}

// inbox takes the messages the agent inst may read now. A session with a role
// may be running while its user is away, and then a teammate's request has no
// business there: it waits for a turn the user started (userHere).
func (h *Hub) inbox(m *member, inst state.InstanceID, userHere bool) api.InboxResponse {
	now, take := h.cfg.Now(), h.st.TakeMessages
	if _, ok := h.st.RoleOf(now, m.id, inst); ok && !userHere {
		take = h.st.TakeOwnMessages
	}
	msgs, left := take(now, m.id, inst)
	return api.InboxResponse{Messages: toMessages(msgs), More: left}
}

func (h *Hub) handleLog(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var ref pathkey.Ref
	if p := r.URL.Query().Get("path"); p != "" {
		refs, err := m.parsePaths([]string{p})
		if err != nil {
			return nil, err
		}
		ref = refs[0]
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return api.LogResponse{Records: toRecords(h.st.Records(h.cfg.Now(), ref, limit))}, nil
}

func (h *Hub) handleFeed(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	events, gap, err := h.st.Feed(h.cfg.Now(), m.id, after, min(max(limit, 0), 500))
	if err != nil {
		return nil, err
	}
	resp := api.FeedResponse{Events: h.toEvents(events), Gap: gap, Last: after}
	if len(events) > 0 {
		resp.Last = events[len(events)-1].Seq
	}
	return resp, nil
}

func (h *Hub) handleSettle(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.SettleRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	_, err := h.st.Settle(h.cfg.Now(), m.id, req.Records)
	return nil, err
}

func (h *Hub) handleLeave(_ http.ResponseWriter, _ *http.Request, m *member) (any, error) {
	if m.host {
		return nil, fmt.Errorf("%w: the host ends the session with mora end", errBadRequest)
	}
	return nil, h.removeMember(m, "left the session")
}

func (h *Hub) handleCommit(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.CommitRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	tree, err := treeOf(r.Header)
	if err != nil {
		return nil, err
	}
	files := make([]state.CommitFile, 0, len(req.Files))
	for _, f := range req.Files {
		refs, err := m.parsePaths([]string{f.Path})
		if err != nil {
			continue // a path the hub can't key (outside the clone) has no lease or record to update
		}
		files = append(files, state.CommitFile{Path: refs[0], Blob: f.Blob})
	}
	if len(files) == 0 {
		return api.CommitResponse{}, nil
	}
	released, err := h.st.Commit(h.cfg.Now(), state.CommitRequest{Guest: m.id, Instance: h.callingAgent(m, r), Sha: req.Sha, Branch: req.Branch, Tree: tree, Files: files})
	if err != nil {
		return nil, err
	}
	return api.CommitResponse{Released: displays(released)}, nil
}

func (h *Hub) handlePreCommit(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.CheckFilesRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return h.checkFiles(m, req.Paths, h.callingAgent(m, r))
}

// callingAgent is the agent a git hook or mora agent command ran for, when that
// agent has called in before; otherwise the call is the developer's own.
func (h *Hub) callingAgent(m *member, r *http.Request) state.InstanceID {
	if inst := instanceOf(r.Header); h.st.KnownInstance(m.id, inst) {
		return inst
	}
	return ""
}

func (h *Hub) handlePrePush(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.PushRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if len(req.Shas) > 0 {
		if _, err := h.st.MarkPushed(h.cfg.Now(), m.id, req.Shas); err != nil {
			return nil, err
		}
	}
	return h.checkFiles(m, req.Paths, h.callingAgent(m, r))
}

// checkFiles warns about files in a commit or push that someone else holds:
// a teammate, or, when an agent runs git, another agent in the same clone,
// whose unfinished work a `git add -A` sweeps up.
func (h *Hub) checkFiles(m *member, raw []string, inst state.InstanceID) (api.CheckFilesResponse, error) {
	var resp api.CheckFilesResponse
	paths := make([]pathkey.Ref, 0, len(raw))
	for _, p := range raw {
		if refs, err := m.parsePaths([]string{p}); err == nil {
			paths = append(paths, refs[0])
		}
	}
	for chunk := range slices.Chunk(paths, h.cfg.State.MaxPathsPerCall) {
		res, err := h.st.Claim(h.cfg.Now(), state.ClaimRequest{Guest: m.id, Instance: inst, Paths: chunk, DryRun: true})
		if err != nil {
			return resp, err
		}
		for _, pr := range res.Paths {
			for _, hd := range pr.Holders {
				resp.Warnings = append(resp.Warnings, holderLine(pr.Path.Display(), toHolders([]state.Holder{hd})[0]))
			}
		}
	}
	return resp, nil
}

func (h *Hub) handleInvite(_ http.ResponseWriter, r *http.Request, _ *member) (any, error) {
	var req api.InviteRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Revoke != "" {
		switch n := h.revokeInvite(req.Revoke); {
		case n == 0 && req.Revoke == "all":
			return nil, fmt.Errorf("%w: no invite link is open", state.ErrNotFound)
		case n == 0:
			return nil, fmt.Errorf("%w: no invite %q", state.ErrNotFound, req.Revoke)
		}
		return api.InviteResponse{}, nil
	}
	if req.ExpiresSecs < 0 || req.Uses < 0 {
		return nil, fmt.Errorf("%w: an invite's time and number of uses can't be negative", errBadRequest)
	}
	ttl := time.Duration(req.ExpiresSecs) * time.Second
	if ttl <= 0 {
		ttl = DefaultInviteTTL
	}
	code, expires := h.newInvite(ttl, req.Uses)
	return api.InviteResponse{Code: code, URL: h.InviteURL(code), ExpiresAt: expires}, nil
}

func (h *Hub) handleKick(_ http.ResponseWriter, r *http.Request, host *member) (any, error) {
	var req api.KickRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	for _, g := range h.st.Guests() {
		if !strings.EqualFold(g.Name, req.Name) {
			continue
		}
		m := h.members[g.ID]
		if m == nil || m == host {
			return nil, fmt.Errorf("%w: the host can't remove themselves", errBadRequest)
		}
		if err := h.removeMember(m, "removed by the host"); err != nil {
			return nil, err
		}
		// The link they joined with would let them straight back in.
		return api.KickResponse{InvitesRevoked: h.revokeInvite("all")}, nil
	}
	return nil, fmt.Errorf("%w: nobody named %q", state.ErrNotFound, req.Name)
}

func (h *Hub) handleEnd(_ http.ResponseWriter, _ *http.Request, _ *member) (any, error) {
	h.end()
	return nil, nil
}
