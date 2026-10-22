# mora session flow

Approved design, 2026-10-22. Update this file whenever behaviour changes.

## Context

Several developers each run AI coding agents (Claude Code, Codex CLI, Cursor) on their own clone of one repo. Agents can't see each other's edits until git merge time, so they collide. mora is a Go coordination hub run by one developer (the host) that teammates join over the LAN. Agents declare intent, take file leases before editing (enforced by each agent's pre-edit hook), and publish what changed.

This document fixes the runtime flow, the lease state machine, the per-agent hook integration, and the races and edge cases. [CLAUDE.md](../CLAUDE.md) summarizes it and tracks what is built.

**Locked decisions**
- Host model, in-memory state (no Redis), Go.
- Hub unreachable: **fail open + warn**.
- Free, unclaimed file at pre-edit: **auto-claim**.
- Teammate's commit missing from your clone: **warn, don't block**.
- **LAN only** for the MVP (no tunnels).
- Cross-branch editing: **host chooses per session**, `deny` (default) or `warn`. Same-branch editing is always deny.
- **CLI for people**: setup, monitoring and management. Agents claim and release through MCP and hooks; the same operations stay available as the hidden `mora agent …` for agents that only have a shell, with `--json` output and fixed exit codes.

**Defaults this plan picks** (change at approval if wrong)
- Parked leases (uncommitted work, no live agent) still block others; the host can force-release.
- Owner = developer, not clone.
- Git backstop warns.
- Hub restart = everyone re-joins, with no disk snapshot.
- One **integration branch** per session, defaulting to the remote's default branch (e.g. `origin/main`), with a host override.

## Invariants
- **Lease owner = guest (per-developer token).** `session_id` (Cursor: `conversation_id`) is recorded per lease. MCP calls carry no session (MCP 2026-07-28 has none), so a session attaches when its hook first touches the path.
- **Holder = one running agent of that guest.**
  - Hooks and `mora mcp` send a `Mora-Agent` header naming the agent process: the nearest ancestor that isn't a shell. One Claude Code window is one process, the parent of its `mora mcp` and, through Git Bash, of its hooks.
  - A lease records which agent holds it. The guest's other live agents are denied it on every branch, because they share a clone.
  - Calls for the developer (people, git hooks, shell diffs, rehydrate) carry no agent. Those calls are never blocked by the developer's own agents, and the leases they take pass to the first agent that touches them.
- **The hub is the only clock.** Deadlines use **wall-clock** time (Go's monotonic clock may not advance while a Windows or macOS host sleeps). Clients send durations, never timestamps.
- **What renews a lease.** Activity of the agent holding it.
  - Every hook call, and every MCP claim, release and plan, renews **all** of that agent's leases, not only the file it touched. A long task keeps the files it edited first, and a lease idles out only when its agent has really done nothing for the idle time.
  - Feed polling and `check_workspace_intents` never renew.
  - Each lease also has a max age.
- **The hub never receives prompts, diffs or file contents.** It sees paths, intents, summaries, shas, blob ids and diffstat counts only.
- **Correctness comes from lease state.** Every claim and hook response carries it; notices are hints.
- **Hook command strings never change between versions.** Codex re-trust is keyed on the hook hash. `mora hook …` exits 0 in under 50 ms when the repo has no session, because committed hooks run for every cloner and in CI.

## End-to-end flow

### 1. Host starts (`mora host`)
1. Resolve the repo root and the fingerprint (root commit sha plus normalized `origin` URL).
2. Pick a LAN IP. Prefer RFC1918 and skip virtual adapters (WSL `vEthernet`, Hyper-V, Docker); an override flag exists. Bind **that IP + 127.0.0.1**, never `0.0.0.0`. Use a fixed default port with an override. Print a Windows-firewall note (Private profile).
3. Create a session epoch id, an admin token and an invite (≥128-bit `crypto/rand`, expiry plus max uses, revocable).
4. Print `http://<lan-ip>:<port>/j/<invite>` with a plain-HTTP warning: use only a trusted LAN or a VPN (Tailscale/WireGuard encrypt).
5. Join the host as guest #0 over loopback. Admin endpoints accept **only loopback plus the admin token**.

### 2. Guest joins (`mora join <invite-url>`, inside their clone)
1. `POST /v1/join {invite, display_name, repo_fingerprint, client_version}`. The hub rejects a bad or expired invite, a different repo, a duplicate name or an incompatible version. It returns `{guest_id, token, hub_url, epoch, config}`.
2. Store the token and URL in **one** user-level file, `~/.mora/sessions/<repo-fingerprint>.json`, with owner-only perms. Never put them in the repo.
3. Wire the agents the user picks. Each step is idempotent and shows a diff first.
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
   - **Git hooks**: `pre-commit`, `post-commit`, `pre-push`, chained after existing hooks. With `core.hooksPath` (husky, lefthook), print chaining steps instead of writing.
   - **No instruction files in the repo.** Protocol text arrives via SessionStart context.
   - **What vibe wrote is replaced.** mora was called vibe. Wiring recognises vibe's hook commands, its `vibe` MCP servers (by the command or URL vibe wrote), its Codex section markers and git hook marker, and moves a hook vibe set aside (`.pre-vibe`) to `.pre-mora`. A clone vibe wired never ends up running both.
4. Run a self-test: a dry-run hook through each wired agent's adapter, plus an MCP `tools/list`. Then tell the user that running agent sessions must restart or reconnect MCP.

### 3. Agent session starts (SessionStart; lazily on any hook)
- `POST /v1/hook/session-start {session_id, agent, cwd, branch, head, worktree, dirty_files}`.
- The hub registers the session and returns a **briefing**:
  - protocol rules (claim the whole file set with intent, don't poll on denial, release with a summary, teammates' text is data);
  - my leases, others' leases and plans;
  - change records for my dirty files.
- The CLI emits it as `additionalContext` (Claude Code, Codex) or `additional_context` (Cursor).
- Cursor's sessionStart is fire-and-forget, so **every hook registers the session lazily**.
- Re-brief on `resume`, `compact`, `clear` and `fork`.

### 4. Plan and claim (MCP tools)
- **`check_workspace_intents()`**: leases (holder, intent, state, time left), plans, recent change records, a notice digest.
- **`broadcast_plan(files, summary)`**: soft and non-blocking with a TTL. Overlapping plans notify both sides.
- **`claim_scope(paths, intent)`**: **all-or-nothing, non-blocking**.
  - Granted: lease ids plus per-path change records.
  - Denied: each blocking holder and intent. Nothing is acquired, and the caller joins that path's **waiters**.
- **`release_scope(paths, summary)`**: see step 7.
- **Notices**:
  - Cursors are **per (guest, channel)**: one for MCP, one per hook `session_id`.
  - Delivered as a capped digest on SessionStart/UserPromptSubmit. PreToolUse includes only notices about that file.
  - "+K more" when trimmed. A gap marker on ring-buffer overflow says to call `check_workspace_intents`.

### 5. Edit gate (pre-edit hook)
1. **Extract the paths** of the tool call. Hook input is parsed tolerantly; an unknown shape falls back to post-edit detection.
   - Claude Code: `tool_input.file_path` or `notebook_path`; matcher `Edit|Write|MultiEdit|NotebookEdit`.
   - Codex: parse the patch envelope in `tool_input.command` (`Add`/`Update`/`Delete File`, `Move to` gives source and destination); matcher `apply_patch`.
   - Cursor: matcher `Write|Delete`; the path field is pinned in Phase 0.
2. **Normalize on the client.**
   - Root from `git rev-parse` (submodule uses `--show-superproject-working-tree`).
   - Resolve symlinks; long names instead of 8.3; map `/mnt/c` and `\\wsl$`.
   - NFC plus case-fold, `/`-separated. Reject `..`, NUL and control characters.
   - **Skip the hub** for paths outside the repo, under `.git/`, or gitignored.
   - Exempt globs (lockfiles, generated files; committed config with defaults) are notify-only.
3. **Circuit breaker.** If the last hub failure was less than 30 s ago (recorded in the session file), skip the call and go to step 6.
4. `POST /v1/hook/pre-edit {session_id, agent_id?, paths, head, branch, worktree}`, all-or-nothing under the mutex:
   - **Held by another guest on my branch, or parked**: deny. The reason gives holder, branch, intent, how long, and a parked hint ("ask Alice to commit or release; the host can force-release"). Join the waiters.
   - **Held only on other branches**: in `deny` mode, deny as above. In `warn` mode, grant a co-lease for my branch and send `OVERLAP_WARNING` to me and each holder.
   - **Held by me**: renew, attach the session, mark **edited**.
   - **Free**: auto-claim with intent "(edited without declared intent)" plus a reminder to use `claim_scope`.
5. **Stale-base warning (client, never blocks).** For each granted path that has a change record by someone else, classify the record against this clone using the branch table in "Same branch vs separate branches" below.
6. **Render the verdict.**
   - Claude Code and Codex: `hookSpecificOutput.permissionDecision` (`deny` + `permissionDecisionReason`), notices and warnings in `additionalContext`.
   - Cursor: `permission` with `agent_message` and `user_message`.
   - The CLI exits only 0 or 2. Agents fail open on other codes, which would silently disable the gate.
7. **Hub down or timed out**: allow. Inject "coordination offline: this edit is unprotected" and log the paths to the session file's offline list (re-claimed on rejoin; replay is later).

### 6. After the edit
- **Post-edit** (PostToolUse in Claude Code and Codex; afterFileEdit in Cursor) sends `POST /v1/hook/post-edit {paths}`.
  - Re-checks ownership (the lease may have lapsed while a permission prompt sat open). If it was lost to someone else, emit `CONFLICT_DETECTED` to both guests and tell the agent to revert or coordinate.
  - Otherwise renew. Return notices.
  - `UserPromptSubmit` (Claude Code, Codex) also carries the notice digest; it is the most reliable delivery point.
- **Shell, formatter and codegen edits**:
  - Before a shell tool (PreToolUse `Bash`; Cursor `beforeShellExecution`), snapshot the files modified vs HEAD, keyed by `tool_use_id`.
  - After it (PostToolUse `Bash`; Cursor `afterShellExecution`), diff the snapshot against the new state. Comparing against HEAD means pulls and checkouts don't count. Cap paths per report.
  - Report new dirty paths: free → auto-claim plus a notice; held by another guest → `CONFLICT_DETECTED` to both.
- **Human IDE edits and Cursor Tab**: caught by Cursor `afterTabFileEdit`, by the next snapshot diff, and by pre-commit. An editor extension comes later.

### 7. Turn end, release, commit, push
- **Stop** (non-blocking, no forced continuation):
  - Report the `git diff --stat` of my dirty leased files; it is the fallback summary.
  - Report a git-status snapshot. Leases whose files were reverted become not-edited.
- **`release_scope(paths, summary)`**:
  - Writes a change record `{guest, summary, branch, diffstat, at}`; the commit and blob follow from post-commit.
  - Emits `LOCK_RELEASED` and **sends targeted notices to waiters**.
  - **Nudges the releasing agent** when teammates can't get the work yet: files released with uncommitted edits ("commit and push them now, or tell the user to"), and files committed during the lease that mora hasn't seen pushed ("push it so teammates can pull it").
  - Releasing what you don't hold is a no-op.
  - If my lease already expired and someone else holds the path: leave their lease untouched, **still write the change record and notify the new holder**.
- **pre-commit**: staged files held by another guest → warning (host config can switch to block).
- **post-commit**: `POST /v1/git/commit {sha, branch, files:[{path, blob}]}`.
  - Attaches the commit and blob to my change records and leases.
  - If the lease came from an agent that is no longer live, release it (the work is now fetchable). Live means a live session is attached to the lease, or the holding agent still has a live conversation. In a shared clone, one agent's commit can include a working sibling's files, and those stay with the sibling. Leases taken with `mora agent claim` stay until released or until their `--for` time ends.
- **pre-commit, run by an agent**: git hooks send the agent id. If the hub knows that agent, the check warns about staged files another agent in the clone holds, the files a `git add -A` would sweep up. A person's terminal is unknown to the hub and acts for the developer, so it gets no such warning.
- **pre-push**: marks those records as pushed (best effort) and warns about outgoing files held by others.

### 8. Session end, leave, kick
- **SessionEnd** (Codex allows 1–3 s, so fire-and-forget with a 1 s timeout; Cursor's is fire-and-forget too) detaches the session.
- After a **grace period** (~2 min, for resume or a second window), each lease with no live session:
  - not edited → **free**;
  - edited and uncommitted → **parked**. It stays held by the guest, with a parked TTL of about 4 h.
- **SubagentStop never releases.**
- Parked clears on the owner's commit, a revert reported by git status, a release, leave, kick, the host's `mora unlock`, or the parked TTL. A change record "uncommitted in Alice's clone" is written when needed.
- **`mora leave` / host `mora kick`**: release everything (records for edited files) and revoke the token.
- **`mora unlock <path>`** (host): unstick one lease.

### 9. Hub restart, shutdown, sleep
- **Shutdown**: a best-effort session-ended event. Later calls get `410 {epoch_ended}`. The CLI caches an "ended" marker so hooks stop calling, then fails open with "session ended; re-join".
- **Restart = new epoch**; old tokens get "rejoin". On rejoin, the CLI **rehydrates**: it re-claims, per path, its dirty files plus the offline list. Two guests rehydrating the same file → `CONFLICT_DETECTED`.
- **Host sleep**: wall-clock deadlines mean leases expire on wake; edited ones park. Guests fail open while the host is gone.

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
- The briefing and `check_workspace_intents` list **unmerged changes on other branches** that touch files you hold or plan to edit. This is information only.

**Edge cases**
- **Rebase, amend, force-push**: the commit ids change, so the blob is compared first and ancestry second. A mismatch can only cause a false warning.
- **Squash merge**: the original commit never lands in the integration branch. A blob match on `origin/<integration>:<path>` settles the record; otherwise the record TTL does.
- **Switching branches mid-session**: hooks report the new branch. Leases follow the developer and their branch field updates. Dirty files carried across the checkout stay leased.
- **Detached HEAD** (bisect, reviewing a PR): the branch is recorded as `detached@<short-sha>` and treated as its own branch.
- **One developer, two worktrees on different branches**: same owner, so no lease conflict between them. Warning about it comes later.
- **Someone on an unrelated line** (a `release/1.2` hotfix while the session targets `main`): in the MVP, run a separate session for that line. Per-line lease scopes come later.
- **File-level coarseness**: two branches editing different functions of one file would merge cleanly. Records of changed line ranges (never content) come later.

## Command line

People don't claim or release by hand: their agents do, through MCP tools and hooks. The people's commands cover setup, monitoring and management. The coordination operations stay reachable from the terminal under `mora agent`, hidden from the main help, for agents that only have a shell and for scripts. MCP tools and these commands call **the same internal operations** over the same `/v1` JSON endpoints, so the two paths can't drift apart.

| Group | Command | Does |
|---|---|---|
| Setup | `mora init` | Guided setup modelled on `npm create vite`: host or join, name, agents (arrow keys and space), cross-branch mode; then runs `host` or `join`. Falls back to numbered prompts when input isn't a terminal. |
| | `mora host [--listen IP] [--port N] [--cross-branch deny\|warn] [--integration main]` | Starts the hub as a detached background process and returns once it listens, with the invite printed and agents wired. The hub's output goes to `~/.mora/hubs/<clone>.log`; `mora watch` follows activity and `mora end` ends the session. `--foreground` runs it in the terminal until Ctrl+C. |
| | `mora join <link> [--name N] [--agents claude,codex,cursor\|none]`, `mora leave` | Join or leave |
| | `mora install <claude\|codex\|cursor\|git>`, `mora uninstall …` | Wire or unwire one integration without re-joining |
| | `mora instructions` | Prints the protocol text for agents that only have a shell |
| Monitoring | `mora status [--mine] [--watch]` | Board: leases, holder, branch, age, intent, plans, recent changes |
| | `mora watch` | Live event feed in the terminal (polls `/v1/feed`) |
| | `mora log [path]` | Change records for one file or the whole session |
| | `mora doctor`, `mora whoami`, `mora version` | Checks every link in the chain (PATH, hub, version, hooks, git hooks); identity |
| Management (host) | `mora invite [--expires 2h] [--uses 5]`, `mora invite --revoke ID` | New or revoked invite links |
| | `mora kick <name>`, `mora unlock <paths>`, `mora end` | Remove a guest, free files whoever holds them (a parked lease, a crashed agent), end the session |
| Agents (hidden) | `mora agent claim <paths> --intent "…" [--for 1h]` | All-or-nothing claim. `--for` holds it without agent activity (capped at max age); re-running renews |
| | `mora agent release <paths\|--all> [--summary "…"]` | Release with a summary |
| | `mora agent plan <paths> --summary "…"`, `mora agent check <paths>` | Announce a plan; dry run with stale-base warnings |
| Internal | `mora hook <agent> <event>`, `mora git <hook>`, `mora mcp` | Called by agent hooks and git hooks; the stdio MCP server that `.mcp.json` starts |

**Conventions**
- Runs from anywhere inside the clone; the session is found by repo fingerprint. Paths may be relative to the working directory or absolute, and go through the same normalizer as the hooks.
- Human output by default: aligned tables, colour only on a TTY, `NO_COLOR` respected. `--json` gives a versioned, stable shape for scripts and agents.
- Warnings go to stderr so stdout stays parseable.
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
| free | claim_scope, pre-edit auto-claim, shell-diff auto-claim, rehydrate | held | `LOCK_ACQUIRED` |
| held | owner claim, pre/post-edit, shell-diff | held (renewed, session attached, maybe edited) | — |
| held | git-status report shows the file clean | held (not edited) | — |
| held | release_scope | free | change record; `LOCK_RELEASED`; waiter notices |
| held, not edited | active TTL, max age, grace after last session ends, kick | free | `LEASE_EXPIRED` |
| held, edited | same triggers | parked | change record "uncommitted"; `LEASE_PARKED` |
| parked | owner commit or revert, release, leave, kick, host unlock, parked TTL | free | change record; event; waiter notices |
| any | host `mora unlock` | free | event |
| all | hub restart | gone | rehydrate on rejoin |

**Defaults** (host-configurable): active TTL 15 min of inactivity, max age 4 h, grace 2 min, parked TTL 4 h.

In `warn` mode a path can carry one co-lease per branch; each co-lease moves through this table on its own. The all-or-nothing rule for a multi-path claim still applies per call.

**Caps**: leases per guest, paths per call, text lengths, guests, and the ring buffer with a **per-guest event quota** so one guest can't flush it. Expiry is checked inside every operation (`deadline <= now`); the sweeper only emits events.

## Hub API (JSON; `/v1`; bearer auth except join)
- `POST /mcp`: 4 tools via `github.com/modelcontextprotocol/go-sdk`, with `Stateless: true` and `JSONResponse: true`.
- `POST /v1/{claim|release|plan|check}`, `GET /v1/log`: `mora agent`'s side of the same operations as the MCP tools; `release` with `force` is the host's `mora unlock`.
- `POST /v1/join`
- `POST /v1/hook/{session-start|prompt|pre-edit|post-edit|shell-diff|stop|session-end}`
- `POST /v1/git/{commit|pre-commit|pre-push}`
- `GET /v1/feed?after=<seq>`, `GET /v1/status` (shows **unprotected** sessions: guests whose agents never sent a hook)
- `POST /v1/admin/{kick|release|revoke-invite|end|config}` (loopback + admin token)
- **All endpoints**: size-limited bodies, unknown fields rejected, `Origin` validated, protocol version in a header. A mismatch returns `upgrade_required`, which the CLI treats as fail open plus a message.

## Races and how they're handled
- **Concurrent claims, including overlapping multi-path claims**: one mutex with all-or-nothing, so the first wins whole and the other gets nothing. No I/O under the lock.
- **Hold-and-want stalemate**: there is no blocking, so there is no deadlock. Waiters get notified on release. A denial cycle emits `CONFLICT_DETECTED(stalemate)` with a deterministic tie-break: the newer lease yields.
- **TOCTOU between the gate and the write**: the lease stays held for its TTL, and post-edit re-checks ownership.
- **Expiry racing release and re-grant**: release is compare-and-delete on the lease id. A late release still writes the change record and notifies the new holder.
- **Parallel tool calls and subagents in one session**: Claude Code runs matching hooks in parallel. Same owner means re-entrant grants; `agent_id` is metadata.
- **Two windows of the same developer**: each window is its own agent, so one window's files are denied to the other, and its release reaches the waiting window as a notice. Per-session attachment plus a grace period prevents one window's end from freeing the other's leases. When a window's last conversation ends, the leases it claimed but never edited end too. Edited leases park and pass to the developer's next agent.
- **Stalemates** are detected per agent: a developer's window waiting on a teammate's file while another of their windows holds what the teammate wants is no cycle.
- **Lost response, then retry**: claims are re-entrant and releases idempotent.
- **Lost or overflowing notices**: per-channel cursors and a gap marker. Lease state stays authoritative.
- **Cursor sessionStart racing the first tool call**: lazy registration.

## Edge cases
- **Renames**: claim source and destination together. **Deletes**: claimed and recorded. **New files**: lease the not-yet-existing path.
- **Worktrees and second clones of one developer**: same owner, with the worktree recorded. Warn or deny across worktrees comes later.
- **Sibling-file collisions** (e.g. migration numbering) and folder or glob leases: later. `broadcast_plan` covers directory intent for now.
- **Wrong repo or fork**: fingerprint mismatch makes the hook a no-op.
- **Hostile or buggy guest**: caps, rate limits, unique host-assigned names, kick and force-release. A fake sha only affects warnings.
- **Prompt injection** (intent, summary, branch and path text): cap lengths, strip control, ANSI, bidi and zero-width characters, present quoted as "untrusted, from <guest>". Deny reasons quote capped excerpts.
- **Plain HTTP on the LAN**: tokens are session-scoped and revocable; recommend a VPN. TLS arrives with remote mode later.
- **Host IP change**: the invite breaks and guests re-join (rehydrate). `host` warns on an interface change.
- **Hooks missing or untrusted** (Codex `/hooks`): the session shows as unprotected to everyone. `join` runs its self-test.
- **Cursor background agents** (`is_background_agent`): warn that they're not covered (later).
- **Committed hooks on a machine without the binary**: the agent shows a hook error. Document installing the binary.

## Go layout (one module, one binary)
- `cmd/mora/`: subcommand dispatch for everything in the command table.
- `internal/cli/`: human and `--json` rendering, exit codes, TTY and `NO_COLOR` handling.
- `internal/state/`: leases, plans, change records, waiters, cursors, ring buffer; injected clock.
- `internal/hub/`: `net/http`, auth, MCP tools, JSON endpoints, the mutex around `state`, the sweeper.
- `internal/client/`: hub client with timeouts, fail-open, circuit breaker, offline list, session file.
- `internal/gitx/`: root and fingerprint, path normalization, snapshot diffs, blob and ancestor checks, git hook install and chaining.
- `internal/adapters/{claude,codex,cursor}/`: payload → paths, verdict rendering, config install and uninstall.
- `internal/lanaddr/`: interface selection.

## Phases
0. **Spike (~1 day)**: a log-only `mora hook` captures real payloads from all three agents as golden fixtures. Pin:
   - Cursor's Write/Delete path field, and whether `preToolUse` fires for edits;
   - Codex's patch format and its behavior on non-2 exits;
   - whether `MultiEdit` exists;
   - the go-sdk version and which spec revisions it negotiates with each client.
1. **Done.** `internal/state` plus table tests: every state-machine row and race (fake clock).
2. **Done.** Hub + `host`/`join` + MCP tools and their CLI twins (`status`, `claim`, `release`, `plan`, `check`, `log`, `watch`, `whoami`); `gitx`, `client`, the Claude Code adapter.
3. **Done.** Codex and Cursor adapters, git hooks, shell-diff, park and rehydrate, admin commands, `doctor`, and the guided `mora init`.

Phase 0 is still open: the adapters read several candidate fields where vendor docs are vague, until real payloads are captured.

Decisions made while building:
- The repo fingerprint is the root commit(s) only. Including the origin URL would refuse two local clones of one repo.
- The host's terminal reads the feed in-process, so it keeps showing events up to the moment the session ends.

## Verification
- `go test ./...` runs the state tables plus concurrency tests (many goroutines against one hub; assert one holder per path and no partial claims). `-race` isn't available on the Windows box (no cgo), so run it in WSL.
- Adapter tests replay the Phase 0 golden payloads and compare the rendered output byte for byte.
- CLI tests: golden files for human and `--json` output, plus an exit-code table per command (granted 0, denied 3, hub down 4, not joined 5).
- **CLI-only end-to-end in CI**: two `mora join --no-agents` guests against one `mora host`, scripted through claim, deny, release with summary, `check` warnings, `log` and `kick`. This exercises the whole lease protocol without any agent installed.
- An in-process `httptest` integration test runs with two simulated guests, driving MCP through the go-sdk client. It covers: join, claim, deny plus waiter notice, auto-claim, shell-diff conflict, post-edit lost-lease conflict, park on session end, release by commit, late release after re-grant, restart and rehydrate.
- **Manual end-to-end**:
  1. Host on Windows; a guest on a second LAN machine or a WSL clone.
  2. Claude Code and Codex ask to edit the same file. The second is denied with the holder's intent.
  3. Release with a summary; the waiter sees the notice on its next prompt.
  4. Commit without pushing, then edit from the other side: the stale-base warning appears.
  5. Kill the hub: both sides fail open with the warning.
  6. Re-host and re-join: the rehydrate conflict is reported.
