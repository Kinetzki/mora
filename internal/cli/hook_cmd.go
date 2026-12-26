package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"mora/internal/adapters"
	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
)

const (
	hookTimeout       = 2 * time.Second // below the 5 s timeout mora writes into agent hook configs
	hookFetchTimeout  = 2 * time.Second // after the hub call, still inside those 5 s
	replayTimeout     = time.Second     // the hub has just answered, so it won't take long
	sessionEndTimeout = time.Second     // Codex gives SessionEnd hooks 1-3 s
	maxHookPaths      = 200
	maxHashedBytes    = 32 << 20 // of modified files read before each shell command
)

// runHook serves `mora hook <agent> <event>`, called by coding agents. It
// must never break the agent: every failure allows the edit (fail open) and,
// where the agent can show it, says why. It exits 0 within milliseconds when
// the clone isn't in a session, because committed hook configs run everywhere.
func runHook(ctx context.Context, env *Env, args []string) (code int) {
	// A Go panic exits 2, which Claude Code and Codex read as "block this":
	// a bug here would stop edits, prompts or the end of a turn.
	defer func() {
		if p := recover(); p != nil {
			warnf(env, "mora hook: internal error (%v), so this call was not coordinated. Please report it:\n%s", p, debug.Stack())
			code = ExitOK
		}
	}()
	if len(args) != 2 {
		warnf(env, "usage: mora hook <claude|codex|cursor> <event>\n")
		return ExitOK
	}
	adapter, err := adapters.Get(args[0])
	if err != nil {
		warnf(env, "mora hook: %v\n", err)
		return ExitOK
	}
	event, err := adapters.ParseEvent(args[1])
	if err != nil {
		warnf(env, "mora hook: %v\n", err)
		return ExitOK
	}
	payload, _ := io.ReadAll(io.LimitReader(env.Stdin, 4<<20))
	payload = bytes.TrimPrefix(payload, []byte("\xef\xbb\xbf")) // Windows PowerShell 5.1 pipes add a BOM
	in, err := adapter.Parse(event, payload)
	if err != nil {
		warnf(env, "mora hook: %v\n", err)
		return ExitOK
	}
	if in.Cwd == "" {
		in.Cwd, _ = env.Getwd()
	}
	// Sessions are filed under the clone's canonical root; the agent may name
	// the same directory through a symlink, a short name or Git Bash's /c/ form.
	in.Cwd = gitx.Canonical(in.Cwd)
	sess, err := client.Find(env.Home, in.Cwd)
	if err != nil || sess.Ended {
		return ExitOK
	}
	run := &hookRun{ctx: ctx, env: env, agent: adapter.Name(), instance: env.agentID(), sess: sess, repo: &gitx.Repo{Root: sess.RepoRoot}, in: in, session: safeSessionID(in.Session)}
	out := run.handle(event)
	if out.Deny {
		out.Reason = joinLines(out.Reason, run.replayed)
	} else {
		out.Context = joinLines(run.replayed, out.Context)
	}
	stdout, code := adapter.Render(event, out)
	if len(stdout) > 0 {
		env.Stdout.Write(stdout)
	}
	return code
}

type hookRun struct {
	ctx      context.Context
	env      *Env
	agent    string
	instance string // the running agent (window) the hook fires in, so the hub tells parallel agents apart
	sess     *client.Session
	repo     *gitx.Repo
	in       adapters.Input
	session  string
	replayed string // what the hub said about files edited while it was unreachable
}

func (r *hookRun) client(timeout time.Duration) *client.Client {
	c := r.sess.Client(timeout)
	c.Agent = r.instance
	return c
}

func (r *hookRun) handle(event adapters.Event) adapters.Output {
	switch event {
	case adapters.SessionStart:
		dirty, _ := r.repo.Dirty()
		resp, err := r.call("session-start", api.HookRequest{Branch: r.repo.Branch(), Dirty: capPaths(dirty), Source: r.in.Source}, hookTimeout)
		return adapters.Output{Context: joinLines(resp.Context, r.failure(err))}
	case adapters.Prompt:
		resp, err := r.call("prompt", api.HookRequest{Branch: r.repo.Branch(), Source: r.in.Source}, hookTimeout)
		return adapters.Output{Context: joinLines(resp.Context, r.failure(err))}
	case adapters.PreEdit:
		return r.preEdit()
	case adapters.PostEdit:
		paths := r.paths()
		if len(paths) == 0 {
			return adapters.Output{}
		}
		resp, err := r.call("post-edit", api.HookRequest{Branch: r.repo.Branch(), Paths: paths}, hookTimeout)
		if client.IsUnreachable(err) {
			r.rememberOffline(paths)
		}
		return adapters.Output{Context: joinLines(resp.Context, r.failure(err))}
	case adapters.PreShell:
		r.saveShellSnapshot()
		return adapters.Output{}
	case adapters.PostShell, adapters.PostShellFailed:
		return r.postShell()
	case adapters.Stop:
		dirty, err := r.repo.Dirty()
		if err != nil {
			// An empty list would tell the hub every file was reverted, and it
			// would free the leases that protect uncommitted work.
			warnf(r.env, "mora: couldn't list modified files (%v), so this turn's snapshot was skipped\n", err)
			return adapters.Output{}
		}
		capped := capPaths(dirty)
		_, err = r.call("stop", api.HookRequest{Source: r.in.Source, Dirty: capped, Diffstat: r.repo.Numstat(capped), Complete: len(capped) == len(dirty)}, hookTimeout)
		if err != nil && !client.IsUnreachable(err) && !client.IsSessionGone(err) {
			warnf(r.env, "mora: %v\n", err)
		}
		return adapters.Output{}
	case adapters.SessionEnd:
		_, _ = r.call("session-end", api.HookRequest{}, sessionEndTimeout) // leases expire on their own if this is lost
		return adapters.Output{}
	}
	return adapters.Output{}
}

func (r *hookRun) preEdit() adapters.Output {
	paths := r.paths()
	if len(paths) == 0 {
		return adapters.Output{}
	}
	if r.in.Subagent {
		// A subagent shares its parent's process, so the hub can't tell its
		// work from the parent's: the session would be on two tasks at once.
		return adapters.Output{Deny: true, Reason: subagentEditReason}
	}
	branch := r.repo.Branch()
	resp, err := r.call("pre-edit", api.HookRequest{Branch: branch, Paths: paths}, hookTimeout)
	if err != nil {
		if client.IsUnreachable(err) {
			r.rememberOffline(paths)
		}
		return adapters.Output{Context: r.failure(err)}
	}
	if resp.Deny {
		return adapters.Output{Deny: true, Reason: resp.Reason}
	}
	warnings, settled := staleWarnings(r.repo, resp.Paths, branch, r.sess.IntegrationBranch, r.fetcher())
	settle(r.ctx, r.sess, settled)
	text := resp.Context
	if len(warnings) > 0 {
		text = joinLines(text, "mora: before editing, note:\n- "+strings.Join(warnings, "\n- "))
	}
	return adapters.Output{Context: text}
}

// fetcher fetches a teammate's branch at most once per missing commit per
// client.FetchWindow, within what is left of the hook's time budget.
func (r *hookRun) fetcher() fetcher {
	return func(branch, commit string) bool {
		if !r.sess.ShouldFetch(commit, r.env.Now()) {
			return false
		}
		r.save()
		return fetchBranch(r.repo, branch, hookFetchTimeout)
	}
}

// paths turns the tool call's paths into repo-relative ones, dropping files
// outside the clone, inside .git, or ignored by git.
func (r *hookRun) paths() []string {
	var rel []string
	for _, p := range r.in.Paths {
		if q, ok := r.repo.Rel(r.in.Cwd, p); ok && !slices.Contains(rel, q) {
			rel = append(rel, q)
		}
	}
	if len(rel) == 0 {
		return nil
	}
	ignored := r.repo.Ignored(rel)
	return slices.DeleteFunc(rel, func(p string) bool { return ignored[p] })
}

// call posts one hook event to the hub. A recent failure skips the network
// for a while (circuit breaker) so an offline hub costs one timeout, not one
// per edit. Once the hub answers again, files edited meanwhile are claimed.
func (r *hookRun) call(event string, req api.HookRequest, timeout time.Duration) (api.HookResponse, error) {
	var resp api.HookResponse
	now := r.env.Now()
	if r.sess.Breaking(now) {
		return resp, fmt.Errorf("%w (skipped for %s after a recent failure)", client.ErrUnreachable, client.BreakerWindow)
	}
	req.Session, req.Agent = r.session, r.agent
	heard := event != "stop" && event != "session-end" // agents ignore what these two hooks print
	err := r.client(timeout).Do(r.ctx, http.MethodPost, "/v1/hook/"+event, req, &resp)
	switch {
	case client.IsUnreachable(err):
		r.sess.HubDownAt = now
		r.save()
		return resp, err
	case client.IsSessionGone(err):
		// Every later hook skips an ended session silently, so only one whose
		// output reaches the agent may record it.
		if heard {
			r.sess.Ended = true
			r.save()
		}
		return resp, err
	case err != nil:
		return resp, err
	}
	if !r.sess.HubDownAt.IsZero() {
		r.sess.HubDownAt = time.Time{}
		r.save()
	}
	if heard {
		r.replayOffline()
	}
	return resp, nil
}

func (r *hookRun) rememberOffline(paths []string) {
	if err := r.sess.AddOffline(paths...); err != nil {
		warnf(r.env, "mora: couldn't note the edited files for later: %v\n", err)
	}
}

// replayOffline claims files edited while the hub was unreachable, one batch
// per hook. It reports them for the developer, as joining does: any of their
// agents may have made the edits, and the first one to work on such a file
// takes the lease over. A batch that fails stays noted for the next hook.
func (r *hookRun) replayOffline() {
	batch, err := r.sess.Offline(maxHookPaths)
	if err == nil && len(batch.Paths) == 0 {
		return
	}
	var back api.HookResponse
	if err == nil {
		err = r.sess.Client(replayTimeout).Do(r.ctx, http.MethodPost, "/v1/hook/post-edit",
			api.HookRequest{Agent: r.agent, Branch: r.repo.Branch(), Paths: batch.Paths}, &back)
	}
	if err == nil {
		err = r.sess.DropOffline(batch)
	}
	if err != nil {
		warnf(r.env, "mora: couldn't report the files edited while the hub was unreachable: %v\n", err)
	}
	if back.Context != "" {
		r.replayed = "mora: the hub is reachable again. About the files edited in this clone while it wasn't:\n\n" + back.Context
	}
}

func (r *hookRun) save() {
	if err := r.sess.Update(); err != nil {
		warnf(r.env, "mora: couldn't update %s: %v\n", r.sess.Path(), err)
	}
}

// failure explains to the agent why coordination didn't happen; the edit
// goes ahead regardless.
func (r *hookRun) failure(err error) string {
	switch {
	case err == nil:
		return ""
	case client.IsUnreachable(err):
		return "mora: the coordination hub is unreachable, so this edit is not coordinated with teammates. It will be claimed when the hub is back."
	case client.IsSessionGone(err):
		return "mora: this clone's session has ended, so edits are no longer coordinated. Ask the user to run mora join with a new invite link."
	default:
		return "mora: the hub couldn't check this edit (" + err.Error() + "), so it is not coordinated."
	}
}

const (
	subagentEditReason = "mora: this edit comes from a subagent, and in a mora session only the main conversation changes files " +
		"(one session works on one task). Don't retry and don't make the change through the shell. " +
		"Finish by reporting the change you intended: which file, and what to change. The main conversation will make it."
	subagentShellAdvice = "In a mora session only the main conversation changes files. " +
		"Don't change more files; say in your report which files this command changed, so the main conversation can review them."
)

// Shell commands (formatters, codegen, sed -i) edit files without an edit
// tool. A snapshot of modified files before the command, diffed after it,
// shows what the command touched.

// fileState is what a snapshot keeps of a modified file, to tell whether the
// command changed it again. Content decides where it was read: git stash and
// formatters rewrite files without changing them, which moves only the time.
type fileState struct {
	Size  int64  `json:"size"` // -1 for a deleted file
	MTime int64  `json:"mtime"`
	Sum   string `json:"sum,omitempty"` // "" when the file wasn't read
}

// stateOf reads the file's state, with its content when it is at most
// maxRead bytes.
func (r *hookRun) stateOf(path string, maxRead int64) fileState {
	full := filepath.Join(r.repo.Root, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if err != nil {
		return fileState{Size: -1}
	}
	st := fileState{Size: info.Size(), MTime: info.ModTime().UnixNano()}
	if info.Mode().IsRegular() && st.Size <= maxRead {
		if data, err := os.ReadFile(full); err == nil {
			sum := sha256.Sum256(data)
			st.Sum = hex.EncodeToString(sum[:])
		}
	}
	return st
}

func (r *hookRun) changedSince(before fileState, path string) bool {
	switch now := r.stateOf(path, -1); {
	case now.Size != before.Size:
		return true
	case now.MTime == before.MTime:
		return false
	case before.Sum == "":
		return true
	}
	return r.stateOf(path, before.Size).Sum != before.Sum
}

func (r *hookRun) snapshotPath() string {
	sum := sha256.Sum256([]byte(r.sess.RepoRoot + "|" + r.session + "|" + r.in.ToolUseID))
	return filepath.Join(r.env.Home, "shell", hex.EncodeToString(sum[:10])+".json")
}

func (r *hookRun) saveShellSnapshot() {
	dirty, err := r.repo.Dirty()
	if err != nil {
		return
	}
	dir := filepath.Join(r.env.Home, "shell")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	cleanOldSnapshots(dir)
	snapshot := make(map[string]fileState, len(dirty))
	budget := int64(maxHashedBytes)
	for _, p := range dirty {
		st := r.stateOf(p, budget)
		if st.Sum != "" {
			budget -= st.Size
		}
		snapshot[p] = st
	}
	data, _ := json.Marshal(snapshot)
	_ = os.WriteFile(r.snapshotPath(), data, 0o600) // without a snapshot, the after-hook just skips
}

func (r *hookRun) postShell() adapters.Output {
	path := r.snapshotPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return adapters.Output{}
	}
	os.Remove(path)
	var before map[string]fileState
	if json.Unmarshal(data, &before) != nil {
		return adapters.Output{}
	}
	after, err := r.repo.Dirty()
	if err != nil {
		return adapters.Output{}
	}
	var changed []string
	for _, p := range after {
		if was, ok := before[p]; !ok || r.changedSince(was, p) {
			changed = append(changed, p)
		}
	}
	if len(changed) == 0 {
		return adapters.Output{}
	}
	changed = capPaths(changed)
	resp, err := r.call("shell-diff", api.HookRequest{Branch: r.repo.Branch(), Paths: changed}, hookTimeout)
	if client.IsUnreachable(err) {
		r.rememberOffline(changed)
	}
	warning := ""
	if r.in.Subagent {
		warning = "mora: this shell command changed " + strings.Join(changed, ", ") + " from inside a subagent. " + subagentShellAdvice
	}
	return adapters.Output{Context: joinLines(warning, resp.Context, r.failure(err))}
}

func cleanOldSnapshots(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// safeSessionID keeps agent session ids the hub accepts and hashes others.
func safeSessionID(id string) string {
	ok := id != "" && len(id) <= 128 && !strings.ContainsFunc(id, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._:-", r))
	})
	if ok {
		return id
	}
	if id == "" {
		id = "unknown"
	}
	sum := sha256.Sum256([]byte(id))
	return "h-" + hex.EncodeToString(sum[:8])
}

func capPaths(paths []string) []string { return paths[:min(len(paths), maxHookPaths)] }

func joinLines(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}
