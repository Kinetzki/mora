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
	"slices"
	"strings"
	"time"

	"vibe-team/internal/adapters"
	"vibe-team/internal/api"
	"vibe-team/internal/client"
	"vibe-team/internal/gitx"
)

const (
	hookTimeout       = 2 * time.Second // below the 5 s timeout vibe writes into agent hook configs
	hookFetchTimeout  = 2 * time.Second // after the hub call, still inside those 5 s
	sessionEndTimeout = time.Second     // Codex gives SessionEnd hooks 1-3 s
	maxHookPaths      = 200
)

// runHook serves `vibe hook <agent> <event>`, called by coding agents. It
// must never break the agent: every failure allows the edit (fail open) and,
// where the agent can show it, says why. It exits 0 within milliseconds when
// the clone isn't in a session, because committed hook configs run everywhere.
func runHook(ctx context.Context, env *Env, args []string) int {
	if len(args) != 2 {
		warnf(env, "usage: vibe hook <claude|codex|cursor> <event>\n")
		return ExitOK
	}
	adapter, err := adapters.Get(args[0])
	if err != nil {
		warnf(env, "vibe hook: %v\n", err)
		return ExitOK
	}
	event, err := adapters.ParseEvent(args[1])
	if err != nil {
		warnf(env, "vibe hook: %v\n", err)
		return ExitOK
	}
	payload, _ := io.ReadAll(io.LimitReader(env.Stdin, 4<<20))
	payload = bytes.TrimPrefix(payload, []byte("\xef\xbb\xbf")) // Windows PowerShell 5.1 pipes add a BOM
	in, err := adapter.Parse(event, payload)
	if err != nil {
		warnf(env, "vibe hook: %v\n", err)
		return ExitOK
	}
	if in.Cwd == "" {
		in.Cwd, _ = env.Getwd()
	}
	sess, err := client.Find(env.Home, in.Cwd)
	if err != nil || sess.Ended {
		return ExitOK
	}
	run := &hookRun{ctx: ctx, env: env, agent: adapter.Name(), instance: env.agentID(), sess: sess, repo: &gitx.Repo{Root: sess.RepoRoot}, in: in, session: safeSessionID(in.Session)}
	out := run.handle(event)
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
		resp, err := r.call("session-start", api.HookRequest{Branch: r.repo.Branch(), Dirty: capPaths(dirty)}, hookTimeout)
		return adapters.Output{Context: joinLines(resp.Context, r.failure(err))}
	case adapters.Prompt:
		resp, err := r.call("prompt", api.HookRequest{Branch: r.repo.Branch()}, hookTimeout)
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
	case adapters.PostShell:
		return r.postShell()
	case adapters.Stop:
		dirty, _ := r.repo.Dirty()
		capped := capPaths(dirty)
		_, err := r.call("stop", api.HookRequest{Dirty: capped, Diffstat: r.repo.Numstat(capped), Complete: len(capped) == len(dirty)}, hookTimeout)
		if err != nil && !client.IsUnreachable(err) && !client.IsSessionGone(err) {
			warnf(r.env, "vibe: %v\n", err)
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
		text = joinLines(text, "vibe-team: before editing, note:\n- "+strings.Join(warnings, "\n- "))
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
// per edit. Recovering from a failure re-claims files edited meanwhile.
func (r *hookRun) call(event string, req api.HookRequest, timeout time.Duration) (api.HookResponse, error) {
	var resp api.HookResponse
	now := r.env.Now()
	if r.sess.Breaking(now) {
		return resp, fmt.Errorf("%w (skipped for %s after a recent failure)", client.ErrUnreachable, client.BreakerWindow)
	}
	req.Session, req.Agent = r.session, r.agent
	err := r.client(timeout).Do(r.ctx, http.MethodPost, "/v1/hook/"+event, req, &resp)
	switch {
	case client.IsUnreachable(err):
		r.sess.HubDownAt = now
		r.save()
		return resp, err
	case client.IsSessionGone(err):
		r.sess.Ended = true
		r.save()
		return resp, err
	case err != nil:
		return resp, err
	}
	if !r.sess.HubDownAt.IsZero() {
		r.sess.HubDownAt = time.Time{}
		if offline := r.sess.Offline; len(offline) > 0 {
			r.sess.Offline = nil
			var back api.HookResponse
			_ = r.client(timeout).Do(r.ctx, http.MethodPost, "/v1/hook/post-edit",
				api.HookRequest{Session: r.session, Agent: r.agent, Paths: capPaths(offline)}, &back) // best effort; conflicts surface in notices
		}
		r.save()
	}
	return resp, nil
}

func (r *hookRun) rememberOffline(paths []string) {
	r.sess.AddOffline(paths...)
	r.save()
}

func (r *hookRun) save() {
	if err := r.sess.Save(); err != nil {
		warnf(r.env, "vibe: couldn't update %s: %v\n", r.sess.Path(), err)
	}
}

// failure explains to the agent why coordination didn't happen; the edit
// goes ahead regardless.
func (r *hookRun) failure(err error) string {
	switch {
	case err == nil:
		return ""
	case client.IsUnreachable(err):
		return "vibe-team: the coordination hub is unreachable, so this edit is not coordinated with teammates. It will be claimed when the hub is back."
	case client.IsSessionGone(err):
		return "vibe-team: this clone's session has ended, so edits are no longer coordinated. Ask the user to run vibe join with a new invite link."
	default:
		return "vibe-team: the hub couldn't check this edit (" + err.Error() + "), so it is not coordinated."
	}
}

// Shell commands (formatters, codegen, sed -i) edit files without an edit
// tool. A snapshot of modified files before the command, diffed after it,
// shows what the command touched.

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
	data, _ := json.Marshal(dirty)
	_ = os.WriteFile(r.snapshotPath(), data, 0o600) // without a snapshot, the after-hook just skips
}

func (r *hookRun) postShell() adapters.Output {
	path := r.snapshotPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return adapters.Output{}
	}
	os.Remove(path)
	var before []string
	if json.Unmarshal(data, &before) != nil {
		return adapters.Output{}
	}
	after, err := r.repo.Dirty()
	if err != nil {
		return adapters.Output{}
	}
	var changed []string
	for _, p := range after {
		if !slices.Contains(before, p) {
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
	return adapters.Output{Context: joinLines(resp.Context, r.failure(err))}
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
