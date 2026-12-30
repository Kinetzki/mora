# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Status

Everything in the approved plan is built and tested:
- the lease state machine;
- the hub (HTTP API + MCP);
- the `mora` CLI, including the guided `mora init`;
- git integration;
- Claude Code, Codex and Cursor adapters.

What's still open:
- **Phase 0**: capturing real hook payloads to pin fields the agents' docs leave vague (marked "verify" in `internal/adapters`). Claude Code is captured except for `session_id` across `compact`. Cursor's fields were read from its source, not captured. Codex is untested, and what Codex and Cursor send from a subagent is unknown.

[docs/flow.md](docs/flow.md#planned) lists five more things that are decided but not built, such as a blocking pre-commit and a self-test when joining. [docs/design/next-features.md](docs/design/next-features.md) is an agreed design with two more: a release workflow and freeing files on commit (its slices B1 and B2). The rest of it is built: starting a session again once the files it waits for are free (B3 and B4, dropped at first, then asked for by the user) and messages between sessions (B5). So is all of [docs/design/session-roles.md](docs/design/session-roles.md).

The full runtime design is [docs/flow.md](docs/flow.md); the user guide is [README.md](README.md). Update flow.md when behaviour changes.

Decisions the user has made, so don't relitigate them:
- **Name:** **mora**: the binary, module path, `~/.mora` and `MORA_HOME`. It was vibe / vibe-team, which clashes with Mistral's Vibe CLI (`vibe`, `~/.vibe`, `VIBE_HOME`). `internal/adapters` still recognises what vibe wrote (`legacyName`: hooks, MCP servers, the Codex section, git hooks and `.pre-vibe`), so a reinstall replaces it; keep that.
- **Session model:** one developer **hosts**, teammates join by link, **LAN only**.
- **Storage and language:** **in-memory** state with no Redis or other service, written in **Go**. A copy on the host's disk lets a session survive a restart, a crash or a reboot; only `mora end` ends it.
- **Hub down:** hooks **fail open** with a warning; explicit CLI commands report the outage instead.
- **Free files:** an edit to a free file is **auto-claimed**.
- **Stale base:** a teammate's change missing from your clone gets a **warning, never a block**.
- **Cross-branch edits:** the **host picks `deny` (default) or `warn`**; the same branch always denies.
- **Kick:** `mora kick` also **revokes every open invite**, or the link the guest joined with would let them back in. The host makes a new one with `mora invite`.
- **People's CLI is setup, monitoring and management** (init, host, join, status, role, turn, tell, watch, log, doctor, install; host: invite, kick, unlock, restart, end). Agents use `mora turn` too. Agents claim and release through MCP and hooks. The same operations live under the hidden `mora agent task|claim|wait|release|plan|check|message|inbox`, for agents that only have a shell; exit codes are fixed and `--json` is available. `mora agent role|listen` is for sessions with a role, which such agents can't have.
- **Shared files never lock.** Lockfiles and generated files (`state.DefaultShared`), plus the `shared` patterns of a committed `.mora.json`. Teammates are told of changes; nobody is denied. The host's copy decides for everyone, read once when hosting.
- **Claims never wait.** `mora agent wait` polls until nothing blocks the files, for an agent's background shell. It claims and renews nothing. With `--committed` it goes on until nobody has uncommitted changes in them: the user's own sessions share the clone, so a parked file is free to them and may still be half done.
- **A session that waits for a file can start again by itself** when the file is free, in Claude Code only, if its user chose that for the clone (`mora init` asks with "Go on by itself" preselected; `--claude-wake`). Without a choice it is off: such a turn uses the user's tokens with nobody there to watch it. One start per denial, and one session after another. Only files do that; a message still starts nobody without a role.
- **A finished session keeps no files.** Two minutes (`Grace`) after a turn ends with nothing of it still running, mora lets go of that agent's files. Unchanged and committed ones are free. Uncommitted ones are parked: free for its user's own sessions, which share the clone, and blocked for teammates until a commit.
- **The holder's agent is asked for its file** automatically, once per wait, with the waiter's intent or task. It decides itself when to release.
- **Sessions can leave each other a message** of up to 2,000 characters, for a named session, a role or whoever holds a file. It wakes nobody but a session with a role. An agent may answer one or release a file on its own, and asks its user before anything else. **How many are sent is not limited**: the user had the cap of 20 in 30 minutes removed, because it stopped normal work. Only unread ones are capped.
- **Sessions take turns on what isn't a file** (`mora turn`): a build, a test run, an open editor. They had written lock scripts of their own, which waited for themselves. A command never fails because of mora: with no session or no hub it just runs.
- **The user can speak to all their sessions at once** (`mora tell`), and they follow it like a prompt. An agent can't use it, because sessions don't take each other's word for the user's consent.
- **A session can have a role** (test runner, researcher, anything) when its user asks it to.
  - It starts by itself on what its user's *own* sessions ask, and with `watch` on what they finish (10 starts in 30 minutes at most), and does that without asking. In Claude Code only.
  - A teammate's request never starts it and stays out of the turns it started itself: it waits for its user.
  - A role can be read-only. Only the user lifts that: with a new conversation, or `mora role drop` in their own terminal.
  - mora changes no permission settings. The user allows `mora agent listen` and the role's commands.
- **`mora init`:** an interactive setup modelled on `npm create vite`.
- **One session, one task.** Parallel work runs across agent sessions, not inside one. Each running agent declares its task with `start_task` (`mora agent task`); tasks inform and never block.
- **Subagents read, they don't write.** In a session, the pre-edit hook denies an edit that comes from a subagent. Spawning one for reading is fine, so the `Agent` tool itself is not blocked.
- **Rule files in the clone.** Install writes mora's rules where each agent reads standing instructions: every task goes through mora (start it, claim, release), and one task per session. This replaces the earlier "no instruction files in the repo": the SessionStart briefing arrives too late for a session with no hub, and only after the agent has planned its split.
- **Claude Code's MCP is a choice** (`mora init`, `--claude-mcp`). `project` (default) puts a secret-free `mora mcp` entry in `.mcp.json`. `local` runs `claude mcp add --scope local` with the URL and token.

## Commands

The primary dev machine is Windows with Go 1.26 and no C toolchain, so `-race` fails there; run race tests under WSL or Linux.

```
go build ./...
go install ./cmd/mora                                       # puts mora on PATH (agent/git hooks need it there)
go install -ldflags "-X mora/internal/cli.Version=dev-$(Get-Date -Format yyyy-MM-dd.HHmm)" ./cmd/mora   # PowerShell: stamps the build so `mora version` shows it
go vet ./...
go test ./...
go test -run '^TestEndToEnd$' ./internal/cli                # one test
gofmt -l .                                                  # must print nothing
go test -run '^$' -fuzz '^FuzzStateInvariants$' -fuzztime 60s ./internal/state   # one fuzz target at a time
```

- **`TestEndToEnd`** (`internal/cli/e2e_test.go`) runs a real host in-process plus three clones, each with its own `MORA_HOME`, through join, claims, hooks, shared files, waiting, messages, commits, `init`, kick and end. Extend it when you add a user-facing flow.
- **`internal/cli/resilience_test.go`** covers what goes wrong around a session: an unreachable hub, a failing shell command, a resumed conversation, an odd path, work in progress when hosting.
- **`runSimulation`** (`internal/state/invariants_test.go`) drives random operation sequences and checks the state machine's guarantees after every step. When you add a state operation, add it to `runSimulation`; when you add a guarantee, add it to `invariantViolation`.

## Architecture

```
 cmd/mora ──> internal/cli ──┬─> internal/hub ──> internal/state (pure, one mutex in hub)
   (host runs the hub        ├─> internal/client (HTTP + per-clone session file)
    in-process)              ├─> internal/gitx (git commands, path canonicalization)
                             ├─> internal/adapters (per-agent hook parse/render + config install)
                             ├─> internal/agentproc (which running agent a hook or mora mcp works for)
                             └─> internal/lanaddr
 internal/api: the JSON contract between hub and clients
 internal/pathkey, internal/textsafe: boundary validation used by state and hub
```

- **Two ways in, one set of operations.** MCP tools (`internal/hub/mcptools.go`) and the `/v1` JSON endpoints (`handlers.go`, `hooks.go`) call the same state operations.
  - **Identity** comes only from the bearer token. MCP runs stateless with JSON responses, and tool handlers read the guest from `req.Extra.TokenInfo.UserID`.
  - **Which running agent** comes from the `Mora-Agent` header, sent by hooks and `mora mcp` and ignored when malformed.
    - `internal/agentproc` computes it as the nearest ancestor process that isn't a shell: `<program>:<pid>:<start>`.
    - `mora mcp` also sends `Mora-Branch`, since MCP calls carry no branch.
  - **Which work tree** comes from the `Mora-Tree` header: a linked git worktree inside the clone, as its path there. Without it, a call is about the clone itself.
    - A file has one path, and so one lease, in all of them ([docs/flow.md](docs/flow.md#git-worktrees)). `place` (`internal/cli/trees.go`) is one of them on the client; send hook events through `place.post`.
    - `treeOf` fails a call whose header it can't read. Taken for the clone, the call could free what is still changed there.
    - A linked tree's snapshot says that it is complete in `Mora-Complete`, never in the body: an older hub would take the list for the clone's.
    - A shell diff sees the whole clone, so its agent is credited only when no other of the developer's was at work while the command ran (`ReportFound`). The `Mora-Ran` header says how long that was.
    - `callingAgent` drops an agent the hub has never heard from. So a command in a person's terminal acts for the developer, and that alone tells `mora role drop` from an agent lifting its own read-only role.
  - **New operations get a new route.** `decode` refuses unknown fields, so a new field on an existing request breaks against an older hub. `/v1/wait` is separate from `/v1/claim` for that reason. What describes the caller goes in a header, which an older hub ignores.
  - **A denial says how the agent hears that the file is free** (`denyReason`), and nothing else may. Only with `Mora-Wakes: 1` does it promise to start the session again; a promise to an agent that nobody starts would leave it idle for good. The board tells who only reads that a file is held to claim it, because reading puts nobody in line.
  - **What is said only once** (`h.saidOnce`: who waits for a file, and messages) goes only into replies the main conversation reads. `shell-diff` leaves it out because a subagent's shell command triggers it too, and so does the `post-edit` without a session that `rehydrate` sends. At session start it comes before the board: the adapters cut a long text at the end.
  - **Teammates' messages for a session with a role** go only into a reply to a prompt its user typed, or a session start that isn't a compaction (`userHere` in `h.inbox`). A new place that hands out messages passes false. The hook marks a prompt that no user typed (`notTyped` in `claude.go`) with `Source: api.SourceWake`.
  - **`protocolText` is full** (see the limit below). What a session with a role must know is said in the reply that gives it the role (`roleText`) and again in the briefing.
  - **Agents rarely look at the board by themselves.** So what the others work on goes into replies they read anyway: `start_task`, session start, and a prompt after someone started another task (`promptNews`). Whatever else a session has to know about the others belongs there too.
  - **The briefing has to stay under 10,000 characters** (see the limits below), or a session that starts learns nothing about the others. `board.go` lists files by session and names at most `briefFiles` of them, and what the others do comes before what the reader holds. `TestABusyBoardStillReachesASessionThatStarts` holds it to that.
  - **News leaves out what the same reply shows** (`NoticeQuery.Except`, `onBoard`). The cursor moves past those events, so name only kinds the reply really covers.
  - **The tools every task needs are loaded from the start** (`everyTask`). `check_workspace_intents` is marked read-only, because plan mode refuses every other MCP tool. Never mark one that changes something.
  - **Commands in agent text** go through `shellWord`: file names come from the repository, and the agent pastes the command into a shell.
  - **Locking:** handlers run with `h.mu` held. Request bodies are read before locking, and nothing under the lock does I/O.
  - **`mora mcp`** (`internal/cli/mcp_cmd.go`) is a stdio proxy.
    - It builds its server with `hub.NewMCPServer`, the same declaration the hub serves, and forwards each call with the session's token.
    - It finds the clone via `CLAUDE_PROJECT_DIR`, else cwd, and re-reads the session file on every call.
    - "Invalid params" from the hub means it has no such tool, because the arguments were checked here already. The agent is told that the host's mora is older.
    - Stdout is the protocol: nothing else may print there.
- **Paths.**
  - Clients send repo-relative paths. `gitx.Repo.Rel` canonicalizes symlinks, 8.3 short names and on-disk case. On Windows it maps `/mnt/c/…` (WSL) and `/c/…` (Git Bash) to the drive, and puts any other rooted path without a drive letter on cwd's drive: Go doesn't call those absolute, and joining them to cwd would lease a file that doesn't exist.
  - Junctions are not resolved (Go's `EvalSymlinks` leaves them, and resolving them through the final path name would also rewrite `subst` and mapped drives). A clone opened through a junction has its own session file name.
  - `Repo.Locate` finds the work tree a file is in, and its path there. It reads `.git` files and starts no git, because hooks run at every edit. `Rel` is the same without the work tree. `plainName` undoes the names Windows has for a file besides its path; a new one belongs there.
  - The hub re-validates with `pathkey.Parse` and can relativize absolute paths agents send, using the guest's clone root recorded at join. `pathkey` rejects control characters and invisible ones (Unicode Cf, Zl, Zp, U+FFFD): path text reaches other agents' context.
- **`.mora.json`** (`internal/cli/repo_config.go`) is read by `mora host` only, before it starts a hub, and strictly: an ignored typo would lock files the team believes are shared. `pathkey.Patterns` matches folded keys, never the text a client sent.
- **Session files.**
  - `~/.mora/sessions/<hash of clone root>.json`, or `$MORA_HOME` instead of `~/.mora`.
  - They hold the token and the circuit-breaker timestamp.
  - Files edited while the hub is unreachable go in `<hash>.offline` beside it, append-only: parallel tool calls run their hooks at once, and saving a list in the session file dropped each other's entries. `replayOffline` reports them for the developer (no agent id), so one window doesn't end up holding another's files.
  - `client.Find` walks up directories with stat calls only, so `mora hook` exits fast outside a session. The hook passes its cwd through `gitx.Canonical` first (also stat calls only), because the file is named after the canonical root.
  - Hooks and git hooks save with `Session.Update`, which writes nothing when the file was removed or holds another token by now. `Save` is for join, leave and end.
- **Hooks (`internal/cli/hook_cmd.go`).**
  - They exit 0 on every failure (fail open), because agents treat other exit codes as allow anyway. The exception is 2, which blocks (and starts the session, from the hook that waits), and 2 is what a Go panic exits with: `runHook` recovers and exits 0.
  - Allowed edits never emit `permissionDecision: "allow"`, because that would bypass the user's own permission prompts.
  - Shell edits are found by diffing `git status` snapshots taken before and after the shell tool. A snapshot keeps a content hash per file: going by time alone would report files `git stash` rewrote unchanged, and going by the list alone missed files that were already modified.
  - Only a hook whose output the agent reads may record that the session ended (`heard` in `call`). Stop and SessionEnd aren't.
  - **Stop says when a turn is finished** (`Source: api.SourceFinished`): Claude Code lists nothing in `background_tasks` but `mora agent listen`. Codex and Cursor turns always are. It is said this way round so that a mix of versions falls back to the 15 idle minutes instead of letting files go under an agent that still waits for its own work.
  - **`mora agent listen`** (`listen_cmd.go`) isn't a hook, but the agent is started because it ends, so every way it ends says what to do next. Before each question it checks that its agent still runs (`agentproc.Alive`): a leftover command would take a message nobody then reads. An outage counts from the first failed question, because the machine may have slept since the last answer.
  - **`mora hook claude wake`** (`wake_hook.go`) is a second `Stop` hook, installed only where the user chose it (`ClaudeWakes` reads the choice back from the hooks). With `asyncRewake` it runs on after the turn, and its exit code 2 starts the next one with what it wrote to stderr.
    - Every turn leaves one, so it must end by itself: at once when its agent waits for nothing, when a newer one asks, when its agent's process is gone (`AgentAlive`; Claude Code doesn't end it when it is killed), and after a minute when it never got an answer (`wakeTries`). Once it has a ticket, an outage doesn't end it: nothing else would start that session.
    - `staysOpen` keeps headless runs out, which would wait for it before they exit.
    - What it prints quotes nobody but the agent itself (`wakeText`), because nobody may be there to see what the agent does with it.
  - When `git status` fails, the Stop hook sends no snapshot. An empty list means "everything was reverted" to the hub, which would free parked leases.
  - The hub answers `stop` with the work trees it holds files for (`ChangedTrees`), and `lookElsewhere` reports the ones the turn didn't end in. It sends no agent and no session: with one, it would count as at work again. Git runs only in a work tree the client itself finds (`changesIn`), because the name comes from the hub.
  - **`reportCommit`** (`git_cmd.go`) sends a commit in batches of `maxHookPaths`, up to `maxCommitFiles`. A merge lists only what differs from each parent, so after one it also sends what is still modified, as a `stop` without a `Source`, which ends no turn.
  - **Fetch, never pull** (`internal/cli/stale.go`): when a teammate's commit for a file isn't in the clone, the hook fetches that one branch (validated name, 2 s, once per commit per 30 s) so the warning can say "pull" or "not pushed yet" for certain. Never add an automatic pull: it would change files under a running agent.
  - **Subagent edits** are denied in `preEdit` before any hub call, when the payload has Claude Code's `agent_id` and names a path mora would lease. Nothing is claimed for the parent. Only `Claude.Parse` sets `Input.Subagent`: a field Codex sent on every call would block every edit. A subagent's shell edit is reported as usual, with a warning in front.
  - SessionStart passes the payload's `source` to the hub, which uses it to decide whether the agent's task carries over.
  - Hook command strings (`mora hook <agent> <event>`) must never change: Codex re-asks for trust when they do. They changed once, from `vibe hook`, with the rename. A new event gets a new string (`post-shell-failed`); `adapters.HooksCurrent` tells `mora doctor` when a clone's wiring lacks one.
- **Repo fingerprint = root commit(s) only.** Including the origin URL would refuse two local clones of one repo.
- **mora's git commands** (`gitx.runTimeout`) run with `GIT_OPTIONAL_LOCKS=0` and all prompts off. They run beside the user's and the agent's git, and must not take the index lock or open a window. Tests raise their time limits in an `init` (`gitx.Timeout`, `hookFetchTimeout`), or a busy machine fails them.
- **Git hooks** go in `repo.HooksDir()` (`git rev-parse --git-path hooks`), never `<git dir>/hooks`: a linked worktree's git dir is `.git/worktrees/<name>`, and git doesn't run hooks from there. `mora git …` skips the hub while the circuit breaker is open and opens it when the hub is unreachable.
- **Agent config writes (`internal/adapters/files.go`).**
  - `writeFile` writes a temp file beside the target, makes it owner-only and renames it over the target, following a symlink to its target first.
  - A `.mora-bak` backup is made once, and only of a file with none of mora's entries in it (`ownMarks`).
  - JSON is read with `UseNumber` and written without HTML escaping; hook groups that hold none of mora's hooks are left as they were.
  - **Where a session finds its configs** is `wiringIn` (`internal/cli/integrations.go`): the work tree it is opened in, but Claude Code's local settings are the clone's in all of them, except on Windows. Use it for whatever reads or writes wiring.
  - `managedBlock.find` gives an end marker the nearest begin marker before it. A bad merge can lose either one, and what follows a lone begin marker can be the team's text.
  - **Rule files** (`rules.go`): `ruleText` is one static text for every agent and clone, so committed copies never differ. `.claude/rules/mora.md` and `.cursor/rules/mora.mdc` are mora's whole; `AGENTS.md` gets a block between markers through `managedBlock`, which Codex's `config.toml` section uses too. Everything mora writes there carries `ruleMark`, which is how uninstall knows a file is mora's and why a reinstall makes no backup.
  - `adapters.Managed` names the files mora writes inside a clone. `rehydrate` (on host and join) skips them, or every rejoin would claim them and the second teammate would get conflicts.
- **The hub runs in the background** (`internal/cli/hub_background.go`).
  - `mora host` validates, then starts a detached copy of itself as `mora host --foreground --ready-file <f>`. On Windows that's `CREATE_NEW_PROCESS_GROUP | CREATE_NO_WINDOW`, so child git and claude commands don't flash windows; elsewhere it's `Setsid`.
  - The child runs in the clone's root (a Windows process's working directory can't be deleted) and writes `hostInfo` to the ready file once it listens. The parent then prints the banner and wires agents.
  - If the parent gives up (30 s, or Ctrl+C), it kills the child, so no hub comes up later unannounced.
  - Tests inject `Env.StartHub` or pass `--foreground`; never spawn the test binary.
  - Several hubs run side by side, one per clone. `hubListeners` moves on from the default port when it is taken, never from one given with `--port`. So a dead hub's port may belong to another project's hub, which answers 401.
  - `mora end` clears the session of a hub that died, but only when nothing listens on its port (and the request wasn't cancelled) or a hub there doesn't know the token. A slow hub must keep its session file, or nothing could stop it.
- **Colour.** Use `env.out()` / `env.errs()` (`style.go`). They are off unless that stream is a terminal that takes escape codes and `NO_COLOR`/`TERM=dumb` are unset.
  - `terminalOutput` turns on escape codes in Windows consoles and reports whether that worked; a console that can't counts as plain, like a pipe.
  - Tables use `printTable`, which aligns by plain-text width; `text/tabwriter` counts escape codes and misaligns.
  - `mora init`'s menus follow `NO_COLOR` too, and never rely on colour alone: a pointer marks the cursor row, and a default shows after the caret.

- **A hub that goes on** (`internal/state/saved.go`, `internal/hub/save.go`, `internal/cli/saved_session.go`).
  - A new field in the state has to be saved, or listed in `TestEverythingIsSaved` with why not. Raise `savedFormat` when an older mora would misread the file.
  - `mora restart` waits for `HandedOver` in the file, not only until the old hub stops listening: it writes its last changes after that.
  - The host's token comes from the clone's session file, since only its hash is saved. It is replaced only when that file is lost, or the host's running commands would be locked out.
  - Windows refuses to replace or delete a file while someone reads it, and to read one that is being replaced. `client.ReplaceFile`, `client.RemoveFile` and the reading of session files try again (`onceFree`). A plain `os.Remove` left a dead session's file behind for good when a hook was reading it.

### Rules `internal/state` enforces

1. **Claims.** A claim is all-or-nothing and never waits.
   - Blocked paths come back `denied`, the rest `skipped`.
   - The denied caller becomes a waiter and gets `FILE_AVAILABLE` once nothing blocks it, even if a co-lease on another branch remains.
   - A hold-and-want cycle is reported once, and the newer lease yields. `PathResult.Yield` marks the caller that has to, which ends its `mora agent wait`.
   - Dry runs (`mora agent check`, pre-commit checks) ignore the lease limit. One with `Wait` also makes the caller a waiter, or keeps it one.
   - `TakeWanted` gives the holding agent each new wait once, and once more when the file is parked (`Want.Left`): what helps then is a commit. It reads leases and waiters, not the feed, so a file released meanwhile isn't asked for; `Notices` skips `FILE_WANTED`.
2. **Ownership.** The owner is the guest. Agent sessions attach to leases.
   - `Lease.Instance` records which of the guest's running agents holds it (`InstanceID`; "" = the developer).
   - Another live agent of the same guest is blocked on every branch, because they share a clone.
   - The developer (CLI, git hooks) is never blocked by their own agents.
   - **A change nobody reports as their own** (`found.go`: shell diffs, rehydrate, offline replay) is credited to an agent only when no other can have made it, and never to one with a read-only role. Else it is parked with no `Instance`, and the conversation whose command ran is asked once per file (`Lease.Sessions` keeps who was). Never list such a file as the reader's own, and never let `All` release it: sessions released each other's work that way, with the wrong summary.
   - A developer-level or parked lease passes to the first agent that touches it. An agent that takes what another one left is warned to keep the changes in it. A parked lease the developer picks up forgets the agent that left.
   - A conversation that resumes in a new process takes its old agent's leases, task, role, waits and unread messages along (`ResumeSession`, at session-start only), unless that agent has another live conversation.
   - A change found in a file another agent holds doesn't attach the session to its lease.
   - An agent can't release a lease another of the guest's agents holds.
   - Waiters are per agent, so a stalemate needs the same two agents waiting on each other.
   - Notices skip only the reader's own actions, so windows hear each other.
   - After a session ends or finishes its turn there is a grace period. Then an untouched lease is freed and an edited one is parked.
   - Leases that end together make one event per agent and outcome (`lapse`), not one per file: a session can leave hundreds.
   - CLI leases hold for `--for` and ignore sessions and commits.
3. **Renewal.** Renewal is per agent, never past `MaxAge`.
   - Any hook call but session-start and session-end that names an agent or a session, and any MCP call except `check_workspace_intents`, runs `AgentActive`. That renews every non-parked lease of that agent, so a long task keeps its early files: leases with its instance, and leases with no instance (their hook couldn't tell) that its session is attached to.
   - `check_workspace_intents` doesn't renew, so an agent stuck polling lets go.
   - `EndTurn` marks a conversation as resting until its next `AgentActive`. A lease whose conversations all rest (`lastAtWork`) never lasts longer than `Grace`, whoever renews it. A call that names no conversation (MCP) wakes the agent's only when none of them is at work.
   - `TakeLetGo` tells a conversation once what it lost that way. It still believes it holds the files, and nothing checks its shell beforehand.
4. **Commit release.** A commit frees parked leases, and agent leases whose agent isn't live (`agentLive`: a live session on the lease, or a live conversation of its instance). One agent's `git add -A` must not take a working sibling's files. Git hooks send the agent id, and the hub uses it only for agents it already knows, so a person's terminal acts for the developer. The pre-commit check then warns about a sibling's files. A commit of many files comes in several calls, which `finish` puts together again.
5. **Parking.** A parked lease (edited, no agent working on it) blocks teammates on every branch, and never its owner's own agents. It ends on commit, a revert seen in a snapshot, release, leave, kick, force, or `ParkedTTL`.
6. **Change records.**
   - Release, park and commit write per-path records.
   - Commit-then-release keeps the commit.
   - A commit completes every uncommitted record its person has on a file. Each session that changed it left one.
   - A late release still records the change and notifies the new holder.
   - A snapshot's `Dirty` list is capped by `MaxPathsPerCall`, not the lease limit.
7. **Branches.** A holder on the caller's branch always blocks. Other branches follow `CrossBranchMode`, with at most one co-lease per branch. A guest's branch falls back to the last one they reported.
8. **Feed.** The feed is a ring buffer with a per-guest quota and one cursor per (guest, channel). A guest at its quota loses its own oldest buffered event to each new one; dropping the new one would silence a busy guest. A call that takes or frees files, however it does, makes one event per agent (`announce`, `end`), never one per file: a prompt shows ten. An event an agent caused carries its `ActorInstance`, or that person's other windows don't hear of it. Notices are hints; lease state decides.
9. **Time.** Every method takes `now`; callers pass wall-clock time.
10. **Tasks.** One per running agent (`instanceKey`; no instance = the developer), set by `StartTask`.
    - A new task replaces the old one and returns it with the non-parked files that agent still holds. The same text again only renews it, with no event.
    - The event carries `ActorInstance`, so the guest's other windows hear it and the declaring one doesn't.
    - A task ends with `EndTask` (the hub calls it at session-start for a conversation it hasn't seen, unless the source is `resume` or `compact`), with its agent's last conversation (`agentGone`), with the guest, or `MaxAge` after the last `AgentActive`.
    - Tasks never affect a claim.
11. **Shared files** (`Config.Shared`, `shared.go`). No lease and no waiter ever exists for one; every path gets `OutcomeShared`. `editShared` tells teammates through the change record: one event per uncommitted change, completed by a commit, settled by a revert in a complete snapshot. A new operation that takes paths has to check `s.shared`.
12. **Messages** (`messages.go`). One inbox per guest. Each letter in it is for one of their agents, or for whichever calls in next ("").
    - `ResumeSession` moves the letters from the old agent too, not only those to it, or the one that wrote them gets them back.
    - `TakeMessages` hands a letter over once. Another of the guest's agents gets it only when the agent it was for has no conversation left, or has left it unread for `MessageWait`: a window that crashed never says so.
    - A letter for your own other window is never handed back to the one that wrote it.
    - `SendMessage` refuses a text that is too long instead of cutting it. Its caps count only what one session has unread, in all and from one other session. Per person, five sessions sharing out work ran into them.
    - A name is a session or a person first, then a role: the sender's own session with it, else a teammate's.
    - `MESSAGE_SENT` is targeted at the two people, for `mora watch`; `Notices` skips it.

13. **Lanes** (`lanes.go`): what one person's sessions take turns on.
    - Only the first in a queue has its turn. A command keeps its place by calling in within `LaneSilence`; an agent that holds a turn keeps it while it is at work, a person for `MaxAge`.
    - Time in which the hub itself didn't run doesn't count as silence (`advance`).
    - `TakeLane` refuses a wait that would close a circle (`stuck`). A command inside another one's lane never waits for that lane, and none waits for a turn its own agent holds (`heldBy`), whichever came first.
    - Lanes are per guest and never shown to others: a command line can hold a secret.
14. **The user's word** (`Tell`): read before other messages, only by the agent it is for, and dropped with it. The hub must have made sure that no agent sent it.
15. **Roles** (`roles.go`). One per running agent, never the developer, for the conversation it was given in.
    - `StartConversation` ends it when another conversation starts there; the hub calls it at session-start, after `ResumeSession` and before `AgentActive`. Resume and compaction keep it.
    - No agent changes or drops a read-only role, its own included. `DropRole` with no agent (`by` "") is the user, and may.
    - A silent session's role lapses after `MaxAge`, unless it is read-only.
    - The state only stores `ReadOnly`; the hub denies (`readonly.go`), before it claims.
16. **Waits** (`wake.go`). An agent's wait lasts until that agent knows that the file is free: it took it, read `FILE_AVAILABLE` in a notice, was told by `mora agent wait`, or was started for it. The developer's ends when the file is free.
    - `Wake` answers one question of the hook that waits. Ticket 0 is a new hook. It takes an older one's place, ends the waits its agent was started for, and only gets its ticket, so a lost answer costs nothing.
    - Files that one claim was denied carry the same `denied` time, and start the agent together when all are free.
    - Whoever is started first has the file to itself for `HeadStart` (`promised`), or until its turn ends without it.
    - `EndWake` stops the hook and keeps the waits (a prompt, a closed window). `EndWaits` drops them (another conversation, a read-only role, the agent is gone). `ResumeSession` takes them along.
    - Each question renews the waits and no lease, and so does the agent's work. Time in which the hub itself didn't run doesn't count.
17. **Listening** (`listen.go`). `Listen` answers one question of `mora agent listen`.
    - It starts a session on a message its user's own sessions sent to it, and with `Watch` on finished work: a release that leaves its agent holding nothing, changed files let go of after a finished turn (`Finished.Left`), or a commit, by that user's other sessions. Never on anything of a teammate's.
    - Finished work waits for `StartQuiet`, so a release and its commit are one start, and is capped per guest by `StartQuota`. Without the cap, two sessions that watch and edit start each other for ever.
    - It hands each message and piece of work out once, and renews the role but no lease.
18. **Work trees** (`Tree` on requests, leases and records; zero is the clone itself). They say where uncommitted changes are, and never whether a file is blocked: the branch does that.
    - Only an edit moves a lease to another tree. A commit or a snapshot leaves the leases and records of other trees alone.
    - A linked tree's branch is never the guest's `LastBranch`. A wait from one keeps its branch (`wait.branch`), or the wrong lease would count as blocking.

## External constraints (verified 2026-10-22)

- **MCP SDK.** `github.com/modelcontextprotocol/go-sdk` v1.8.0, Streamable HTTP with `Stateless: true, JSONResponse: true`. Its DNS-rebinding guard only rejects loopback requests with a non-localhost Host header.
- **Claude Code hooks.**
  - Deny: `PreToolUse` with `hookSpecificOutput.permissionDecision: "deny"`.
  - Context: `additionalContext` on SessionStart, UserPromptSubmit, PreToolUse and PostToolUse.
  - Timeouts and exit codes other than 2 fail open.
  - It has two shell tools, `Bash` and `PowerShell`; the shell-diff hooks match both (`claudeShellMatcher`). The matcher isn't part of the hook command string.
- **Claude Code payloads (captured from 2.1.354, 2026-12-23).**
  - A subagent's tool hooks carry `agent_id`, `agent_type` and the parent's `session_id`.
  - `--resume` keeps the `session_id` in a new process.
  - A shell command that exits non-zero fires `PostToolUseFailure` and no `PostToolUse`. It takes `additionalContext` with that `hookEventName`.
- **Claude Code starts a turn when a background command ends (captured from 2.1.358, 2026-12-27).** It does so in an idle session, run the way the VS Code extension runs it. `UserPromptSubmit` fires with a `prompt` that begins with `<task-notification>`, and no other field tells it from a typed one. The command runs under the session's own `claude` process. A role session's allowed command with something added (`go test; echo $?`) is asked about again.
- **Claude Code's `asyncRewake` hooks (from the docs, and captured from 2.1.358 run the way the VS Code extension runs it, 2026-12-30).**
  - The hook runs on after its event until its `timeout` (600 s unless set; 86,400 is accepted). Exit 2 starts a turn in an idle session within about a second. In a running turn its text is added to that turn.
  - `UserPromptSubmit` fires for the turn it starts, with a prompt that begins with `<task-notification>`. The agent reads the text after "Stop hook blocking error from command"; the user sees "Stop hook feedback". The settings that would change those words are marked internal in its source.
  - A waiting hook isn't in `background_tasks`, and a turn that ends starts another one beside it.
  - After 8 starts in a row without a tool call, the next one is held back until someone types.
  - A session that is closed waits about 30 s for the hook and then ends it. One that is killed leaves it running. A headless run waits for it.
  - Running sessions pick up edited hooks without a restart.
- **`CLAUDE_CODE_ENTRYPOINT` (not in the docs; read out of 2.1.358)** says how Claude Code was started: `sdk-cli`, `sdk-ts`, `sdk-py` and `claude-code-github-action` without a user, `cli`, `claude-vscode` and `claude-desktop` with one. Hooks and stdio MCP servers get it.
- **Claude Code's `Stop` hook (from the docs, and captured from 2.1.358, 2026-12-27).** `background_tasks` lists what the agent started that still runs, such as shell commands and subagents, and `session_crons` its scheduled wakeups. Both are empty when there is nothing. `command` is set for shell commands and monitors only. `Stop` doesn't fire after Esc or an API error.
- **Claude Code subagents and rules (from the docs, 2026-12-13).**
  - The spawn tool is `Agent` (`Task` before 2.1.63). `SubagentStart` can't block.
  - Hooks fire inside subagents with `agent_id` and `agent_type`. `agent_id` is also set for in-process teammates, so those can't edit either. `agent_type` is set in the main conversation under `claude --agent`.
  - Whether `session_id` survives compaction is not documented.
  - SessionStart `source` is `startup`, `resume`, `clear`, `compact` or `fork`.
  - `.claude/rules/*.md` without `paths` frontmatter loads at launch like CLAUDE.md. Subagents get project rules too, except Explore, Plan and web-fetch.
- **Claude Code in git worktrees (captured from 2.1.358 on Windows, headless, and from the docs, 2026-12-31).**
  - `--worktree <name>` works in `.claude/worktrees/<name>` on the branch `worktree-<name>`, from the remote's default branch. `CLAUDE_PROJECT_DIR` and `cwd` are that folder, for hooks and for MCP servers.
  - After `EnterWorktree`, `CLAUDE_PROJECT_DIR` stays where it was and only the hook payload's `cwd` moves. A running MCP server isn't told, so `mora mcp` goes by the absolute paths in a call (`namedIn`).
  - A subagent with `isolation: worktree` works in `.claude/worktrees/agent-<agent_id>`, and its tool hooks have that `cwd`.
  - `.claude/settings.local.json` is the main checkout's in every worktree, but on Windows each has its own (docs). Claude Code copies it into the worktrees it makes. One made by hand has none on Windows, and no hook runs there.
  - `.mcp.json` is found in the clone from inside a worktree. `CLAUDE.md` and `.claude/rules` count only from the worktree itself.
  - It loads no `CLAUDE.md` or rules from a session's scratchpad folder, so tests of rule files need a clone somewhere else.
- **A message from another Claude Code session starts a turn too (seen in session logs, 2026-12-30).** The prompt hook runs, and the prompt begins with `Another Claude session sent a message:`. The hook's payload wasn't captured.
- **Claude Code's limit on hook text (from the docs, and seen in session logs, 2026-12-30).** An `additionalContext` over 10,000 characters goes into a file, and the agent is shown the first 2,000. The adapters cut before that (`clipContext`).
- **Claude Code defers MCP tools (from the docs, and seen in 2.1.358, 2026-12-30).** The agent sees names and has to call `ToolSearch` before it can use one. A tool with `_meta: {"anthropic/alwaysLoad": true}` is there from the start.
- **Plan mode (seen in 2.1.358, 2026-12-30)** answers "Cannot call … while in plan mode" to every MCP tool without `readOnlyHint`.
- **Claude Code's limit on MCP text (from the docs and changelog, 2026-12-27).** It cuts a server's instructions, and each tool description, after 4,096 characters, and older versions after 2,048. `protocolText` is those instructions; a test keeps it within 2,048.
- **Claude Code project MCP.**
  - `.mcp.json` servers need approval. mora writes `enabledMcpjsonServers: ["mora"]` to the untracked `.claude/settings.local.json`.
  - Claude Code applies that approval only in a folder it trusts; until then `claude mcp list` shows `⏸ Pending approval`. User-level `~/.claude/settings.json` approvals apply even in untrusted folders.
  - Precedence by name is local > project > user, so project mode removes a local `mora` registration.
  - Stdio servers get `CLAUDE_PROJECT_DIR`.
- **Claude Code processes (verified on Windows, 2.1.306).**
  - Each window is its own `claude.exe`.
  - `mora mcp` is its direct child.
  - Hooks run as `hook ← bash ← bash ← claude.exe` (Git Bash).
  - Claude Code passes no session id to stdio MCP servers, which outlive conversations. Hence the process-ancestor agent id.
- **Codex hooks.** Same JSON shape as Claude Code; PostToolUse also runs after a non-zero exit; edits are `apply_patch`, with the patch in `tool_input.command`. Hooks must be trusted via `/hooks`, and `SessionEnd` gets only 1–3 s.
- **Codex rules.** It reads `AGENTS.md` from the git root down to the working directory. An `AGENTS.override.md` in the same directory hides it. Its subagents are experimental and their hook payloads undocumented.
- **Cursor hooks.**
  - `.cursor/hooks.json` version 1.
  - `preToolUse` returns `permission`, `user_message` (what the agent is told on a deny) and `agent_message`. `allow` skips no approval: only `deny` and `ask` are acted on.
  - From the source of 3.22.12: `additional_context` is read from `sessionStart`, `beforeSubmitPrompt`, `preToolUse`, `postToolUse` and `postToolUseFailure`, and dropped whole over 10,000 characters. `afterFileEdit` and `afterShellExecution` output never reaches the agent, and shell hooks other than the tool ones carry no `tool_use_id`. Hence mora wires the tool hooks.
  - `sessionStart` is fire-and-forget.
  - Project rules are `.cursor/rules/*.mdc` with `description`, `globs` and `alwaysApply` frontmatter; Cursor also reads `AGENTS.md`. A deny from its `subagentStart` hook is reported as not enforced.

## Gotchas

- **Invisible characters in Go source.** When writing Go source through the Write tool, `\uXXXX` escapes for invisible characters were saved as the literal characters (a literal BOM breaks compilation). Use UTF-8 byte escapes like `"\xe2\x80\xae"`.
- **Windows PowerShell 5.1.**
  - It adds a UTF-8 BOM when piping to a native exe; `mora hook` and `mora mcp` strip it.
  - With `$ErrorActionPreference = 'Stop'`, it treats native stderr as a terminating error.
  - `Set-Content -Encoding utf8` writes a BOM; use `[IO.File]::WriteAllText` with `UTF8Encoding($false)` for source files.
- **`git check-ignore -z`** only works with `--stdin`; with paths as arguments it prints nothing. `Ignored` uses `-c core.quotePath=false` and reads lines.
- **Hung git children.** `runTimeout` sets `cmd.WaitDelay`: without it, a child that keeps the output pipe open (a credential helper, ssh) holds `cmd.Run` past the context's deadline.
- **Composite literals in `if` headers.** A method call on one inside an `if` header needs parentheses: `if _, err := (Claude{}).Install(env); …`.
