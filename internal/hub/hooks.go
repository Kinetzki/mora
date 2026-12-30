package hub

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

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
	tree, err := treeOf(r.Header)
	if err != nil {
		return nil, err
	}
	now := h.cfg.Now()
	sid := state.SessionID(req.Session)
	channel := sessionChannel(req.Session)
	inst := instanceOf(r.Header)
	event := r.PathValue("event")
	branch := req.Branch // of the clone itself, for the calls that are about no file
	if !tree.IsZero() {
		branch = ""
	}
	if event == "session-start" {
		// Before anything records the process this conversation runs in now.
		if err := h.st.ResumeSession(now, m.id, sid, inst); err != nil {
			return nil, err
		}
		h.st.StartConversation(now, m.id, inst, sid, req.Source)
	}
	if event != "session-start" && event != "session-end" && (inst != "" || sid != "") {
		// Any other hook call shows the agent is working, which keeps all its
		// files. A session that starts, resumes or compacts may wait for its user,
		// and a call that names no agent only says which files are modified.
		if err := h.st.AgentActive(now, m.id, inst, sid); err != nil {
			return nil, err
		}
	}

	switch event {
	case "session-start":
		// A conversation the hub hasn't seen, unless it carries an earlier one
		// on, starts with no task: what the agent did before is over.
		fresh := !h.st.KnownSession(m.id, sid) && req.Source != "resume" && req.Source != "compact"
		if err := h.st.StartSession(now, m.id, sid, inst, req.Agent, branch); err != nil {
			return nil, err
		}
		if fresh {
			h.st.EndTask(now, m.id, inst)
			h.st.EndWaits(m.id, inst)
		}
		// A conversation that goes on (resumed, compacted) gets what it hasn't
		// read yet; for a new one this opens its channel, with nothing unread.
		unread := noticesText(h.toNotices(h.news(m, state.NoticeQuery{Instance: inst, Channel: channel, Limit: 10, Except: onBoard})))
		brief := briefing(h.status(m, 0), h.othersRecordsFor(m, req.Dirty), h.st.InstanceLabel(m.id, inst))
		// The board can be long, and Cursor's adapter cuts long text at the end:
		// what won't be said again comes first.
		// A conversation can be compacted in the middle of a turn that nobody typed.
		return api.HookResponse{Context: joinText(h.saidOnce(m, inst, req.Source != "compact"), brief, unread)}, nil
	case "prompt":
		if err := h.st.StartSession(now, m.id, sid, inst, req.Agent, branch); err != nil {
			return nil, err
		}
		h.st.EndWake(m.id, inst)
		typed := req.Source != api.SourceWake
		return api.HookResponse{Context: joinText(
			letGoText(h.st.TakeLetGo(now, m.id, sid)),
			h.promptNews(m, channel, inst, typed),
			h.saidOnce(m, inst, typed))}, nil
	case "pre-edit":
		return h.preEdit(m, req, tree, inst, startedWhenFree(r.Header))
	case "post-edit":
		if req.Session == "" { // mora join reports what was modified before; no agent reads this
			return h.found(m, req, tree, "", 0)
		}
		resp, err := h.reportEdits(m, req, tree, inst)
		if err == nil {
			resp.Context = joinText(resp.Context, h.saidOnce(m, inst, false))
		}
		return resp, err
	case "shell-diff":
		// It may come from a subagent, so what is said once isn't said here: it
		// has to reach the main conversation.
		return h.found(m, req, tree, inst, ranFor(r.Header))
	case "stop":
		req.Complete = req.Complete || r.Header.Get(api.CompleteHeader) == "1"
		if err := h.snapshot(m, req, tree); err != nil {
			return nil, err
		}
		if req.Source == api.SourceFinished {
			if err := h.st.EndTurn(now, m.id, inst, sid); err != nil {
				return nil, err
			}
		}
		return api.HookResponse{Trees: displays(h.st.ChangedTrees(m.id))}, nil
	case "session-end":
		h.st.EndWake(m.id, inst)
		return api.HookResponse{}, h.st.EndSession(now, m.id, sid)
	default:
		return nil, fmt.Errorf("%w: unknown hook event %q", errBadRequest, event)
	}
}

// promptNews is what happened since an agent's last prompt. Few sessions look at
// the board by themselves, so it names what the others work on whenever that
// changed. When the user typed the prompt, it also says what the others see this
// session working on: what is asked for next is often something else.
func (h *Hub) promptNews(m *member, channel string, inst state.InstanceID, typed bool) string {
	news := h.news(m, state.NoticeQuery{Instance: inst, Channel: channel, Limit: 10, Except: []state.EventType{state.EventTaskStarted}})
	var own, others string
	if typed {
		own = h.askForTask(m, inst)
		if task := h.st.TaskOf(m.id, inst); task != "" {
			own = "mora: the others see this session working on " + quote(task) + ". If your user asks for something else now, call start_task before you begin."
		}
	}
	if news.Except {
		others = newTasksText(h.status(m, 0), h.st.InstanceLabel(m.id, inst))
	}
	return joinText(own, others, noticesText(h.toNotices(news)))
}

// askForTask reminds an agent that hasn't said what it is working on. A task in
// the user's own name may be its: not every connection can name its agent, and
// Cursor's can't.
func (h *Hub) askForTask(m *member, inst state.InstanceID) string {
	if h.st.TaskOf(m.id, inst) != "" || h.st.TaskOf(m.id, "") != "" {
		return ""
	}
	return "mora: " + noTaskText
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

// treeOf reads which work tree a call is about; zero is the clone itself. One that
// can't be read fails the call: taken for the clone, it could free what is still
// changed there.
func treeOf(header http.Header) (pathkey.Ref, error) {
	escaped := header.Get(api.TreeHeader)
	if escaped == "" {
		return pathkey.Ref{}, nil
	}
	name, err := url.PathUnescape(escaped)
	if err != nil {
		return pathkey.Ref{}, fmt.Errorf("%w: %s: %v", errBadRequest, api.TreeHeader, err)
	}
	tree, err := pathkey.Parse(name)
	if err != nil {
		return pathkey.Ref{}, fmt.Errorf("%s: %w", api.TreeHeader, err)
	}
	return tree, nil
}

// ranFor reads how long the shell command behind a call ran. An older mora
// doesn't say, and then anything recent may have changed the files.
func ranFor(header http.Header) time.Duration {
	ms, err := strconv.ParseInt(header.Get(api.RanHeader), 10, 64)
	if err != nil || ms < 0 || ms > (24*time.Hour).Milliseconds() {
		return 15 * time.Minute
	}
	return time.Duration(ms) * time.Millisecond
}

func (h *Hub) preEdit(m *member, req api.HookRequest, tree pathkey.Ref, inst state.InstanceID, wakes bool) (api.HookResponse, error) {
	paths, unusable := m.usablePaths(req.Paths)
	if len(paths) == 0 {
		return api.HookResponse{Context: unusable}, nil
	}
	if reason := h.readOnlyReason(m, inst); reason != "" {
		return api.HookResponse{Deny: true, Reason: joinText("mora: this edit is denied: "+reason, h.saidOnce(m, inst, false))}, nil
	}
	res, err := h.st.Claim(h.cfg.Now(), state.ClaimRequest{
		Guest:    m.id,
		Session:  state.SessionID(req.Session),
		Instance: inst,
		Agent:    req.Agent,
		Branch:   req.Branch,
		Tree:     tree,
		Paths:    paths,
		Edit:     true,
	})
	if err != nil {
		return api.HookResponse{}, err
	}
	results := toPathResults(res.Paths)
	if !res.Granted {
		return api.HookResponse{Deny: true, Reason: joinText(denyReason(results, wakes), unusable, h.saidOnce(m, inst, false)), Paths: results}, nil
	}
	notices := h.notices(m, sessionChannel(req.Session), inst, paths, true, 5)
	return api.HookResponse{Context: joinText(warningsText(results), unusable, h.askForTask(m, inst), noticesText(notices), h.saidOnce(m, inst, false)), Paths: results}, nil
}

// saidOnce tells the agent inst who waits for files it holds, and gives it the
// messages other sessions left for it. Neither is ever repeated, so call it
// only for a reply that agent's main conversation reads. userHere says that its
// user started this turn (see inbox).
func (h *Hub) saidOnce(m *member, inst state.InstanceID, userHere bool) string {
	now := h.cfg.Now()
	role, _ := h.st.RoleOf(now, m.id, inst)
	return joinText(wantedText(h.st.TakeWanted(now, m.id, inst)), inboxText(h.inbox(m, inst, userHere), role.Role))
}

func (h *Hub) reportEdits(m *member, req api.HookRequest, tree pathkey.Ref, inst state.InstanceID) (api.HookResponse, error) {
	paths, unusable := m.usablePaths(req.Paths)
	if len(paths) == 0 {
		return api.HookResponse{Context: unusable}, nil
	}
	res, err := h.st.ReportEdits(h.cfg.Now(), state.EditReport{
		Guest:    m.id,
		Session:  state.SessionID(req.Session),
		Instance: inst,
		Agent:    req.Agent,
		Branch:   req.Branch,
		Tree:     tree,
		Paths:    paths,
	})
	if err != nil {
		return api.HookResponse{}, err
	}
	results := toPathResults(res)
	return api.HookResponse{Context: joinText(conflictText(results, true), warningsText(results), unusable), Paths: results}, nil
}

// found reports files that changed with no edit tool saying who did it: while
// the agent inst ran a shell command for ran, or before anyone looked.
func (h *Hub) found(m *member, req api.HookRequest, tree pathkey.Ref, inst state.InstanceID, ran time.Duration) (api.HookResponse, error) {
	paths, unusable := m.usablePaths(req.Paths)
	if len(paths) == 0 {
		return api.HookResponse{Context: unusable}, nil
	}
	res, err := h.st.ReportFound(h.cfg.Now(), state.FoundReport{
		Guest:    m.id,
		Session:  state.SessionID(req.Session),
		Instance: inst,
		Ran:      ran,
		Agent:    req.Agent,
		Branch:   req.Branch,
		Tree:     tree,
		Paths:    paths,
	})
	if err != nil {
		return api.HookResponse{}, err
	}
	results := toPathResults(res.Paths)
	readOnly := ""
	if res.Sure {
		readOnly = h.readOnlyShellText(m, state.SessionID(req.Session), paths)
	}
	return api.HookResponse{Context: joinText(readOnly, conflictText(results, res.Sure), warningsText(results), askText(displays(res.Ask)), unusable), Paths: results}, nil
}

// conflictText names the files someone else holds that changed here. byYou says
// that the agent reading it changed them, as far as mora can tell.
func conflictText(results []api.PathResult, byYou bool) string {
	var conflicts []string
	for _, pr := range results {
		if pr.Outcome != "conflict" {
			continue
		}
		for _, hd := range pr.Holders {
			conflicts = append(conflicts, "- "+holderLine(pr.Path, hd))
		}
	}
	if len(conflicts) == 0 {
		return ""
	}
	head := "mora CONFLICT: you modified files that a teammate, or another agent working in this clone, holds. Revert your changes to them, or stop and tell the user so they can coordinate:\n"
	if !byYou {
		head = "mora CONFLICT: files that a teammate holds were changed in this clone. If you changed them, revert that, or stop and tell the user so they can coordinate:\n"
	}
	return head + strings.Join(conflicts, "\n")
}

// askText has the agent say whether its shell command changed files that
// another session may have changed just as well.
func askText(files []string) string {
	if len(files) == 0 {
		return ""
	}
	return "mora: these files changed while your command ran, and mora can't tell which of your user's sessions changed them: " + listed(files, 10) +
		". If your command did, call claim_scope for them. If not, leave them alone."
}

// snapshot reports which files are modified in one work tree of the guest's. Paths
// the hub can't key are skipped, and a truncated list is marked incomplete.
func (h *Hub) snapshot(m *member, req api.HookRequest, tree pathkey.Ref) error {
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
	return h.st.ReportSnapshot(h.cfg.Now(), state.Snapshot{Guest: m.id, Tree: tree, Dirty: dirty, Diffstat: diffstat, Complete: complete})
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
	const most = 10 // a formatter can touch every file another session left changed
	var lines []string
	for _, pr := range results {
		for _, w := range pr.Warnings {
			lines = append(lines, "- "+w)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if more := len(lines) - most; more > 0 {
		lines = append(lines[:most], fmt.Sprintf("- and %d more like these", more))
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
