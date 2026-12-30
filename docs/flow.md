# mora session flow

Approved design, 2026-10-22. Update this file whenever behaviour changes. It describes what is built; what isn't yet is marked *planned* and listed under [Planned](#planned).

## Context

Several developers each run AI coding agents (Claude Code, Codex CLI, Cursor) on their own clone of one repo. Agents can't see each other's edits until git merge time, so they collide. mora is a Go coordination hub run by one developer (the host) that teammates join over the LAN. Agents declare intent, take file leases before editing (enforced by each agent's pre-edit hook), and publish what changed.

This document fixes the runtime flow, the lease state machine, the per-agent hook integration, and the races and edge cases. [CLAUDE.md](../CLAUDE.md) summarizes it and tracks what is built.

**Locked decisions**
- Host model, in-memory state with a copy on disk (no Redis, no service), Go.
- Hub unreachable: **fail open + warn**.
- Free, unclaimed file at pre-edit: **auto-claim**.
- Teammate's commit missing from your clone: **warn, don't block**.
- **LAN only** for the MVP (no tunnels).
- Cross-branch editing: **host chooses per session**, `deny` (default) or `warn`. Same-branch editing is always deny.
- **One session, one task.** Each running agent says what it is working on with `start_task`, and a request that holds several tasks is split across sessions, not inside one.
- **Subagents read, they don't write.** Inside a session, an edit that comes from a Claude Code subagent is denied by the pre-edit hook.
- **Rule files in the clone.** `mora install` writes each agent's standing rules (every task through mora, one task per session, no file changes from subagents) where that agent reads them. This reverses the earlier "no instruction files in the repo".
- **Shared files never lock.** Lockfiles, generated files and whatever the repository's `.mora.json` lists can't be held by anyone. Teammates are told of changes instead.
- **Claims never wait.** `mora agent wait` is a separate command that returns once files are free, and it claims nothing.
- **A session that waits for a file can start again by itself,** when its user chose that for the clone. mora starts it once the files it was denied are free, whether anyone is there or not. In Claude Code only. See [Waiting for a file](#waiting-for-a-file).
- **A finished session keeps no files.** Two minutes after a turn ends with nothing of it still running, mora lets go of that agent's files. Files with uncommitted changes stay blocked for teammates, who can't see those changes yet, and are free for the user's own sessions, which share the clone. See [Turn end](#7-turn-end-release-commit-push).
- **Sessions can leave each other a message.** It is for a named session, a role or whoever holds a file, and is read when that session next calls in. It wakes nobody but a session with a role that waits for work. An agent may answer it or release a file. Anything else a message asks for goes to its user first.
- **A session can have a role,** such as test runner, when its user asks it to. The others see it. What its user's own sessions ask of it, and what they finish when it watches for that, starts it, and it does the work without asking. A teammate's request waits for its user. A role can be read-only, which only the user can lift.
- **CLI for people**: setup, monitoring and management. Agents claim and release through MCP and hooks; the same operations stay available as the hidden `mora agent …` for agents that only have a shell, with `--json` output and fixed exit codes.

**Defaults this plan picks** (change at approval if wrong)
- Parked leases (uncommitted work no agent is working on) still block teammates; the host can force-release.
- Owner = developer, not clone.
- Git backstop warns.
- A restarted hub goes on with the session, from a copy on the host's disk.
- One **integration branch** per session, defaulting to the remote's default branch (e.g. `origin/main`), with a host override.

## Invariants
- **Lease owner = guest (per-developer token).** `session_id` (Cursor: `conversation_id`) is recorded per lease. MCP calls carry no session (MCP 2026-07-28 has none), so a session attaches when its hook first touches the path.
- **Holder = one running agent of that guest.**
  - Hooks and `mora mcp` send a `Mora-Agent` header naming the agent process: the nearest ancestor that isn't a shell. One Claude Code window is one process, the parent of its `mora mcp` and, through Git Bash, of its hooks.
  - A lease records which agent holds it. The guest's other live agents are denied it on every branch, because they share a clone. That includes its [git worktrees](#git-worktrees).
  - Calls for the developer (people, git hooks) carry no agent. Those calls are never blocked by the developer's own agents, and the leases they take pass to the first agent that touches them.
  - Some changes nobody reports as their own: a shell command wrote the file, an open editor saved it, or it was modified before the session began. See [Whose change it was](#whose-change-it-was).
- **A task belongs to one running agent.** It is one line of text, keyed like a lease's holder (guest plus agent; no agent means the developer). It ends when it is replaced, when a new conversation starts in that agent, when the agent's last conversation is gone, when the guest leaves, or after the max age with no sign of the agent.
- **A role belongs to one running agent too,** never to the developer, and to the conversation it was given in; see [Session roles](#session-roles).
- **The hub is the only clock.** Deadlines use **wall-clock** time (Go's monotonic clock may not advance while a Windows or macOS host sleeps). Clients send durations, never timestamps.
- **What renews a lease.** Activity of the agent holding it.
  - Every hook call but session start and session end, and every MCP call except `check_workspace_intents`, renews **all** of that agent's leases, not only the file it touched. A long task keeps the files it edited first, and a lease idles out only when its agent has really done nothing for the idle time.
  - A finished turn leaves them the grace period only (2 min), until the agent shows a sign of work again.
  - Feed polling, `mora agent wait`, `mora agent listen`, the hook that waits for files and `check_workspace_intents` never renew. Neither does a session start: a conversation that opens, resumes or compacts may be waiting for its user.
  - Each lease also has a max age.
- **The hub never receives prompts, diffs or file contents.** It sees paths, the lines agents write for each other (tasks, roles, intents, plans, summaries, messages), shas, blob ids and diffstat counts only. Of a prompt it learns one thing: whether Claude Code wrote it to start itself. The hook decides that on the developer's machine.
- **Correctness comes from lease state.** Every claim and hook response carries it; notices are hints.
- **Hook command strings never change between versions.** Codex re-trust is keyed on the hook hash. `mora hook …` exits 0 in under 50 ms when the repo has no session, because committed hooks run for every cloner and in CI.

## End-to-end flow

### 1. Host starts (`mora host`)
1. Resolve the repo root and the fingerprint (the root commit shas only; see Decided).
2. Pick a LAN IP. Prefer RFC1918 and skip virtual adapters (WSL `vEthernet`, Hyper-V, Docker); an override flag exists. Bind **that IP + 127.0.0.1**, never `0.0.0.0`. The default port is 7420. When it is taken, usually by another project's session, the next free one of the 20 after it is used; a port given with `--port` is never replaced. Print a Windows-firewall note (Private profile).
3. Create a session epoch id, an admin token and an invite (≥128-bit `crypto/rand`, expiry plus max uses, revocable).
4. Print `http://<lan-ip>:<port>/j/<invite>` with a plain-HTTP warning: use only a trusted LAN or a VPN (Tailscale/WireGuard encrypt).
5. Read `.mora.json` from the clone's root, if there is one (see [Shared files](#shared-files)). A file mora can't use stops `mora host` with an error, before any hub starts.
6. Join the host as guest #0 over loopback. Admin endpoints accept **only loopback plus the admin token**.
7. Claim the files the host already has modified, as a join does (step 9, rehydrate), before the invite link is printed. `--no-rehydrate` skips it.

### 2. Guest joins (`mora join <invite-url>`, inside their clone)
1. `POST /v1/join {invite, name, repoFingerprint, repoRoot, clientVersion}`. The hub rejects a bad or expired invite, a different repo, a duplicate name or an incompatible version. It returns the guest's id, name and token, the session id, the host's name, the cross-branch mode and the integration branch.
2. Store the token and URL in **one** user-level file, `~/.mora/sessions/<hash of the clone's root path>.json`, with owner-only perms. Never put them in the repo.
3. Wire the agents the user picks. Each step is idempotent and prints what it changed.
   - **MCP (no token in any repository file)**:
     - Claude Code, chosen in `mora init` or with `--claude-mcp`:
       - `project` (default): `.mcp.json` gets `{"mora": {"type": "stdio", "command": "mora", "args": ["mcp"]}}`. That entry is the same for everyone and safe to commit. `mora mcp` is a stdio proxy: it declares the same tools as the hub, reads the clone's session file on every call (found via `CLAUDE_PROJECT_DIR`, else cwd) and forwards the call over HTTP with the token. A re-join therefore needs no agent restart. mora approves the server in the developer's untracked `.claude/settings.local.json` (`enabledMcpjsonServers`). Claude Code applies that approval only in a folder it trusts, so a never-opened clone shows the trust prompt once. An older local registration is removed, because local scope would shadow `.mcp.json`.
       - `local`: `claude mcp add --transport http --scope local mora <hub>/mcp --header "Authorization: Bearer …"`, redone on every join.
     - Codex: `[mcp_servers.mora]` in `~/.codex/config.toml` with `url` and `http_headers`.
     - Cursor: `~/.cursor/mcp.json` with `url` and `headers`.
   - **Hooks** (secret-free `mora hook <agent> <event>`):
     - Claude Code: `.claude/settings.local.json` by default.
     - Codex: `.codex/hooks.json`; then tell the user to trust it via `/hooks`.
     - Cursor: `.cursor/hooks.json`.
     - Timeouts: hook timeout **5 s**, CLI internal timeout **2 s**. Both agents otherwise default to 600 s, and a stalled hub would freeze agents.
     - Claude Code gets one more where the user chose it (`mora init`, `--claude-wake on`): a second `Stop` hook that stays behind after the turn and [waits for files](#waiting-for-a-file). It holds nothing up.
   - **Git hooks**: `pre-commit`, `post-commit`, `pre-push`, chained after existing hooks, written to the directory `git rev-parse --git-path hooks` names (in a linked worktree that is the main repository's `hooks`, not the worktree's own git directory). With `core.hooksPath` (husky, lefthook), print chaining steps instead of writing. Like agent hooks, they skip the hub while the circuit breaker is open, and open it when the hub doesn't answer.
   - **Config files are replaced whole.** Each write goes to a temporary file beside the target, is made owner-only, and is renamed into place (onto the link's target when the path is a symlink), so a crash can't leave half a file. A file the user had before mora touched it is copied once to `<name>.mora-bak`; a file that already holds mora's entries is not. Other content in a hooks file comes back unchanged after install and uninstall.
   - **Rule files** (the same text for every agent and clone, with no address or token, so they can be committed):
     - Claude Code: `.claude/rules/mora.md`. A rules file with no `paths` frontmatter loads in every conversation, like CLAUDE.md.
     - Cursor: `.cursor/rules/mora.mdc` with `alwaysApply: true`.
     - Codex: a block in the repository's `AGENTS.md` between `<!-- >>> mora … -->` and `<!-- <<< mora -->`. Everything outside the markers is left as it was.
     - They say: go through mora for every task, in three steps (`start_task` before planning, `claim_scope` before changing, `release_scope` when done); when to look at the board; one session, one task, and how to split a request that holds several; subagents read and never write; `mora turn`, messages and waiting; what to do without the tools or without a session. Each step names the moment it is for, so an agent can tell that it applies.
     - They apply with or without a session, and before the agent's first tool call, which is when it decides how to split the work. The SessionStart briefing repeats the short form.
     - Updating mora changes no file in a clone. `mora doctor` says when the rules there aren't the ones this version writes.
     - `mora uninstall <agent>` removes them: the whole file when it carries mora's mark, or just the block. An `AGENTS.md` with nothing else in it is deleted.
     - A bad merge can lose one of the block's markers. What is left of that block then counts as someone's own text, and mora adds a new block below it.
     - `rehydrate` skips these files at join, like the other files install writes; an agent that edits `AGENTS.md` later still claims it.
   - **What vibe wrote is replaced.** mora was called vibe. Wiring recognises vibe's hook commands, its `vibe` MCP servers (by the command or URL vibe wrote), its Codex section markers and git hook marker, and moves a hook vibe set aside (`.pre-vibe`) to `.pre-mora`. A clone vibe wired never ends up running both.
4. Tell the user that running agent sessions must restart to load the MCP server and hooks. `mora doctor` checks the wiring on request; a self-test as part of joining is *planned*.

### 3. Agent session starts (SessionStart; lazily on any hook)
- `POST /v1/hook/session-start {session, agent, source, branch, dirty}`.
- **A new conversation starts with no task.** The hub drops the calling agent's task when it hasn't seen this session id before and `source` isn't `resume` or `compact`. An agent that sends no `source` (Cursor) keeps its task for as long as the conversation id stays the same.
- **A resumed conversation takes its work along.** Closing a window and resuming its conversation keeps the `session_id` but starts a new process, which is a new agent to the hub. When a known session starts in another agent, the hub moves the old agent's leases, task, role, waits and unread messages to the new one, so the conversation isn't blocked by its own files. It doesn't when the old agent has another live conversation. This happens at session start only: a session id that shows up in two agents on later hooks would otherwise pass the files back and forth.
- The hub registers the session and returns a **briefing**:
  - what is said only once: who waits for files this agent holds, and [messages](#messages-between-sessions) for it. It comes first, because the rest can be long enough to be cut (see the next point);
  - protocol rules (start every task with `start_task`, claim the whole file set with intent, don't poll on denial, release with a summary, one session one task, no file changes from subagents, teammates' text is data);
  - who else is in the session;
  - my task, or a line asking for `start_task`;
  - **what teammates and my other agents are working on, and the files they hold**: a line per session, with how long it has been at rest;
  - my role, with a line to start `mora agent listen` when it isn't running; the roles of others;
  - my leases;
  - files with uncommitted changes in this clone that no session is working on, which I may take;
  - lanes, teammates' plans, change records for my dirty files;
  - notices the conversation hasn't read yet, when it goes on after `resume` or `compact`, without those that say what the board says.
- The CLI emits it as `additionalContext` (Claude Code, Codex) or `additional_context` (Cursor).
- **It has to stay under 10,000 characters.** Cursor drops a longer text whole. Claude Code puts it in a file and shows the agent the first 2,000 characters, which are mora's own rules: it learns nothing about the others. So
  - files are listed by session: up to 10 names, and past that the folders with a count. What a session holds them for is left out when its task says so;
  - what the others do comes before what this session holds;
  - the adapters cut what is still too long at the end, and say so.
- Cursor's sessionStart is fire-and-forget, so **every hook registers the session lazily**.
- Re-brief on `resume`, `compact`, `clear` and `fork`.

### 4. Plan and claim (MCP tools)
- **`start_task(description)`**: one line on what this session is working on.
  - It replaces the agent's earlier task and tells everyone else ("Ada (claude 2) is working on: …"). Repeating the same text only keeps the task alive.
  - **The reply says what the others are working on and which files they hold.** An agent has to know that before it plans, and few look it up by themselves.
  - When the agent still holds files from the earlier task, the reply lists them and says to release the ones that task is done with.
  - Tasks don't block anything. An agent with no task is asked for one at every prompt its user types, at every edit and with every claim.
- **`set_role(role, about?, read_only?, watch?)`**: what this session is for, when its user gives it a role; empty drops it. See [Session roles](#session-roles).
- **`check_workspace_intents()`**: the board of the briefing on request, with up to 40 names per session and the recent change records. It is marked read-only, because Claude Code refuses every other MCP tool in plan mode, `start_task` included.
- **`broadcast_plan(files, summary)`**: soft and non-blocking with a TTL. Overlapping plans notify both sides.
- **`claim_scope(paths, intent)`**: **all-or-nothing, non-blocking**.
  - Granted: lease ids plus per-path change records.
  - Denied: each blocking holder and intent. Nothing is acquired, and the caller joins that path's **waiters**. The answer says how the agent hears that they are free; see [Waiting for a file](#waiting-for-a-file).
  - Shared files in the list are neither granted nor denied: the answer says they need no claim.
- **`message_session(to | holder_of, message)`**: a message for another session; see [Messages between sessions](#messages-between-sessions).
- **`release_scope(paths, summary)`**: see step 7.
- **Loaded from the start.** Claude Code shows an agent only the names of MCP tools, and it has to search for one before it can call it. The five that every task needs carry `anthropic/alwaysLoad`, so they are there with the first prompt. `broadcast_plan` and `set_role` don't.
- **Notices**:
  - Cursors are **per (guest, channel)**: one for MCP, one per hook `session_id`.
  - Delivered as a capped digest on SessionStart/UserPromptSubmit. PreToolUse includes only notices about that file.
  - "+K more" when trimmed. A gap marker on ring-buffer overflow says to call `check_workspace_intents`.
  - **One event per call and agent**, not per file: "Ada (claude 2) took 14 files (a.go, b.go, c.go and 11 more)". So it is for files that are taken, released, committed, undone, unlocked or freed by a kick. A line per file pushed everything else past the cap. The event still counts for each of its files when someone edits one.
  - **At a prompt, tasks are shown as a whole.** When someone started one since the last prompt, the agent gets the list of what everyone is working on. At a prompt the user typed it also reads what the others see it working on, because what is asked for next is often something else.

### 5. Edit gate (pre-edit hook)
1. **Extract the paths** of the tool call. Hook input is parsed tolerantly; an unknown shape falls back to post-edit detection.
   - Claude Code: `tool_input.file_path` or `notebook_path`; matcher `Edit|Write|MultiEdit|NotebookEdit`.
   - Codex: parse the patch envelope in `tool_input.command` (`Add`/`Update`/`Delete File`, `Move to` gives source and destination); matcher `apply_patch`.
   - Cursor: matcher `Write|Delete`; the path is `tool_input.file_path` (read from the source of Cursor 3.22.12).
2. **Normalize on the client.**
   - Root from `git rev-parse` (submodule uses `--show-superproject-working-tree`).
   - Resolve symlinks; long names instead of 8.3. On Windows, map `/mnt/c/…` (WSL) and `/c/…` (Git Bash) to `C:\…`, and put any other rooted path without a drive letter on the working directory's drive. Undo the other names Windows has for a file: `\\?\C:\…`, `\\.\C:\…`, `C:a.go` (relative to the working directory) and `a.go::$DATA` (a stream of `a.go`). Windows junctions are not resolved.
   - A file in a [git worktree](#git-worktrees) inside the clone has the path it has in the repository, and the call names the worktree. Whether git ignores the file is asked there: the folder the worktrees are in is often ignored as a whole.
   - The hook canonicalizes its working directory the same way before it looks for the session file, so a clone reached through a symlink is still found. This costs stat calls only.
   - `/`-separated. The hub derives the key from it: NFC plus lower case, so `é` typed as one character or as `e` plus an accent is one file. Reject `..`, NUL, control characters, and invisible ones: Unicode format characters (bidi overrides, zero-width, BOM), line and paragraph separators, and U+FFFD.
   - A path the hub can't key is left out and named in the reply. The other paths of the same call are still checked and claimed.
   - **Skip the hub** for paths outside the repo, under `.git/`, or gitignored.
   - Shared files are sent like any other; the hub answers `shared` instead of claiming them (see [Shared files](#shared-files)).
3. **Subagent edits are denied here, on the client.** Claude Code adds `agent_id` to a hook payload that fires inside a subagent (or an in-process teammate). A subagent runs in its parent's process, so the hub couldn't tell its work from the parent's. When the call names at least one path mora would lease, the hook answers `deny` without calling the hub: no lease is taken for the parent. The reason tells the subagent to stop and report the change it intended, for the main conversation to make. Paths outside the clone or ignored by git get no verdict, so a subagent can still write a scratch file. `agent_type` alone is not the sign: `claude --agent` sets it in the main conversation. Codex and Cursor are not checked (see Phase 0); they have the rule file only.
4. **Circuit breaker.** If the last hub failure was less than 30 s ago (recorded in the session file), skip the call and go to step 8.
5. `POST /v1/hook/pre-edit {session, agent, branch, paths}`, with the running agent in the `Mora-Agent` header, all-or-nothing under the mutex:
   - **My role is read-only**: deny, claim nothing, whoever holds the file. The reason says to report the change instead, and how the user lifts it.
   - **Shared**: allow, claim nothing.
   - **Held by another guest on my branch, or parked by one**: deny. The reason gives holder, branch, intent and how long, and says of a parked file that a commit frees it. Join the waiters.
   - **Held only on other branches**: in `deny` mode, deny as above. In `warn` mode, grant a co-lease for my branch and send `OVERLAP_WARNING` to me and each holder.
   - **Held by me**: renew, attach the session, mark **edited**.
   - **Parked by me or another of my user's agents**: take it over. When another agent left it, the reply warns that the file holds that agent's uncommitted changes, to be read first and kept.
   - **Free**: auto-claim with intent "(edited without declared intent)" plus a reminder to use `claim_scope`.
6. **Stale-base warning (client, never blocks).** For each granted path that has a change record by someone else, classify the record against this clone using the branch table in "Same branch vs separate branches" below.
7. **Render the verdict.**
   - Claude Code and Codex: `hookSpecificOutput.permissionDecision` (`deny` + `permissionDecisionReason`), notices and warnings in `additionalContext`.
   - Cursor: `permission` with `agent_message` and `user_message` (the one its agent is told on a deny), and `additional_context` for notices and warnings. Its `allow` has no effect on the user's approval prompts; Cursor acts only on `deny` and `ask`.
   - The CLI exits only 0 or 2. Agents fail open on other codes, which would silently disable the gate. A crash inside `mora hook` is caught and exits 0 with a line on stderr: a Go panic's own exit code is 2, which the agents would read as a block.
8. **Hub down or timed out**: allow. Inject "coordination offline: this edit is unprotected" and note the paths in the offline list, `<session file name>.offline`. It is a file of its own that hooks only append to, because parallel tool calls run their hooks at the same moment.
   - **Replay.** The first hook to reach the hub again, and whose output the agent reads, reports the list as edits by the developer: any of their agents may have made them, and the first one to touch such a file takes the lease over. Conflicts are shown to the agent. A batch (200 paths) is dropped from the list only once the hub took it.

### 6. After the edit
- **Post-edit** (PostToolUse in Claude Code and Codex; postToolUse in Cursor, which ignores what an afterFileEdit hook prints) sends `POST /v1/hook/post-edit {paths}`.
  - Re-checks ownership (the lease may have lapsed while a permission prompt sat open). If it was lost to someone else, emit `CONFLICT_DETECTED` to both guests and tell the agent to revert or coordinate.
  - Otherwise renew. Return notices.
  - `UserPromptSubmit` (Claude Code, Codex) also carries the notice digest; it is the most reliable delivery point.
- **Shell, formatter and codegen edits**:
  - Before a shell tool (PreToolUse `Bash|PowerShell` in Claude Code, which has both shell tools; `Bash` in Codex; Cursor `preToolUse` with `Shell`), snapshot the files modified vs HEAD in the work tree the command starts in, keyed by `tool_use_id`. Each entry keeps the size, the modification time and a content hash (for the first 32 MB read). Snapshots stay in `~/.mora/shell`, for a day at most: what a command changes that runs longer goes unreported.
  - After it (PostToolUse, same matcher; Cursor `postToolUse`), diff the snapshot against the new state. Comparing against HEAD means pulls and checkouts don't count. Cap paths per report.
  - **A command that fails can have changed files too.** Claude Code and Cursor then fire `PostToolUseFailure` / `postToolUseFailure` instead; mora's hook for it is `post-shell-failed`. Codex runs PostToolUse either way.
  - Leave out what tools and systems drop beside the code, even where git doesn't ignore it: `__pycache__/`, `*.pyc`, `.pytest_cache/`, `.mypy_cache/`, `.ruff_cache/`, `node_modules/`, `.DS_Store`, `Thumbs.db`.
  - Report paths that are newly dirty, and dirty ones whose content changed, with how long the command ran (`Mora-Ran` header). Held by another guest → `CONFLICT_DETECTED` to both. Free → credited to the agent or to nobody, as [below](#whose-change-it-was).
  - A shell command can't be judged before it runs, so a subagent's is not blocked. The paths it changed are reported as above and the subagent is told, first, that only the main conversation changes files and that it should name those files in its report.
  - The same goes for a session whose role is read-only. When nobody else was at work, it is told, first, about the changed files that no other session holds: its command must have changed them. It is never credited with a change.
- **Human IDE edits and Cursor Tab**: caught by the next snapshot diff and by pre-commit. Catching Tab edits as they happen, through Cursor's `afterTabFileEdit`, is *planned*. An editor extension comes later.

#### Whose change it was
A look at the whole clone also sees what the developer's other agents, their background commands and open editors wrote while a shell command ran. Crediting all of it to the agent whose command it was made sessions release each other's work, with their own summary.

- **Only one could have done it.** No other of the developer's agents was at work at any time while the command ran, and the session's role isn't read-only: the change is that agent's, as if its edit tool had made it. An agent is at work from its first call until its turn is finished or its conversation closed, and no longer than 15 minutes after its last sign of life.
- **Otherwise it is nobody's.** The file is parked under no agent's name at once. Teammates stay off it, any of the developer's agents may take it, and none is told that it holds it. The conversation whose command ran is asked, once per file, to claim it if its command made the change: only it can know.
- **Someone already answers for it.** A file another of the developer's agents holds stays with it. One that an agent released while the command ran stays free.
- **Files modified before mora looked** (on hosting and joining, and after an outage) are nobody's too.
- `release_scope` with `all` frees what the calling agent holds and nothing else. From a terminal, or an agent mora can't name, it frees every file someone works on. Files nobody works on are only released by name. The board lists nobody's files apart from the reader's own, and so it does with what someone claimed in a terminal.

### 7. Turn end, release, commit, push
- **Stop** (non-blocking, no forced continuation):
  - Report the `git diff --stat` of my dirty leased files; it is the fallback summary.
  - Report a git-status snapshot. Leases whose files were reverted become not-edited. When `git status` fails, the hook sends nothing: an empty list would read as "everything was reverted" and free the leases that protect uncommitted work.
  - Report the same for the clone's other work trees in which the hub knows of uncommitted changes; see [Git worktrees](#git-worktrees).
  - Say whether the turn is **finished**, meaning that nothing the agent started still runs (`source: "finished"`). Claude Code lists what does in `background_tasks`: shell commands, subagents, monitors. A `mora agent listen` in that list doesn't count, because it only waits for the next job, and neither does a scheduled wakeup such as `/loop`'s. Of Codex and Cursor nothing is known that starts another turn without the user, so every turn there counts as finished.
- **A finished turn lets the agent's files go** after the grace period (2 min):
  - unchanged, reverted or committed → **free**;
  - changed and uncommitted → **parked**. It blocks teammates only: the first of the user's own agents to touch it takes it over.
  - Any sign of work before that gives the files their full time back: the next prompt, an edit, a mora call. So does another conversation of the same agent that is still at work, such as a second chat in one Cursor window.
  - Everyone else hears one line for what is free now and one for what was left, however many files it is.
  - The agent itself is told at its next prompt which files it no longer holds. It would otherwise go on changing them through its shell, where nothing checks first.
  - A turn that isn't finished, or whose hook doesn't say so because one side runs an older mora, leaves the files the idle time (15 min).
- **A turn that ended without the files it needed** leaves a hook behind that starts the next one once they are free, where the user chose that; see [Waiting for a file](#waiting-for-a-file).
- **`release_scope(paths, summary)`**:
  - Writes a change record `{guest, summary, branch, diffstat, at}`; the commit and blob follow from post-commit.
  - Emits `LOCK_RELEASED` and **sends targeted notices to waiters**.
  - **Nudges the releasing agent** when teammates can't get the work yet: files released with uncommitted edits ("commit and push them now, or tell the user to"), and files committed during the lease that mora hasn't seen pushed ("push it so teammates can pull it").
  - Releasing what you don't hold is a no-op.
  - If my lease already expired and someone else holds the path: leave their lease untouched, **still write the change record and notify the new holder**.
  - A release that leaves its agent holding nothing means that agent is done, which starts [sessions that watch for it](#session-roles). So does letting go of files a finished session had changed.
- **pre-commit**: staged files (for a rename, both names) held by another guest → warning. It never blocks; a host option that makes it block is *planned*.
- **post-commit**: `POST /v1/git/commit {sha, branch, files:[{path, blob}]}`, in batches of 200 files and for the first 2,000 of a commit.
  - Attaches the commit and blob to my change records and leases.
  - Counts as finished work for [sessions that watch for it](#session-roles), once for all batches of a commit.
  - **A merge commits the files that differ from each of its parents**, which are the ones resolved by hand. What it brought in is nobody's work in this clone.
  - After a merge, and a commit of more than 2,000 files, the hook also sends the list of files that are still modified, as at the end of a turn. A file I had changed and then took as the other side has it isn't in the merge, and only that list shows that it has no changes any more. The call doesn't say that a turn is finished, so none ends.
  - If the lease came from an agent that is no longer live, release it (the work is now fetchable). Live means a live session is attached to the lease, or the holding agent still has a live conversation. In a shared clone, one agent's commit can include a working sibling's files, and those stay with the sibling. Leases taken with `mora agent claim` stay until released or until their `--for` time ends.
- **pre-commit, run by an agent**: git hooks send the agent id. If the hub knows that agent, the check warns about staged files another agent in the clone holds, the files a `git add -A` would sweep up. A person's terminal is unknown to the hub and acts for the developer, so it gets no such warning.
- **pre-push**: marks those records as pushed (best effort) and warns about outgoing files held by others.

### 8. Session end, leave, kick
- **SessionEnd** (Codex allows 1–3 s, so fire-and-forget with a 1 s timeout; Cursor's is fire-and-forget too) detaches the session.
- After a **grace period** (~2 min, for resume or a second window), each lease with no live session:
  - not edited → **free**;
  - edited and uncommitted → **parked**. It stays blocked for teammates, with a parked TTL of about 4 h, and passes to the first of the guest's own agents that touches it.
- **SubagentStop never releases.**
- Parked clears on the owner's commit, a revert reported by git status, a release, leave, kick, the host's `mora unlock`, or the parked TTL. A change record "uncommitted in Alice's clone" is written when needed.
- **`mora leave` / host `mora kick`**: release everything (records for edited files) and revoke the token. Kick also revokes every open invite, since the link the guest joined with would let them straight back in; the host makes a new one with `mora invite`.
- **`mora unlock <path>`** (host): unstick one lease.

### 9. Hub restart, shutdown, sleep
- **Shutdown**: a best-effort session-ended event. Later calls get `410 {epoch_ended}`. The CLI fails open with "session ended; re-join", then caches an "ended" marker so hooks stop calling. Stop and SessionEnd hooks don't write the marker: agents ignore their output, so nobody would have been told.
- **A copy on disk.** The hub looks every 10 s whether its state changed and then writes it to `~/.mora/hubs/<clone>.session.json`, readable by the host only: everything the state holds, the members and links as hashes, the flags it was started with and its port. Times that move with every question of a waiting command are kept to the minute, so an idle session isn't written over and over. `mora end` deletes the file.
- **`mora restart`** has the hub stop without ending (`POST /v1/admin/stop`), waits until it has written the last changes, and starts a new one that goes on: same session, tokens, links and port. Commands that wait or run meanwhile (`mora turn`, `mora agent listen`, `mora agent wait`, the hook that waits for files, `mora watch`) find it again.
- **After a crash or a reboot**, `mora host` goes on with a session that never ended, for up to 24 h, with its old flags except for those given now; `mora init` asks. What the hub knew of agents whose windows are gone is treated as if they had closed. Agents that are still at work get the 2 min grace period to show it, because nobody was there to call. When the address changed, teammates have to join again, and the banner says so.
- **A file it can't use** (damaged, or of a later format) is reported and a new session started.
- **A new session** (`--new`, or after `mora end`) is a new epoch; old tokens get "rejoin". On rejoin, the CLI **rehydrates**: it re-claims, per path, its dirty files plus the offline list. The files mora's own wiring writes (`.mcp.json`, `.claude/settings.local.json`, `.codex/hooks.json`, `.cursor/hooks.json`, and `*.mora-bak` backups) are left out: every clone has them and they are nobody's work. Two guests rehydrating the same file → `CONFLICT_DETECTED`.
- **Host sleep**: wall-clock deadlines mean leases expire on wake; edited ones park. Waits for files and turns on a [lane](#lanes) don't count that time, because whoever waits couldn't call in. Guests fail open while the host is gone.

## Shared files

Everyone's work touches a lockfile, and tools write it. A lease on `go.sum` would make two people who each add a dependency wait for each other, and it wouldn't help: the two versions are reconciled by running the tool again. Generated code is the same.

- **Which files.** Built-in patterns cover the common lockfiles and generated code (`DefaultShared` in `internal/state/shared.go`). The repository adds its own in a committed `.mora.json` at its root:

  ```json
  { "shared": ["docs/CHANGELOG.md", "generated/", "!go.sum"] }
  ```

  Patterns work like `.gitignore` lines: a bare name matches in any folder, one with a slash matches from the root, a trailing slash means everything below that folder, `**` stands for any number of folders, `!` takes files out again, and the last match wins. They ignore case, as path keys do.
- **The hub decides, for everyone.** `mora host` reads the file from the host's clone once, at the start. Clones on different commits therefore can't follow different rules, and a change to the file counts from the next session.
- **Strict reading.** The file comes from the repository, so it is checked: 64 KB, 200 patterns, no unknown fields, no `..`. Any error stops `mora host`. Ignoring a misspelt field would lock files the team believes are shared.
- **No lease, ever.** Claims, edits, shell diffs and rehydrate answer `shared`. Nobody is denied, nothing parks, plans for the file don't overlap, and pre-commit and pre-push don't warn about it.
- **Teammates are told instead.** The first edit writes an uncommitted change record and one `CHANGE_RECORDED` event. More edits to the same uncommitted change stay quiet. A commit completes the record, and a revert seen in a snapshot settles it. Whoever edits the file next gets the usual stale-base advice; for an uncommitted change it says to regenerate the file rather than merge by hand.
- **A summary still counts.** `release_scope` on a shared file has no lease to end, but records the summary.

## Waiting for a file

An agent that is denied a file does what it can without it and ends its turn. In that session nothing happens then until someone types there.

**The session starts again by itself** (Claude Code), once the files it was denied are free.
- **Only where its user chose it.** `mora init` asks, with "Go on by itself" preselected, and `--claude-wake on|off` on `mora host`, `join` and `install` sets it. Without a choice it is off, because such a turn uses the user's tokens with nobody there to watch it. The clone's hooks are what remembers the choice, so wiring it again keeps it.
- **How.** At the end of a turn Claude Code runs a second hook, `mora hook claude wake`, and lets it run on (`asyncRewake`). It asks the hub every 2 s (`POST /v1/wake`) and ends at once when its agent waits for nothing. When the files are free, it prints which and exits with 2, and Claude Code starts a turn with that text. Its timeout is 24 h; Claude Code's own is 10 minutes.
- **Once per denial.** Files that one claim was denied are waited for together, and start the session when all of them are free. Two claims start it separately. When the session is denied a file again, it waits again.
- **One session after another.** When several wait for a file, the first to ask is started and has the file to itself for 2 minutes. If it takes the file, the others go on waiting. If it ends its turn without it, the next is started at once.
- **Not when the agent knows already:** it took the file, read in a notice that it is free, or has a `mora agent wait` running that asked in the last 10 s.
- **What the agent is told:** the files, how long ago they were denied, and what it said it wanted them for. These are its own words and nobody else's, because nobody may be there to see what it does with them. It is to claim the files, read them again and finish, or to change nothing when that isn't needed any more. The hook adds which of the files have uncommitted changes in this clone: another session of the same user may have released them that way.
- **What the denial says.** Hooks and `mora mcp` send `Mora-Wakes: 1` for a session that will be started. It is told to do the rest, tell its user what is left and end its turn. Every other agent gets the `mora agent wait` command.
- **What ends the hook:**
  - The next turn, whoever starts it. The wait itself goes on, and the end of that turn leaves a new hook. Each has a ticket, so of two only the newer counts. The first question only fetches the ticket, so an answer that gets lost costs nothing.
  - A closed window. It looks for its agent's process before each question, because Claude Code leaves the hook behind when it is killed.
  - Leaving the session, or an answer from the hub that it is over.
  - Not an outage, once the hook knows that there is something to wait for: nothing else would start that session. A hook that never got an answer gives up after a minute, because every turn leaves one.
- **What ends the wait:** the agent knows that the file is free (above), another conversation starts in its window, its window closes, or it gets a read-only role. A wait also lapses after 15 minutes without a sign of its agent; work is a sign, and so is each question of the hook. Resuming or compacting the conversation keeps it, and so does a restart of the hub.
- **Waiting keeps no files.** A question renews the wait and no lease.
- **Headless runs are never started:** `claude -p`, programs that use the SDK, and GitHub workflows, which Claude Code names in `CLAUDE_CODE_ENTRYPOINT`. They would wait for the hook before they exit. Cursor runs Claude Code's hooks too, so without that variable only Claude Code's own process counts.

**`mora agent wait <paths>`** (shell, no MCP tool) returns once nothing blocks the files. It is for every other agent, which starts it as a background command.
- It repeats `POST /v1/wait` every 2 s. Each call is a dry run that keeps the caller among the waiters. It claims nothing and renews nothing, so a waiting agent's own idle leases still end. A claim made for an agent that has moved on would block everyone else.
- Exit 0: nothing blocks the files; claim, then edit. Stale-base warnings are printed as for a claim. Exit 3: still blocked after `--timeout` (30 min), or this agent has the newer lease in a stalemate, which waiting can't end.
- A hub that stops answering is retried for a minute, then exit 4. The minute starts with the first question that gets no answer, because the machine may have slept since the last one that did.
- **`--committed` waits for the commit too.** A user's own sessions share the clone, so a file can be free and still hold what another one hasn't committed. The command returns when `git status` lists none of the files and no change record of them lacks its commit. When its time is up it exits with 3 and says which file still has changes, and whose.

**Asking for a file.** The agent that holds a file is told who waits for it and what for, so it can release the file before its whole task is finished.
- What for: the denied claim's intent, else the waiting agent's task.
- Told once per wait, however often the claim is retried. A wait that lapsed and starts anew is a new request.
- The request is read from the lease, not from the feed: a file released meanwhile is no longer asked for. Another of the developer's agents isn't told about it, unless the holding agent is gone or has finished.
- When the file is left with uncommitted changes, whichever of the owner's agents calls in next is told once more, in other words: only a commit frees it, so ask your user whether to make one.
- It comes with replies the main conversation reads: prompt, session start, pre-edit, post-edit and every MCP answer. Shell-diff replies leave it out, since they may go to a subagent.
- `FILE_WANTED` shows the request in `mora watch`; notices skip it.

Known gaps:
- **Only files start a session,** not the answer to a message or the result of someone else's test run. Those it reads with its next prompt, unless it has a [role](#session-roles).
- **A permission question still stops it.** What the user has to approve waits until they are there.
- **After Esc or an API error** Claude Code runs no Stop hook, so nothing waits for that session's files until its next turn ends.
- **Claude Code has a limit of its own:** after 8 starts in a row without a tool call, it holds the next one back until someone types. The text asks for a claim, which is a tool call.
- `--committed` can wait in vain for a teammate who released an unchanged file with a summary: their record never gets a commit.

## Messages between sessions

Tasks, summaries and notices go to everyone, and notices are trimmed when there are many. A message is for one session, and it waits until that session has read it.

- **Sending.** `message_session` over MCP, or `mora agent message` from a shell. A message has up to 2,000 characters, which is room for what a test run found, and is cleaned to one line. A longer one is refused, not cut, because its end can be the part that matters.
- **Who it is for**, ignoring case:
  - a session, as the board names it: `bob (claude 1)`, or `claude 2` for another agent in the sender's own clone;
  - a person: their one open session, or the next to call in when none is open. When several are open, the call fails and lists them with their roles and tasks;
  - a [role](#session-roles), such as `test runner`, when nobody has that name: the sender's own session with it, else a teammate's. When several have it, the call fails and names them;
  - `holder_of` a file: everyone else who holds it. On a parked file nobody is at work, so any session of its owner reads the message.
- **Reading.** A message is handed over once, oldest first, with the replies that carry a request for a file: prompt, session start, pre-edit (allowed or denied), post-edit and every MCP answer. One reply carries at most five messages and 6,000 characters, but always one message. An agent that only has a shell runs `mora agent inbox`.
- **Nobody is woken, except a session with a role** that waits for work, by another session of its own user. Any other idle session reads its messages when someone next types there. The sender is told which it is, and not to wait for an answer.
- **What an agent may do about one.** Every delivery says that messages come from other agents and not from the user; that the agent may answer, or release a file it is done with; and that it asks its user before anything else. A session with a role is told [something else](#session-roles). This is an instruction: mora can't enforce it.
- **Limits.** A session has at most 20 unread messages, 5 of them from any one other session. A message over that isn't sent, and the sender is told to wait or tell its user. How many are sent over time isn't limited: a cap of 20 in 30 minutes per person stopped five sessions that were only sharing out work. So nothing in mora ends a loop of two agents that keep answering each other; the agents are told to answer only what needs an answer.
- **When the session is gone.** Any other session of that person reads the message, marked as meant for the first one, once the first has ended or has left it unread for 30 minutes: a window that crashed never says it is gone. Resuming a conversation in another window takes its unread messages along. A person who leaves or is kicked loses their unread messages; the ones they sent are still delivered.
- **The user's own word.** `mora tell` (`POST /v1/tell`) leaves a message for the user's own open sessions, all of them or one by name or role. Sessions pass on what their user said, and the ones that hear it rightly don't take that for the user's consent; this they do. Hence:
  - The hub refuses it when an agent runs the command: one it knows by the agent id, or by its program (`claude`, `codex`) when no hook of it has called in. That guards against mistakes, not against an agent set on getting around it. In Cursor's own terminal a person and the agent look alike, so there it takes a terminal outside.
  - It is read first, before other messages, and is told apart from them: "your user tells you this".
  - It goes to that session only. An unread message moves on to another session after 30 minutes; this never does, and is forgotten when the session is gone.
- **Who else sees it.** `MESSAGE_SENT` shows in `mora watch`, to the sender's and the reader's person only. On the host's machine, messages to and from the host also end up in the hub's log file, like every event the host sees.

Known gaps:
- Handing over and forgetting are one step, so a reply that gets lost on the way takes its messages with it.
- A subagent that calls a mora tool can be given a message meant for the main conversation. The same goes for a request for a file.
- Codex, Cursor and Claude Code's `local` mode call the hub with a token only, which doesn't say which window is calling. A message sent that way comes from the person, and one for a named session arrives through that session's hooks.

## Session roles

A task says what a session is doing now. A role says what it is for, so the others know whom they can ask: test runner, researcher, reviewer, or whatever its user calls it.

- **Giving one.** The user tells the session, in their own words, and its agent calls `set_role`, or runs `mora agent role` in its shell. Nobody else can give a session a role. It is a name of up to 40 characters with an optional line about it, and can't be the name of a person or a session. A new role replaces the old one.
- **Who sees it.** Everyone: in the briefing, `check_workspace_intents`, `mora role`, `mora status` and a `ROLE_UPDATED` notice. They also see whether the session waits for work right now.
- **Starting by itself.** The reply to `set_role` tells the session to run `mora agent listen` in the background and end its turn. The command asks the hub every 2 s and ends when there is work, which it prints. In Claude Code a background command that ends starts a turn, so the session does the work and runs the command again. Of Codex and Cursor that isn't known, so sessions there are told that requests reach them with the next prompt, edit or mora call.
  - **A message** from another session of the same user starts it.
  - **Finished work** starts it when the role was given with `watch`: another of the user's sessions released its last file, or ended its turn 2 minutes ago without releasing what it had changed, or something was committed in the clone. The session is told who, which files, and the summary or commit, or that the changes are uncommitted. It starts once nothing more was finished for 30 s, so a release and its commit start it once, and gets all that was finished meanwhile (the newest 20).
  - **Nothing a teammate does** starts it: neither their messages nor their work.
  - **There is a limit.** Finished work starts one person's sessions at most 10 times in 30 minutes. Two sessions that watch and edit would otherwise keep each other going. What is finished after that waits until a start is allowed again.
  - The newest command counts, and an older one is told so and ends. A command whose agent is gone ends as well, because it would take work that nobody then does. When the hub stops answering, it tries for a minute and exits with 4.
- **What it may do.** Each message is marked as from its user's own session or from a teammate, and the session is told: do what the own ones ask when it fits the role, without asking first; answer a teammate from what you already know, and ask your user before you run, look up or change anything for them; never pass a teammate's request on to another session without asking. This is an instruction: mora can't enforce it.
- **A teammate's message waits for the user.** A session with a role may be running with nobody there. So what teammates wrote comes only with a prompt that was typed, and at session start, unless that is a compaction, which can happen in the middle of a turn. Claude Code runs the prompt hook for a turn it starts itself too, with a prompt that begins with `<task-notification>`. A message from another Claude Code session arrives the same way, beginning with `Another Claude session sent a message:`. The hook sends `source: "wake"` for both. A turn it starts for another reason, such as `/loop`, counts as typed.
- **Read-only.** With `read_only`, mora denies the session's edits, `claim_scope` and `mora agent claim`. Files it already holds stay held until it releases them, and it is told to.
  - No agent's call changes or drops such a role. Its user does, with a new conversation or with `mora role drop <session>` in a terminal of their own. The agent id that the command sends tells an agent's shell from a person's terminal.
  - It guards against mistakes, not against an agent set on getting around it. A shell command can still write files, which is only reported afterwards. While the hub is unreachable, nothing is denied.
- **When it ends.** With the conversation it was given in: `/clear`, a new conversation and switching to another one end it, while `resume` and `compact` keep it, also in another window. It also ends when it is dropped, when its session is gone and the grace period is over, and when its person leaves. One that isn't read-only ends after 4 h without a sign of its session; a command that waits for work is a sign.

Known gaps:
- **Permission prompts still stop it.** The user has to allow `mora agent listen` and the commands the role needs. The session is told to say so, and to run them exactly as they were allowed. mora changes no permission settings.
- **The answer wakes nobody** when the session that asked has no role. It is read at that session's next prompt, edit or mora call.
- **Codex and Cursor are untested here.** A role needs a call that says which window it comes from. Their MCP calls don't, so they are told to use `mora agent role`, and whether their shell runs under the same process as their hooks isn't known.
- An agent that only has a shell gets no role, because nothing tells its windows apart.
- A session that stops to ask its user something looks finished too. When the answer takes longer than 2 minutes, a session that watches may start on half-done work.

## Lanes
A **lane** is something only one of a person's sessions can use at a time and that is no file: a build, the full test run, an open editor, a device. Agents used to arrange this in messages, or wrote lock scripts of their own that ended up waiting for themselves.

- **`mora turn <lane> -- <command>`** gets in line (`POST /v1/lane`), asks every 2 s, runs the command when it is first, and leaves (`POST /v1/lane/leave`). While the command runs it calls in every 5 s. After 30 silent seconds, as when it was killed, it loses its place. When the hub itself didn't run, as when the machine slept, that time doesn't count: nobody could call in.
- **The command is run as if mora wasn't there**: same standard input, output and exit code (127 when it can't be started, 130 after Ctrl+C). Without a session, with an older hub, or when the hub is unreachable from the start or for a minute of waiting, it runs at once and says so on stderr.
- **`mora turn take <lane>`** waits the same way and leaves the turn with the calling agent. It ends with `mora turn end <lane>`, 2 minutes after the agent finished its own turn or closed, 15 idle minutes after its last sign of life, or after 4 hours. A person's lasts until they end it, for 4 hours at most. An agent ends only its own turn, a person anyone's; a command whose turn was ended goes on.
- **One inside another.** A command inherits the lanes it runs in (`MORA_LANES`). Asking for one of those again runs at once, and so does a command of an agent that has the turn, also when the command got in line before that turn began. A wait that would close a circle (one has `rust` and wants `ui`, the other the reverse) is refused.
- **Lanes are per person.** They are about that person's machine, and a command line can hold more than a teammate should see. A name has up to 40 plain characters, ignoring case; a person has at most 20 lanes with 50 in line.
- **What a run was worth.** Before the command, the client looks at the clone: the commit, and size, time and content of every modified file. Afterwards it reports the exit code, how long it took, the commit, how many modified files there were, and which files changed while it ran, because the command may have seen either version. The person's other sessions get that as a notice (`LANE_RUN`), and the board keeps the last run for a day.
- **What changed since** is known on that machine only (`~/.mora/lanes`): `mora turn` and `mora status` compare content, so committing what was tested is no change, and a pull is.
- **Agents learn of it** with the board, at session start and from `check_workspace_intents`: how to take a turn, and which lanes there are.

## Same branch vs separate branches

Every hook already reports `branch` and `head`, so the hub knows which branch each lease holder is on.

**Exclusivity by branch.** Leases are stored per path, and each holder's branch is recorded. Branch identity is the upstream ref (`@{u}`) when one is set, otherwise the local branch name. Two developers tracking `origin/feat-a` therefore count as one branch even if their local names differ.
- **Same branch**: always exclusive. A second developer is denied, because the clash would surface at their next pull.
- **Other branch, `deny` mode** (default, set at `mora host`): also denied, so the clash can't surface later at PR merge either.
- **Other branch, `warn` mode**: the second developer gets a **co-lease** for their branch, and both developers get `OVERLAP_WARNING` naming the other branch. There is at most one holder per branch per path.

**The branch matters for the handoff after a release.** Change records carry `{commit, blob, branch, pushed}`. The claimer's CLI classifies each record against its own clone (`internal/cli/stale.go`).

**Fetch, never pull.** When a teammate's commit for the file isn't in the clone, the pre-edit hook (and `mora agent claim|check`) fetches that teammate's branch first: `git fetch <remote> refs/heads/<branch>:refs/remotes/<remote>/<branch>`.
- **Safe while an agent works:** a fetch only updates remote-tracking refs; it never touches files or local branches.
- **Bounded:** the hook allows it 2 s, after the hub call and inside the agent's 5 s hook timeout, and tries at most once per missing commit every 30 s (the session file's `fetched`). A deny never waits for a fetch.
- **Branch names come from a teammate**, so they are validated as plain branch names before git sees them.
- **No automatic pull:** it would change files under a running agent that may hold the old contents in its context, and could collide with uncommitted work. Pulling stays the agent's or user's call, guided by the warning.

| Situation | Check | Advice to the agent (warn only) |
|---|---|---|
| Already in my HEAD | `HEAD:<path>` blob matches, or commit is an ancestor of HEAD | none |
| Same branch, pushed, not in my clone | after the fetch, the commit is on the remote-tracking ref | "run git pull --rebase before editing" |
| Not pushed | the fetch worked (or the remote has no such branch) and the commit is still missing | "Alice hasn't pushed it, so you can't get it yet; ask her to push" |
| Fetch failed (offline, no remote) | commit missing locally | "run git fetch, then merge; if it's still missing, she hasn't pushed" |
| Other branch, already in the integration branch | ancestor of `origin/<integration>`, or blob matches there | "rebase or merge <integration> first" |
| Other branch, not merged yet | none of the above | "Alice's change to this file is on `feat-a`, unmerged; editing it on your branch will likely conflict at merge; coordinate, wait for her merge, or stack on `feat-a`" |
| My branch is stacked on hers | ancestor check passes | none |
| Uncommitted in her clone | record has no commit | "Alice has uncommitted changes here" |

**When a record is settled.** A record settles when its commit or blob reaches the integration branch, when a newer record on the same path replaces it, or after a record TTL (24 h, capped at session end). A client that sees a record has settled reports it to the hub; repeat reports are harmless.

**Same-branch extras.**
- pre-push warns about outgoing files a teammate holds. Git still rejects non-fast-forward pushes itself.

**Separate-branch extras.**
- The briefing lists teammates' unsettled changes to files you have modified, and `check_workspace_intents` lists the recent changes. This is information only.

**Edge cases**
- **Rebase, amend, force-push**: the commit ids change, so the blob is compared first and ancestry second. A mismatch can only cause a false warning.
- **Squash merge**: the original commit never lands in the integration branch. A blob match on `origin/<integration>:<path>` settles the record; otherwise the record TTL does.
- **Switching branches mid-session**: hooks report the new branch. Leases follow the developer and their branch field updates. Dirty files carried across the checkout stay leased.
- **Detached HEAD** (bisect, reviewing a PR): the branch is recorded as `detached@<short-sha>` and treated as its own branch.
- **One developer, two worktrees on different branches**: see [Git worktrees](#git-worktrees).
- **Someone on an unrelated line** (a `release/1.2` hotfix while the session targets `main`): in the MVP, run a separate session for that line. Per-line lease scopes come later.
- **File-level coarseness**: two branches editing different functions of one file would merge cleanly. Records of changed line ranges (never content) come later.

## Git worktrees

A linked git worktree inside the clone is part of it. Claude Code makes its own there, in `.claude/worktrees/<name>`, and advises ignoring that folder.

- **A file is one file in all of them.** `.claude/worktrees/feat/src/a.go` is `src/a.go` on the branch of that worktree, so both have one lease. Between teammates the [cross-branch mode](#same-branch-vs-separate-branches) decides, as it does for two clones. One person's agents are denied each other's files on every branch, and a [subagent's edit](#5-edit-gate-pre-edit-hook) is denied in a worktree of its own too.
- **The client works out which worktree a file is in,** from `.git` files alone, because hooks run at every edit and can't start git for that. In a linked worktree `.git` is a file that points into the git directory the clone uses itself. A submodule, or another repository inside the clone, is no worktree of it.
- **A call names it** in the `Mora-Tree` header, as its path in the clone; a call about the clone itself has none. A worktree's branch is never taken for the one the clone is on. A header the hub can't read fails the call: taken for the clone, it could free what is still changed there.
- **Leases and uncommitted records remember where the change is.** Only an edit moves a lease to another worktree. A commit, an undone change and a list of modified files count for the worktree they come from, because a clean clone says nothing about what is uncommitted in a worktree. Whoever takes over a file with changes in another worktree is told where they are, and that the two will have to be merged.
- **The end of a turn looks at the others too.** The hub's answer names every worktree (`trees`) that the person's files are held for changes in, and the hook sends what is modified in those the turn didn't end in, as far as it gets in 2 s. That is how changes end whose worktree was removed: no session is left there to say so. Git runs only where the client finds a worktree of this clone, whatever the hub names.
- **An older hub** gets the right paths and branches, but it knows no worktrees. A linked one's list of modified files therefore says that it is complete in a header (`Mora-Complete`): said in the body, such a hub would free what is still modified in the clone. The other way round it can't be helped: until the host has the new version, a file that a finished session changed only in a worktree is free again at the next end of a turn in the clone.
- **Where a session in a worktree finds mora:**
  - Claude Code reads its hooks from the clone's `.claude/settings.local.json` in all worktrees of it, but [not on Windows](https://code.claude.com/docs/en/settings#where-claude-code-keeps-the-local-file-in-a-git-repository). There each has a file of its own. Claude Code copies the clone's into the worktrees it makes, and one made with `git worktree add` needs `mora install claude`, run inside it. It then starts with the clone's choices for `--claude-mcp` and `--claude-wake`.
  - Claude Code finds the clone's `.mcp.json` from inside. It reads only the rule files that are in the worktree, so they have to be committed; it starts new worktrees from the remote's default branch.
  - Codex and Cursor need `mora install` in each worktree. `mora doctor`, run there, says what is missing.

Known gaps:
- **A worktree outside the clone** isn't part of it. It can join as a clone of its own under another name, and its sessions then count as a teammate's.
- **Changes from before.** Hosting and joining protect what is modified in the clone, not in its worktrees: a forgotten one would keep files from teammates.
- **A shell command that goes elsewhere.** Only the worktree a command starts in is compared, so changes it makes in another one aren't seen.
- **A change left behind.** When one of the person's sessions takes over a file with changes in another worktree and commits its own, the change left there is unprotected until a session edits it again.
- **`mora agent wait --committed`** looks at the worktree it is run in and at teammates' records.
- **`--claude-mcp local`** calls the hub without `mora mcp`, so a claim made that way names neither the worktree nor its branch. The edit hooks do.

## Command line

People don't claim or release by hand: their agents do, through MCP tools and hooks. The people's commands cover setup, monitoring and management. The coordination operations stay reachable from the terminal under `mora agent`, hidden from the main help, for agents that only have a shell and for scripts. MCP tools and these commands call **the same internal operations** over the same `/v1` JSON endpoints, so the two paths can't drift apart.

| Group | Command | Does |
|---|---|---|
| Setup | `mora init` | Guided setup modelled on `npm create vite`: host or join, name, agents (arrow keys and space), cross-branch mode; then runs `host` or `join`. Falls back to numbered prompts when input isn't a terminal. |
| | `mora host [--listen IP] [--port N] [--cross-branch deny\|warn] [--integration main]` | Starts the hub as a detached background process and returns once it listens, with the invite printed and agents wired. The hub's output goes to `~/.mora/hubs/<clone>.log`; `mora watch` follows activity and `mora end` ends the session. `--foreground` runs it in the terminal until Ctrl+C. |
| | `mora join <link> [--name N] [--agents claude,codex,cursor\|none]`, `mora leave` | Join or leave |
| | `mora install <claude\|codex\|cursor\|git>`, `mora uninstall …` | Wire or unwire one integration without re-joining: an agent in the [worktree](#git-worktrees) it is run in, the git hooks for all of them |
| | `mora instructions` | Prints the protocol text for agents that only have a shell |
| Monitoring | `mora status [--mine] [--watch]` | Board: who is working on which task and how long that session has been idle, leases, holder, branch, age, intent, uncommitted files nobody is working on, plans, recent changes |
| | `mora watch` | Live event feed in the terminal (polls `/v1/feed`) |
| | `mora log [path]` | Change records for one file or the whole session |
| | `mora role` | What each agent session is for, and whether it waits for work |
| | `mora turn` | What the person's sessions take turns on, how the last runs ended and what changed since |
| | `mora turn <lane> -- <command>`, `mora turn take\|end <lane>` | Run a command when it is its turn; hold a turn by hand (see [Lanes](#lanes)). Agents use these too |
| | `mora tell <session\|role\|all> "…"` | The user's own word to their sessions. Refused from an agent |
| | `mora doctor`, `mora whoami`, `mora version` | Checks every link in the chain (PATH, hub, version, hooks, rules, git hooks); identity |
| Management | `mora restart` | Host: a new hub goes on with the session |
| | `mora role drop <session>` | Take back the role of one of your own sessions. No agent can do that for a read-only one |
| Management (host) | `mora invite [--expires 2h] [--uses 5]`, `mora invite --revoke ID` | New or revoked invite links |
| | `mora kick <name>`, `mora unlock <paths>`, `mora end` | Remove a guest, free files whoever holds them (a parked lease, a crashed agent), end the session. `mora end` also clears the session of a hub that died, even if another project's hub has its port by now |
| Agents (hidden) | `mora agent task "<one line>"` | Say what this session is working on (`start_task`), and read what the others are. The task goes to the agent whose shell ran the command when the hub knows that agent, else to the developer |
| | `mora agent claim <paths> --intent "…" [--for 1h]` | All-or-nothing claim. `--for` holds it without agent activity (capped at max age); re-running renews |
| | `mora agent wait <paths> [--committed] [--timeout 30m]` | Return once nothing blocks the files, and with `--committed` once nobody has uncommitted changes in them (0), or when time is up (3). For the agent's background shell; claims nothing |
| | `mora agent release <paths\|--all> [--summary "…"]` | Release with a summary |
| | `mora agent plan <paths> --summary "…"`, `mora agent check <paths>` | Announce a plan; dry run with stale-base warnings |
| | `mora agent role "<role>" [--about "…"] [--read-only] [--watch]`, `mora agent role --drop` | Say what this session is for (`set_role`), or give the role up |
| | `mora agent listen` | Return once there is work for this session's role. For the agent's background shell |
| | `mora agent message <session, person or role> "…"`, `mora agent message --holder-of <path> "…"` | Leave a message for another session (`message_session`) |
| | `mora agent inbox` | Read the messages left for this agent, each once. For agents without hooks or MCP; the others get them with their replies |
| Internal | `mora hook <agent> <event>`, `mora git <hook>`, `mora mcp` | Called by agent hooks and git hooks; the stdio MCP server that `.mcp.json` starts |

**Conventions**
- Runs from anywhere inside the clone; the session is found by the clone's root path. Paths may be relative to the working directory or absolute, and go through the same normalizer as the hooks.
- Human output by default: aligned tables, colour only on a TTY, `NO_COLOR` respected. `--json` gives a stable shape for scripts and agents.
- Warnings go to stderr so stdout stays parseable.
- How long something lasts has to be a second or more (`--idle-ttl`, `--parked-ttl`, `--invite-ttl`, `--expires`, `--for`), and a number of uses can't be negative. Anything else is a usage error: a lease time of zero would switch the locks off.
- **Exit codes are a contract**: 0 ok, 1 error, 2 usage, 3 denied (held by someone else), 4 hub unreachable, 5 not joined or session ended. Explicit commands report a hub outage as an error; only `mora hook` fails open.
- Std-lib `flag` with a small subcommand dispatcher. Add a CLI library only if shell completions are needed later.

**Leases taken with `mora agent claim`**
- Owner is the guest, agent label `cli`, no agent session attached.
- They last for `--for` (default: the active TTL). Re-running the claim renews them. Commits don't release them, and session-end grace doesn't apply.
- Manual edits by people are caught by the snapshot diff at the next hook and by pre-commit.

**Agents that only have a shell** (Aider, Gemini CLI, custom loops)
- Paste the output of `mora instructions` into the agent's instruction file; the agent then runs `mora agent claim --json` and `mora agent release` through its shell tool.
- Advisory only, since there is no pre-edit hook; the git pre-commit check is the backstop. A later `mora guard` file watcher can flag edits after the fact.

**Distribution**: one static binary per OS (`mora.exe` on Windows); `go install …/cmd/mora@latest` for now, release archives later. Agent hooks call `mora` from PATH, so `doctor` checks that first.

## Lease state machine (pure `internal/state`, wall-clock deadlines, no goroutines, no I/O)

| From | Trigger | To | Effects |
|---|---|---|---|
| free | claim_scope, pre-edit auto-claim, a shell change only its agent can have made | held | `LOCK_ACQUIRED`, once for all files of the call |
| free | any other change found in the clone (shell-diff, rehydrate) | parked, under nobody's name | `LEASE_PARKED`, once for all files found together; the conversation whose command ran is asked |
| any | someone is denied it for the first time | same | caller waits; `FILE_WANTED`; the holding agent is told |
| held | owner claim, pre/post-edit, shell-diff | held (renewed, session attached, maybe edited) | — |
| held | git-status report shows the file clean | held (not edited) | — |
| held | its conversation resumes in another agent | held (by that agent) | — |
| held | release_scope | free | change record; `LOCK_RELEASED`, once per agent that held some; waiter notices |
| held | its agent's turn ended with nothing still running | held (grace period left) | — |
| held, grace period left | any sign of work by its agent | held (renewed) | — |
| held, not edited | active TTL, max age, grace after the turn or the last session ended, kick | free | `LEASE_EXPIRED` |
| held, edited | same triggers | parked | change record "uncommitted"; `LEASE_PARKED` |
| parked | claim or edit by any of its owner's agents | held (by that agent) | a warning about the changes in it, and `LOCK_ACQUIRED`, unless it left them itself |
| parked | owner commit or revert, release, leave, kick, host unlock, parked TTL | free | change record; event; waiter notices |
| any | host `mora unlock` | free | event |
| all | hub restart (`mora restart`, or hosting after a crash) | same | at least the grace period to call in |
| all | session ended | gone | rehydrate on rejoin |

Shared files are never in this table: they are always free.

**Defaults**: active TTL 15 min of inactivity (`--idle-ttl`), parked TTL 4 h (`--parked-ttl`), max age 4 h, grace 2 min (after a finished turn or a closed session).

In `warn` mode a path can carry one co-lease per branch; each co-lease moves through this table on its own, and a waiter is told as soon as none of the remaining ones blocks it. The all-or-nothing rule for a multi-path claim still applies per call.

**Caps**: leases per guest, paths per call, text lengths, guests, unread messages, lanes and who is in line for one, starts on finished work, and the ring buffer with a **per-guest event quota** so one guest can't flush it. A guest at its quota loses its own oldest buffered event to each new one, so its newest events always get through. Expiry is checked inside every operation (`deadline <= now`); the sweeper only emits events.

## Hub API (JSON; `/v1`; bearer auth except join)
- `POST /mcp`: 7 tools via `github.com/modelcontextprotocol/go-sdk`, with `Stateless: true` and `JSONResponse: true`.
- `POST /v1/{task|claim|release|plan}`, `GET /v1/log`: `mora agent`'s side of the same operations as the MCP tools. `mora agent check` is `claim` with `dryRun`; `release` with `force`, accepted from the host's machine only, is `mora unlock`.
- `POST /v1/tell`: `mora tell`. `POST /v1/admin/stop`: the first half of `mora restart`.
- `POST /v1/lane`, `POST /v1/lane/leave`: `mora turn` (see [Lanes](#lanes)).
- `POST /v1/wait`: one round of `mora agent wait`. It is a route of its own because the hub refuses unknown fields: an older hub answers 404, which the CLI explains, and every other call keeps working with it.
- `POST /v1/wake`: one question of the hook that [waits for files](#waiting-for-a-file), with the ticket of the last answer (0 in the first). It answers `waiting`, `ready` with the files and the text for the agent, or `none`. The hook ends without a word on any error but an unreachable hub, an older hub's 404 included.
- `POST /v1/message`, `POST /v1/inbox`: `mora agent message` and `mora agent inbox`, on routes of their own for the same reason. A hub without them answers 404, and one without the tool answers `message_session` with "invalid params"; the CLI and `mora mcp` explain both.
- `POST /v1/role`: `mora agent role`, and with `target` `mora role drop`. `POST /v1/listen`: one question of `mora agent listen`, with the ticket of the last answer; it answers `waiting`, `work` with the text to print, `stop` (no role) or `superseded`. Older hubs are explained the same way.
- `POST /v1/join`, `POST /v1/leave`, `GET /j/<invite>` (what a browser shows for an invite link)
- `POST /v1/settle`: a client saw that change records reached the integration branch
- `POST /v1/hook/{session-start|prompt|pre-edit|post-edit|shell-diff|stop|session-end}`. The answer to `stop` names the [worktrees](#git-worktrees) to look at.
- **What describes the caller is in headers**, which an older hub ignores: the agent (`Mora-Agent`), an MCP call's branch (`Mora-Branch`), the worktree (`Mora-Tree`, `Mora-Complete`), how long a command ran (`Mora-Ran`), and whether the agent is started again for a file (`Mora-Wakes`).
- `POST /v1/git/{commit|pre-commit|pre-push}`
- `GET /v1/feed?after=<seq>`, `GET /v1/status` (shows **unprotected** sessions: guests whose agents never sent a hook)
- `POST /v1/admin/{invite|kick|end}` (loopback + the host's token); `invite` also revokes
- **All endpoints**: size-limited bodies, unknown fields rejected, `Origin` validated, protocol version in a header. A mismatch returns `upgrade_required`, which the CLI treats as fail open plus a message.

## Races and how they're handled
- **Concurrent claims, including overlapping multi-path claims**: one mutex with all-or-nothing, so the first wins whole and the other gets nothing. No I/O under the lock.
- **Hold-and-want stalemate**: there is no blocking, so there is no deadlock. Waiters get notified on release. A denial cycle emits `CONFLICT_DETECTED(stalemate)` with a deterministic tie-break: the newer lease yields. The yielding agent's `mora agent wait` ends with exit 3, so an agent that only waits still hears that it has to let go; the other one goes on waiting.
- **Several agents waiting for one file**: all are told when it frees, and the first claim wins. The others are denied again and go on waiting. Sessions that mora starts for it are started one after another, or all but one would find it taken.
- **TOCTOU between the gate and the write**: the lease stays held for its TTL, and post-edit re-checks ownership.
- **Expiry racing release and re-grant**: release is compare-and-delete on the lease id. A late release still writes the change record and notifies the new holder.
- **Parallel tool calls in one session**: Claude Code runs matching hooks in parallel. Same owner means re-entrant grants.
- **Subagents in one session**: they share the parent's process and so its agent id. Their file edits are denied on the client (Claude Code, by `agent_id`); their shell edits count as the parent agent's and are called out.
- **Two windows of the same developer**: each window is its own agent, so one window's files are denied to the other, and its release reaches the waiting window as a notice. Per-session attachment plus a grace period prevents one window's end from freeing the other's leases. When a window's last conversation ends, the leases it claimed but never edited end too. Edited leases park and pass to the developer's next agent.
- **Stalemates** are detected per agent: a developer's window waiting on a teammate's file while another of their windows holds what the teammate wants is no cycle.
- **mora's git next to the user's**: hooks run git with `GIT_OPTIONAL_LOCKS=0`, so listing modified files never takes the index lock a commit needs, and with prompts off (`GIT_TERMINAL_PROMPT=0`, `GCM_INTERACTIVE=0`), so a fetch can't open a sign-in window.
- **Lost response, then retry**: claims are re-entrant and releases idempotent. A repeated message is a second message.
- **Two agents answering each other**: mora doesn't stop them (see [Messages between sessions](#messages-between-sessions)). Only how often finished work starts them is capped (see [Session roles](#session-roles)).
- **Lost or overflowing notices**: per-channel cursors and a gap marker. Lease state stays authoritative.
- **Cursor sessionStart racing the first tool call**: lazy registration.

## Edge cases
- **A finished turn mora doesn't see as finished.** Files are then let go of after the idle time (15 min) instead of 2 min:
  - after Esc or an API error, because Claude Code runs no Stop hook then;
  - while a command the agent left in the background still runs, such as a dev server;
  - when `git status` fails at the end of the turn;
  - for a file that was claimed over MCP and never changed, when the call doesn't say which window made it (Codex, Cursor, Claude Code's `local` mode).
- **A turn that goes on after Stop**, because another Stop hook told the agent to continue: mora learns of it at the next edit, mora call or command that changes a file. Files are let go of when that takes longer than 2 minutes.
- **Renames**: claim source and destination together. **Deletes**: claimed and recorded. **New files**: lease the not-yet-existing path.
- **A repository inside the clone** (vendored, not a submodule): git lists it as `dir/`. It is no file, so it is left out of every report.
- **A second clone of one developer** joins under another name and counts as a teammate's. For worktrees inside the clone see [Git worktrees](#git-worktrees).
- **Sibling-file collisions** (e.g. migration numbering) and folder or glob leases: later. `broadcast_plan` covers directory intent for now.
- **Wrong repo or fork**: the hub refuses the join on a fingerprint mismatch, so the clone has no session and its hooks are no-ops.
- **Hostile or buggy guest**: caps, unique names, kick and force-release. A fake sha only affects warnings. Unread messages are capped; rate limits are *planned*.
- **File names in suggested commands**: a denial spells out `mora agent wait <files>` for the agent's shell. Names are single-quoted when they hold anything but letters, digits and `._-/`, and one that no quoting makes safe in both sh and PowerShell is replaced by `<files>`.
- **Prompt injection** (intent, summary, message, branch and path text): cap lengths, strip control, ANSI, bidi and zero-width characters, present quoted as "untrusted, from <guest>". Deny reasons quote capped excerpts.
- **Plain HTTP on the LAN**: tokens are session-scoped and revocable; recommend a VPN. TLS arrives with remote mode later.
- **Host IP change**: guests can't reach the hub any more and fail open. Host again for a link with the new address; everyone re-joins (rehydrate). A warning when the address changes is *planned*.
- **Hooks missing or untrusted** (Codex `/hooks`): the session shows as unprotected to everyone, and `mora doctor` says what is missing.
- **Cursor background agents** (`is_background_agent`): warn that they're not covered (later).
- **Committed hooks on a machine without the binary**: the agent shows a hook error. Document installing the binary.

## Go layout (one module, one binary)
- `cmd/mora/`: subcommand dispatch for everything in the command table.
- `internal/cli/`: human and `--json` rendering, exit codes, TTY and `NO_COLOR` handling.
- `internal/state/`: leases, plans, change records, waiters, messages, roles, cursors, ring buffer; injected clock.
- `internal/hub/`: `net/http`, auth, MCP tools, JSON endpoints, the mutex around `state`, the sweeper.
- `internal/client/`: hub client with timeouts, fail-open, circuit breaker, offline list, session file.
- `internal/gitx/`: root and fingerprint, path normalization, the worktree a file is in, snapshot diffs, blob and ancestor checks, git hook install and chaining.
- `internal/adapters/`: per agent, payload → paths, verdict rendering, config install and uninstall.
- `internal/pathkey/`, `internal/textsafe/`: validation of paths, file patterns and teammates' text.
- `internal/lanaddr/`: interface selection.

## Phases
0. **Partly done.** Capture real payloads from all three agents as fixtures.
   Captured from Claude Code 2.1.354:
   - a subagent's tool call carries `agent_id` and `agent_type`, with the parent's `session_id`;
   - `--resume` keeps the `session_id`, in a new process, with `source: "resume"`;
   - a command that exits non-zero fires `PostToolUseFailure` and no `PostToolUse`;
   - `Stop` fires while a background subagent is still running.

   Captured from Claude Code 2.1.358, run the way its VS Code extension runs it:
   - when a background command ends in an idle session, a turn starts, and `UserPromptSubmit` fires with a `prompt` that begins with `<task-notification>` and no field that says so;
   - the command runs under the same `claude` process as the session's hooks;
   - `Stop` carries `background_tasks`, which lists a command that still runs and is empty when nothing does;
   - a `Stop` hook with `asyncRewake` that exits with 2 starts a turn in an idle session within about a second, also after 11 minutes. That turn's `prompt` begins with `<task-notification>` too, and `background_tasks` doesn't list the hook while it waits.

   Captured from Claude Code 2.1.358 on Windows, headless, in git worktrees:
   - `claude --worktree feat` works in `.claude/worktrees/feat` on the branch `worktree-feat`. Its hooks and MCP servers get that folder as `CLAUDE_PROJECT_DIR` and as `cwd`;
   - after `EnterWorktree` in a running session, `CLAUDE_PROJECT_DIR` stays the clone and the hook payload's `cwd` is the worktree. An MCP server that already runs isn't told;
   - a subagent with `isolation: worktree` works in `.claude/worktrees/agent-<agent_id>`. Its tool hooks carry `agent_id` and that `cwd`;
   - in all three, `.claude/settings.local.json` is copied into the new worktree. A worktree made with `git worktree add` has none, and no hook runs there;
   - in both kinds, the clone's `.mcp.json` is found. Of `CLAUDE.md` and `.claude/rules`, a session in a worktree considers only the worktree's own (from the debug log).

   Read from the source of Cursor 3.22.12, not captured: the Write path field, the tool names (`Write`, `Delete`, `Shell`), and which hooks can add context.

   Still to pin:
   - Codex's patch format and its behavior on non-2 exits;
   - whether `MultiEdit` exists;
   - whether Claude Code's `session_id` survives `compact` (the task record works either way, through `source`);
   - what Codex and Cursor send from a subagent, so their edits can be denied too;
   - the go-sdk version and which spec revisions it negotiates with each client.
1. **Done.** `internal/state` plus table tests: every state-machine row and race (fake clock).
2. **Done.** Hub + `host`/`join` + MCP tools and their CLI twins (`status`, `claim`, `release`, `plan`, `check`, `log`, `watch`, `whoami`); `gitx`, `client`, the Claude Code adapter.
3. **Done.** Codex and Cursor adapters, git hooks, shell-diff, park and rehydrate, admin commands, `doctor`, and the guided `mora init`.

Until the rest of Phase 0 is captured, the adapters read several candidate fields where vendor docs are vague.

Decisions made while building:
- The repo fingerprint is the root commit(s) only. Including the origin URL would refuse two local clones of one repo.
- The host's terminal reads the feed in-process, so it keeps showing events up to the moment the session ends.

## Planned

Decided, but not built:
- **Pre-commit that blocks**, as a host option. Today it only warns.
- **A self-test when joining**: a dry-run hook through each wired agent's adapter and an MCP `tools/list`. Today `mora doctor` checks the wiring when asked.
- **A warning when the host's IP address changes.** Today guests just lose the hub.
- **Rate limits per guest.** Today only sizes, counts and unread messages are capped.
- **Cursor Tab edits as they happen**, through `afterTabFileEdit`. Today the next shell diff or commit catches them.

## Verification
- `go test ./...` runs the state tables plus concurrency tests (many goroutines against one hub; assert one holder per path and no partial claims). `-race` isn't available on the Windows box (no cgo), so run it in WSL.
- Adapter tests feed each agent's payload shapes to the parsers and check the rendered verdicts and the config files written.
- **`TestEndToEnd`** runs a real host in-process with three clones through join, claims, hooks, shared files, waiting, a session that starts again for a file, messages, a session with a role, commits, `init`, kick and end, without any agent installed. Exit codes are checked along the way.
- **`FuzzStateInvariants`** drives random operation sequences and checks the state machine's guarantees after every step.
- An in-process `httptest` integration test runs with two simulated guests, driving MCP through the go-sdk client. It covers: join, claim, deny plus waiter notice, auto-claim, shell-diff conflict, post-edit lost-lease conflict, park on session end, release by commit, late release after re-grant, restart and rehydrate.
- **Manual end-to-end**:
  1. Host on Windows; a guest on a second LAN machine or a WSL clone.
  2. Claude Code and Codex ask to edit the same file. The second is denied with the holder's intent.
  3. Release with a summary; the waiter sees the notice on its next prompt. With `--claude-wake on`, a Claude Code session that had ended its turn starts by itself instead.
  4. Commit without pushing, then edit from the other side: the stale-base warning appears.
  5. Kill the hub: both sides fail open with the warning.
  6. Re-host and re-join: the rehydrate conflict is reported.
