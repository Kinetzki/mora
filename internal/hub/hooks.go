package hub

import (
	"fmt"
	"net/http"
	"strings"

	"mora/internal/api"
	"mora/internal/pathkey"
	"mora/internal/state"
)

// handleHook serves every agent hook event. The mora CLI has already turned
// the agent's payload into repo-relative paths; this decides and explains.
func (h *Hub) handleHook(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.HookRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Session != "" { // an agent's hook; mora join's own report of modified files carries no session
		m.hooksSeen = true
	}
	now := h.cfg.Now()
	sid := state.SessionID(req.Session)
	channel := sessionChannel(req.Session)
	inst := instanceOf(r.Header)
	event := r.PathValue("event")
	if event != "session-end" {
		// Any hook call shows the agent is working, which keeps all its files.
		if err := h.st.AgentActive(now, m.id, inst, sid); err != nil {
			return nil, err
		}
	}

	switch event {
	case "session-start":
		// A conversation the hub hasn't seen, unless it carries an earlier one
		// on, starts with no task: what the agent did before is over.
		fresh := !h.st.KnownSession(m.id, sid) && req.Source != "resume" && req.Source != "compact"
		if err := h.st.StartSession(now, m.id, sid, inst, req.Agent, req.Branch); err != nil {
			return nil, err
		}
		if fresh {
			h.st.EndTask(now, m.id, inst)
		}
		h.notices(m, channel, inst, nil, false, 0) // opens the channel at the current end of the feed
		return api.HookResponse{Context: briefing(h.status(m, 0), h.othersRecordsFor(m, req.Dirty), h.st.InstanceLabel(m.id, inst))}, nil
	case "prompt":
		if err := h.st.StartSession(now, m.id, sid, inst, req.Agent, req.Branch); err != nil {
			return nil, err
		}
		return api.HookResponse{Context: noticesText(h.notices(m, channel, inst, nil, false, 10))}, nil
	case "pre-edit":
		return h.preEdit(m, req, inst)
	case "post-edit":
		return h.reportEdits(m, req, inst)
	case "shell-diff":
		// A shell diff sees the whole clone, other agents' edits included, so
		// it reports for the developer rather than for this agent.
		return h.reportEdits(m, req, "")
	case "stop":
		return api.HookResponse{}, h.snapshot(m, req)
	case "session-end":
		return api.HookResponse{}, h.st.EndSession(now, m.id, sid)
	default:
		return nil, fmt.Errorf("%w: unknown hook event %q", errBadRequest, event)
	}
}

// instanceOf reads the running agent a call comes from. A malformed value is
// ignored, so the call acts for the developer as it did before agents were
// told apart, instead of failing.
func instanceOf(header http.Header) state.InstanceID {
	if id := state.InstanceID(header.Get(api.AgentHeader)); state.ValidInstanceID(id) {
		return id
	}
	return ""
}

func (h *Hub) preEdit(m *member, req api.HookRequest, inst state.InstanceID) (api.HookResponse, error) {
	paths, err := m.parsePaths(req.Paths)
	if err != nil || len(paths) == 0 {
		return api.HookResponse{}, err
	}
	res, err := h.st.Claim(h.cfg.Now(), state.ClaimRequest{
		Guest:    m.id,
		Session:  state.SessionID(req.Session),
		Instance: inst,
		Agent:    req.Agent,
		Branch:   req.Branch,
		Paths:    paths,
		Edit:     true,
	})
	if err != nil {
		return api.HookResponse{}, err
	}
	results := toPathResults(res.Paths)
	if !res.Granted {
		return api.HookResponse{Deny: true, Reason: denyReason(results), Paths: results}, nil
	}
	notices := h.notices(m, sessionChannel(req.Session), inst, paths, true, 5)
	return api.HookResponse{Context: joinText(warningsText(results), noticesText(notices)), Paths: results}, nil
}

func (h *Hub) reportEdits(m *member, req api.HookRequest, inst state.InstanceID) (api.HookResponse, error) {
	paths, err := m.parsePaths(req.Paths)
	if err != nil || len(paths) == 0 {
		return api.HookResponse{}, err
	}
	res, err := h.st.ReportEdits(h.cfg.Now(), state.EditReport{
		Guest:    m.id,
		Session:  state.SessionID(req.Session),
		Instance: inst,
		Agent:    req.Agent,
		Branch:   req.Branch,
		Paths:    paths,
	})
	if err != nil {
		return api.HookResponse{}, err
	}
	results := toPathResults(res)
	var conflicts []string
	for _, pr := range results {
		if pr.Outcome != "conflict" {
			continue
		}
		for _, hd := range pr.Holders {
			conflicts = append(conflicts, "- "+holderLine(pr.Path, hd))
		}
	}
	text := warningsText(results)
	if len(conflicts) > 0 {
		text = joinText("mora CONFLICT: you modified files that a teammate, or another agent working in this clone, holds. Revert your changes to them, or stop and tell the user so they can coordinate:\n"+
			strings.Join(conflicts, "\n"), text)
	}
	return api.HookResponse{Context: text, Paths: results}, nil
}

// snapshot reports which files are modified in the guest's clone. Paths the
// hub can't key are skipped, and a truncated list is marked incomplete.
func (h *Hub) snapshot(m *member, req api.HookRequest) error {
	complete := req.Complete
	var dirty []pathkey.Ref
	for _, p := range req.Dirty {
		refs, err := m.parsePaths([]string{p})
		if err != nil {
			continue
		}
		if len(dirty) == h.cfg.State.MaxPathsPerCall {
			complete = false
			break
		}
		dirty = append(dirty, refs[0])
	}
	diffstat := make(map[string]string, len(req.Diffstat))
	for p, d := range req.Diffstat {
		if refs, err := m.parsePaths([]string{p}); err == nil {
			diffstat[refs[0].Key()] = d
		}
	}
	return h.st.ReportSnapshot(h.cfg.Now(), state.Snapshot{Guest: m.id, Dirty: dirty, Diffstat: diffstat, Complete: complete})
}

// othersRecordsFor collects teammates' unsettled change records for files
// the guest has modified, for the session briefing.
func (h *Hub) othersRecordsFor(m *member, dirty []string) map[string][]api.Record {
	const maxFiles = 50
	out := map[string][]api.Record{}
	for _, p := range dirty[:min(len(dirty), maxFiles)] {
		refs, err := m.parsePaths([]string{p})
		if err != nil {
			continue
		}
		if theirs := h.st.OthersRecords(h.cfg.Now(), refs[0], m.id); len(theirs) > 0 {
			out[refs[0].Display()] = toRecords(theirs)
		}
	}
	return out
}

func warningsText(results []api.PathResult) string {
	var lines []string
	for _, pr := range results {
		for _, w := range pr.Warnings {
			lines = append(lines, "- "+w)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "mora warnings:\n" + strings.Join(lines, "\n")
}

func joinText(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}
