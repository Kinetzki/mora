package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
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
	replayTimeout     = time.Second     // the hub has just answered, so it won't take long
	elsewhereTime     = 2 * time.Second // for looking at other work trees at the end of a turn, whose hook has 10 s
	sessionEndTimeout = time.Second     // Codex gives SessionEnd hooks 1-3 s
	maxHookPaths      = 200
	keepSnapshots     = 24 * time.Hour // a command that runs longer goes unreported
)

var hookFetchTimeout = 2 * time.Second // after the hub call, still inside the agent's 5 s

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
	clone := &gitx.Repo{Root: sess.RepoRoot}
	at := placeOf(clone, in.Cwd)
	if event == adapters.Wake {
		if adapter.Name() != "claude" {
			return ExitOK
		}
		return runWake(ctx, env, at.repo.Root)
	}
	run := &hookRun{ctx: ctx, env: env, agent: adapter.Name(), instance: env.agentID(), sess: sess, clone: clone, at: at, in: in, session: safeSessionID(in.Session)}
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
	clone    *gitx.Repo
	at       place // where in the clone the agent works
	in       adapters.Input
	session  string
	ran      time.Duration // how long the shell command ran whose changes are reported; 0 for none
	wakes    bool          // this session is started again once files it is denied are free
	replayed string        // what the hub said about files edited while it was unreachable
}

func (r *hookRun) client(timeout time.Duration) *client.Client {
	c := r.sess.Client(timeout)
	c.Agent, c.Ran, c.Wakes = r.instance, r.ran, r.wakes
	return c
}

func (r *hookRun) handle(event adapters.Event) adapters.Output {
	switch event {
	case adapters.SessionStart:
		dirty, _ := r.at.repo.Dirty()
		resp, err := r.call(r.at, "session-start", api.HookRequest{Branch: r.at.repo.Branch(), Dirty: capPaths(dirty), Source: r.in.Source}, hookTimeout)
		return adapters.Output{Context: joinLines(resp.Context, r.failure(err))}
	case adapters.Prompt:
		resp, err := r.call(r.at, "prompt", api.HookRequest{Branch: r.at.repo.Branch(), Source: r.in.Source}, hookTimeout)
		return adapters.Output{Context: joinLines(resp.Context, r.failure(err))}
	case adapters.PreEdit:
		return r.preEdit()
	case adapters.PostEdit:
		var said []string
		for _, files := range r.edited() {
			resp, err := r.call(files.place, "post-edit", api.HookRequest{Branch: files.repo.Branch(), Paths: files.paths}, hookTimeout)
			if client.IsUnreachable(err) {
				r.rememberOffline(files)
			}
			said = append(said, resp.Context, r.failure(err))
		}
		return adapters.Output{Context: joinLines(said...)}
	case adapters.PreShell:
		r.saveShellSnapshot()
		return adapters.Output{}
	case adapters.PostShell, adapters.PostShellFailed:
		return r.postShell()
	case adapters.Stop:
		left, err := r.at.uncommitted()
		if err != nil {
			// An empty list would tell the hub every file was reverted, and it
			// would free the leases that protect uncommitted work.
			warnf(r.env, "mora: couldn't list modified files (%v), so this turn's snapshot was skipped\n", err)
			return adapters.Output{}
		}
		left.Source = r.in.Source
		resp, err := r.call(r.at, "stop", left, hookTimeout)
		if err != nil && !client.IsUnreachable(err) && !client.IsSessionGone(err) {
			warnf(r.env, "mora: %v\n", err)
		}
		r.lookElsewhere(resp.Trees)
		return adapters.Output{}
	case adapters.SessionEnd:
		_, _ = r.call(r.at, "session-end", api.HookRequest{}, sessionEndTimeout) // leases expire on their own if this is lost
		return adapters.Output{}
	}
	return adapters.Output{}
}

// lookElsewhere reports what is modified in the work trees this turn didn't end in,
// as far as files of the user's are held for changes there. Undoing the changes or
// removing the work tree ends them, and no session may be left there to say so. It
// speaks for the user: with a session, it would be at work again.
func (r *hookRun) lookElsewhere(trees []string) {
	until := time.Now().Add(elsewhereTime)
	for _, name := range trees {
		if name == r.at.name || time.Now().After(until) {
			continue
		}
		at, left, err := changesIn(r.clone, name)
		if err == nil {
			_, err = at.post(r.ctx, r.sess.Client(hookTimeout), "stop", left)
		}
		if err != nil {
			warnf(r.env, "mora: couldn't report what is modified in %s: %v\n", cmp.Or(name, r.clone.Root), err)
		}
	}
}

func (r *hookRun) preEdit() adapters.Output {
	edited := r.edited()
	if len(edited) == 0 {
		return adapters.Output{}
	}
	if r.in.Subagent {
		// A subagent shares its parent's process, so the hub can't tell its
		// work from the parent's: the session would be on two tasks at once.
		return adapters.Output{Deny: true, Reason: subagentEditReason}
	}
	r.wakes = r.agent == "claude" && r.env.startedAgain(r.clone, r.instance)
	var said []string
	for _, files := range edited {
		branch := files.repo.Branch()
		resp, err := r.call(files.place, "pre-edit", api.HookRequest{Branch: branch, Paths: files.paths}, hookTimeout)
		if err != nil {
			if client.IsUnreachable(err) {
				r.rememberOffline(files)
			}
			said = append(said, r.failure(err))
			continue
		}
		if resp.Deny {
			return adapters.Output{Deny: true, Reason: joinLines(append([]string{resp.Reason}, said...)...)}
		}
		warnings, settled := staleWarnings(files.repo, resp.Paths, branch, r.sess.IntegrationBranch, r.fetcher(files.repo))
		settle(r.ctx, r.sess, settled)
		said = append(said, resp.Context)
		if len(warnings) > 0 {
			said = append(said, "mora: before editing, note:\n- "+strings.Join(warnings, "\n- "))
		}
	}
	return adapters.Output{Context: joinLines(said...)}
}

// fetcher fetches a teammate's branch at most once per missing commit per
// client.FetchWindow, within what is left of the hook's time budget.
func (r *hookRun) fetcher(repo *gitx.Repo) fetcher {
	return func(branch, commit string) bool {
		if !r.sess.ShouldFetch(commit, r.env.Now()) {
			return false
		}
		r.save()
		return fetchBranch(repo, branch, hookFetchTimeout)
	}
}

// edited lists the files the tool call names, without those outside the clone,
// inside .git, or ignored by git. A work tree is often in an ignored folder, so
// each has its own say.
func (r *hookRun) edited() []filesAt {
	found := locate(r.clone, r.in.Cwd, r.in.Paths)
	for i, at := range found {
		ignored := at.repo.Ignored(at.paths)
		found[i].paths = slices.DeleteFunc(at.paths, func(p string) bool { return ignored[p] })
	}
	return slices.DeleteFunc(found, func(at filesAt) bool { return len(at.paths) == 0 })
}

// call posts one hook event about at to the hub. A recent failure skips the network
// for a while (circuit breaker) so an offline hub costs one timeout, not one
// per edit. Once the hub answers again, files edited meanwhile are claimed.
func (r *hookRun) call(at place, event string, req api.HookRequest, timeout time.Duration) (api.HookResponse, error) {
	now := r.env.Now()
	if r.sess.Breaking(now) {
		return api.HookResponse{}, fmt.Errorf("%w (skipped for %s after a recent failure)", client.ErrUnreachable, client.BreakerWindow)
	}
	req.Session, req.Agent = r.session, r.agent
	heard := event != "stop" && event != "session-end" // agents ignore what these two hooks print
	resp, err := at.post(r.ctx, r.client(timeout), event, req)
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

func (r *hookRun) rememberOffline(files filesAt) {
	inClone := make([]string, len(files.paths))
	for i, p := range files.paths {
		inClone[i] = path.Join(files.name, p)
	}
	if err := r.sess.AddOffline(inClone...); err != nil {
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
	var said []string
	for _, files := range locate(r.clone, r.clone.Root, batch.Paths) {
		if err != nil {
			break
		}
		var back api.HookResponse
		back, err = files.post(r.ctx, r.sess.Client(replayTimeout), "post-edit", api.HookRequest{Agent: r.agent, Branch: files.repo.Branch(), Paths: files.paths})
		said = append(said, back.Context)
	}
	if err == nil {
		err = r.sess.DropOffline(batch)
	}
	if err != nil {
		warnf(r.env, "mora: couldn't report the files edited while the hub was unreachable: %v\n", err)
	}
	if text := joinLines(said...); text != "" {
		r.replayed = "mora: the hub is reachable again. About the files edited in this clone while it wasn't:\n\n" + text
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

// shellSnapshot is what was modified in a work tree before a shell command ran.
// Shell commands (formatters, codegen, sed -i) edit files without an edit tool, and
// comparing this with what is modified after one shows what it touched. The command
// can leave its shell in another directory, so the snapshot says where it was taken.
type shellSnapshot struct {
	Root  string               `json:"root"`
	Files map[string]fileState `json:"files"`
}

func (r *hookRun) snapshotPath() string {
	sum := sha256.Sum256([]byte(r.sess.RepoRoot + "|" + r.session + "|" + r.in.ToolUseID))
	return filepath.Join(r.env.Home, "shell", hex.EncodeToString(sum[:10])+".json")
}

func (r *hookRun) saveShellSnapshot() {
	dirty, err := r.at.repo.Dirty()
	if err != nil {
		return
	}
	dir := filepath.Join(r.env.Home, "shell")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	cleanOldSnapshots(dir)
	data, _ := json.Marshal(shellSnapshot{Root: r.at.repo.Root, Files: statesOf(r.at.repo.Root, dirty)})
	_ = os.WriteFile(r.snapshotPath(), data, 0o600) // without a snapshot, the after-hook just skips
}

func (r *hookRun) postShell() adapters.Output {
	path := r.snapshotPath()
	info, err := os.Stat(path)
	if err != nil {
		return adapters.Output{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return adapters.Output{}
	}
	os.Remove(path)
	r.ran = max(r.env.Now().Sub(info.ModTime()), time.Millisecond) // the snapshot was taken as the command started
	var before shellSnapshot
	if json.Unmarshal(data, &before) != nil {
		return adapters.Output{}
	}
	at := placeOf(r.clone, before.Root)
	if at.repo.Root != before.Root {
		return adapters.Output{} // the command removed that work tree
	}
	after, err := at.repo.Dirty()
	if err != nil {
		return adapters.Output{}
	}
	var changed []string
	for _, p := range after {
		if was, ok := before.Files[p]; !ok || was.changed(at.repo.Root, p) {
			changed = append(changed, p)
		}
	}
	if len(changed) == 0 {
		return adapters.Output{}
	}
	changed = capPaths(changed)
	resp, err := r.call(at, "shell-diff", api.HookRequest{Branch: at.repo.Branch(), Paths: changed}, hookTimeout)
	if client.IsUnreachable(err) {
		r.rememberOffline(filesAt{at, changed})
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
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > keepSnapshots {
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
