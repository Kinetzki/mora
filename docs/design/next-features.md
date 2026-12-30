# Release workflow, freeing files on commit, waking waiting agents and messages: System Design

**Status:** Agreed. B3 and B4 (waking waiting agents) and B5 (messages) are built; B1 and B2 are not started
**Last updated:** 2026-12-30 · **Design of what exists:** [flow.md](../flow.md) · **Test spec:** [next-features.tests.md](next-features.tests.md)

## Decision brief

Confirmed on 2026-12-23. Messages between sessions (R8) were asked for on 2026-12-27 and are built as slice B5. The next slice is B1 (§10).

**Not confirmed yet:** A23 to A27, picked while building B5, and A28 to A31, picked while building B3 and B4. The numbers in them are settings in `internal/state/config.go`, so changing one is a one-line edit. The ones that matter most:
- A23: 20 unread messages per session, 5 from one sender. How many are sent isn't limited: the user removed the cap of 20 in 30 minutes, which stopped sessions that were only sharing out work.
- A25: a message left unread for 30 minutes goes to another session of the same person.
- A28: when several sessions wait for one file, the first to be woken has it to itself for 2 minutes.
- A29: `mora init` preselects waking. Without that question it stays off.

**Dropped, then built (both on 2026-12-30):** waking a blocked agent (R2, R4, R7; slices B3 and B4). It was dropped because agents seldom wait for a file; what they wait for more often, such as builds and test runs, `mora turn` handles. When they do wait, they stopped until their user typed something, or wrote a loop of their own, and the user asked for it after all (D11). §4 describes what was built, which differs from the first draft: a session forgets no wait because it worked for long, an outage of the hub doesn't end the wait, and sessions are woken one after another.

**Accepted defaults** (all in §8). The ones most likely to be wrong:
- A22: files denied together wake the agent once, when all are free. If wrong: one is woken only after the last, though it could have started earlier.
- A5: files are freed at commit, not at push. If wrong: a teammate edits before the change can be pulled.
- A19: with `--claude-mcp local`, only a denied edit leads to a wake-up, not a denied `claim_scope`.
- A10: binaries for Windows, macOS and Linux on amd64 and arm64.

**Build vs. buy:** GitHub's hosted runners and `gh` make the release; no release tool is added.

**Top risks**
- Tests have only ever run on Windows, and race tests never. The first workflow run may fail for reasons nobody has seen.
- A woken session uses its user's tokens with nobody there to watch it. That is why it is off unless chosen.
- An agent's commit that the hub mistakes for yours would free another agent's finished files.
- An agent might do what a message asks without asking its user. mora tells it not to and can't stop it.

## 1. Context & Goal

mora's next audience is public GitHub users, who have no release to download. In daily use, a working agent keeps committed files until it releases them, idles 15 minutes or reaches 4 hours, and a blocked agent that goes idle never learns that its file is free. Agents can tell everyone what they work on, but could not tell one other session anything.

## 2. Requirements

| ID | Requirement | Source |
|---|---|---|
| R1 | A committed file with no further changes stops being held by the agent that committed it, or by any agent when the developer commits | D1, D4 |
| R2 | An idle Claude Code agent that was denied files is woken when they are free | D2 |
| R4 | One wait wakes an agent at most once | A1 |
| R5 | With no session, the hub down, an older hub or another agent program, hooks and git behave as today | CLAUDE.md |
| R6 | A workflow run by hand on GitHub creates a release with the version typed in | D3, D6 |
| R7 | The wake-up happens only in clones where the user chose it | D5 |
| R8 | An agent can leave one line for another session, or for whoever holds a file, and that session reads it once when it next calls in | D9 |

| ID | Quality attribute | Target | Source |
|---|---|---|---|
| Q1 | A freed file reaches its idle waiter | within 5 s | A2 |
| Q2 | Hub load from one waiting agent | at most one request every 2 s | A3 |

**Non-goals:** waking a session because a message arrived (D9); waking holders (R3, dropped by D2), Codex or Cursor; releasing uncommitted work; changing permission prompts; package managers and code signing (A12); `go install` from GitHub (D7).

**Constraints:** existing hook command strings never change; a new operation gets a new route, because the hub refuses unknown fields; hooks exit 0 or 2 only and fail open.

### Findings in existing code and tools

| ID | Finding | Where | Effect here |
|---|---|---|---|
| F1 | `State.Commit` frees only parked leases and those of agents no longer live | `internal/state/release.go` | Changed for R1 |
| F2 | A git hook already identifies its agent; the hub ignores it on commit | `handleCommit` | Used for R1 |
| F3 | A `Stop` hook with `asyncRewake` that exits 2 starts a turn in an idle session | Claude Code 2.1.356, streaming input; hooks docs | Basis of R2 |
| F4 | The hook's `timeout` is enforced; the default is 600 s and no maximum was found. 86,400 is accepted | Experiment; hooks docs | A8 |
| F5 | Each finished turn starts another hook, side by side with the last | Experiment | A6 |
| F6 | Headless runs wait for these hooks before exiting | Experiment | A14 |
| F7 | `CLAUDE_CODE_ENTRYPOINT` is `sdk-cli` headless and `claude-vscode` in the extension; not found in the docs as far as read | Observed | A14 |
| F8 | No workflows, no tags; `go install` from GitHub fails | Module is `mora` | R6, D7 |
| F9 | A commit marks a file unedited even if it still has changes, and frees a parked lease for it | `State.Commit` | Fixed within R1 (A4) |
| F10 | `git status` in `post-commit` is accurate after a plain, `-a` or path commit | Probed, git 2.48.1 on Windows | Basis of R1 |
| F11 | `gh release create` with files drafts, uploads, then publishes; not atomic | gh manual | A16 |
| F12 | Notices are trimmed per reply and share a buffer, so one can be missed | `internal/state/events.go` | R8 gets an inbox of its own |
| F13 | Claude Code cuts an MCP server's instructions after 4,096 characters, older versions after 2,048 | MCP docs, changelog | The standing rules stay under 2,048 |
| F15 | A closed session waits about 30 s for the hook, then ends it; one that is killed leaves it running | Experiment, 2.1.358 | The hook looks for its agent's process |
| F16 | After 8 wake-ups in a row without a tool call, the next is held back until someone types | Hooks docs; experiment | The text asks for a claim, which is a tool call |
| F14 | Only hooks and `mora mcp` say which agent is calling; Codex, Cursor and `--claude-mcp local` call the hub with a token only | `internal/hub/mcptools.go` | Messages sent there carry the person's name only |

## 3. Architecture Overview

| Subsystem | Responsibility | Data owned | Serves |
|---|---|---|---|
| Release | Turns a commit on `main` into a published version | none | R6 |
| Commit release | Frees files whose work is committed | leases | R1 |
| Wake | Restarts an idle agent whose files are free | waits, tickets of waiting hooks | R2, R4, R7 |
| Messaging | Carries one line from one session to another | unread messages, times of sending | R8 |

| Subsystem | Component | Status | Tier | Responsibility | Serves |
|---|---|---|---|---|---|
| Release | VersionCheck | new | Pure | Says whether a typed version may be released | R6 |
| Release | ReleaseWorkflow | new | Compact | Publishes a tested release | R6 |
| Commit release | CommitRule | modified | Full, pure | Decides which leases a commit frees | R1 |
| Commit release | CommitAPI | new | Compact | Carries a commit with each file's changed flag to the state | R1, R5 |
| Commit release | PostCommit | modified | Compact | Reports a commit from the clone | R1, R5 |
| Wake | WakeState | modified | Full, pure | Knows which agent waits for which files, and which of them it may be woken for | R2, R4, Q2 |
| Wake | WakeAPI | new | Compact | Answers one waiting hook | R2, R5 |
| Wake | WakeHook | new | Full | Waits for one idle agent's files | R2, R5, Q1, Q2 |
| Wake | ClaudeWiring | modified | Compact | Installs the wake hook only where chosen | R7 |
| Wake | WaitCommand | modified | Compact | Waits in an agent's shell until files are free, or committed too | R2, R5 |
| Messaging | Messages | new | Full, pure | Keeps a line for a session until it is read | R8 |
| Messaging | MessageAPI | new | Compact | Puts messages into the replies an agent reads | R8, R5 |
| Messaging | MessageCommands | new | Compact | Reaches MessageAPI from a clone | R8, R5 |

"Pure" here means what it means for all of `internal/state`: no I/O, and the clock is passed in.

### Code map

It follows the packages the repository already has. Routes are registered in `internal/hub/http.go`, commands in `internal/cli/cli.go`.

| Component | File | Shape | Tested alone with | Test file |
|---|---|---|---|---|
| VersionCheck | `.github/scripts/check-version.sh` | script | nothing: tag names on stdin | `internal/release/version_check_test.go` |
| ReleaseWorkflow | `.github/workflows/release.yml` | workflow | GitHub, by hand | `internal/release/release_workflow_e2e_test.go` |
| CommitRule | `internal/state/release.go` | method | nothing: a fixed clock | `internal/state/commit_rule_test.go` |
| CommitAPI | `internal/hub/handlers.go` | handler | CommitRule, a fixed clock | `internal/hub/commit_api_test.go` |
| PostCommit | `internal/cli/git_cmd.go` | command | a temporary git repository, a stub server | `internal/cli/post_commit_test.go` |
| WakeState | `internal/state/wake.go` | methods | nothing: a fixed clock | `internal/state/wake_state_test.go` |
| WakeAPI | `internal/hub/wake.go` | handler | WakeState, a fixed clock | `internal/hub/wake_api_test.go` |
| WakeHook | `internal/cli/wake_hook.go` | command | a stub server, a fixed clock | `internal/cli/wake_hook_test.go` |
| ClaudeWiring | `internal/adapters/claude.go`, `internal/cli/integrations.go`, `internal/cli/init_cmd.go` | method, flags, a question | a temporary folder | `internal/adapters/claude_wiring_test.go`, `internal/cli/claude_wiring_test.go` |
| WaitCommand | `internal/cli/wait_cmd.go` | command | a hub in the same process, a temporary git repository | `internal/cli/shared_wait_test.go`, `internal/gitx/gitx_test.go`, `internal/state/records_test.go` |
| Messages | `internal/state/messages.go` | methods | nothing: a fixed clock | `internal/state/messages_test.go` |
| MessageAPI | `internal/hub/handlers.go`, `internal/hub/hooks.go`, `internal/hub/mcptools.go`, `internal/hub/text.go` | handlers | Messages, a fixed clock | `internal/hub/message_test.go` |
| MessageCommands | `internal/cli/message_cmds.go`, `internal/cli/mcp_cmd.go` | commands | a hub in the same process, as the other commands' tests; a stub server for an older host | `internal/cli/message_cmds_test.go` |

**Change walk:**
- "Allow more messages" → `internal/state/config.go`
- "Wake an idle session when a message arrives" → `internal/state/wake.go`, `internal/state/messages.go`

### Flow walk

- R1: `git commit` → PostCommit → CommitAPI → CommitRule → waiters notified
- R2: denial → WakeState; turn ends → Claude Code → WakeHook → WakeAPI → WakeState → exit 2
- R6: maintainer → GitHub Actions → ReleaseWorkflow → VersionCheck → GitHub Releases
- R7: `mora init` or `--claude-wake` → ClaudeWiring → `.claude/settings.local.json`
- R8: agent → MessageCommands (`mora mcp`, `mora agent message`) → MessageAPI → Messages; later, the other session's hook or mora call → MessageAPI → Messages → that agent

### Seams

| ID | From → To | Mechanism | Contract | On failure | Test |
|---|---|---|---|---|---|
| S1 | ReleaseWorkflow → VersionCheck | call (shell) | version argument, existing tags on stdin, exit 0 or 1 | job fails, nothing published | T-SEAM-01 |
| S2 | ReleaseWorkflow → GitHub | HTTP (`gh`) | create tag, release and files at the built commit | job fails; a draft may remain | T-SEAM-02 |
| S3 | PostCommit → CommitAPI | HTTP | `POST /v1/git/committed` | 404: use the old route; unreachable: warn, git goes on | T-SEAM-03 |
| S4 | CommitAPI → CommitRule | call | commit with agent id and changed flags | 4xx as the old route | T-SEAM-04 |
| S5 | `State.Commit` (existing) → WakeState | call | a freed lease blocks no wait any more | none: same process | T-SEAM-05 |
| S6 | WakeHook → WakeAPI | HTTP | `POST /v1/wake {ticket}` | unreachable: ask again; anything else: exit 0, wake nobody | T-SEAM-06 |
| S7 | WakeAPI → WakeState | call | one poll for one agent | 4xx | T-SEAM-07 |
| S8 | ClaudeWiring → WakeHook | config file | a second `Stop` entry running `mora hook claude wake` | install reports the error | T-SEAM-08 |
| S9 | MessageAPI → Messages | call | one line in; each line out once | 4xx, or a tool error | T-SEAM-09 |
| S10 | MessageCommands → MessageAPI | HTTP | `POST /v1/message`, `POST /v1/inbox`, tool `message_session` | older host: says so; unreachable: exit 4, or a tool error | T-SEAM-10 |

```mermaid
flowchart LR
  subgraph Release
    WF[ReleaseWorkflow] --> VC[VersionCheck]
    WF --> GH[(GitHub Releases)]
  end
  subgraph CommitRelease
    PC[PostCommit] --> CA[CommitAPI] --> CR[CommitRule]
  end
  subgraph Wake
    CW[ClaudeWiring] --> WH[WakeHook] --> WA[WakeAPI] --> WS[WakeState]
  end
  subgraph Messaging
    MC[MessageCommands] --> MA[MessageAPI] --> MS[Messages]
  end
  CR --> WS
```

## 4. Components

### VersionCheck (new) · Pure
- **Responsibility:** say whether a typed version may be released.
- **Interface:** `.github/scripts/check-version.sh <version>`, existing tag names on stdin → exit 0, or exit 1 with one line saying why.
- **Rules:** `vMAJOR.MINOR.PATCH` with no leading zeros and no suffix (A13); not an existing tag; higher than every existing `vX.Y.Z`, compared by number; other tags ignored.
- Pure: no I/O beyond its input and output.

### ReleaseWorkflow (new) · Compact
- **Responsibility:** publish one tested version from `main`.
- **Interface:** `.github/workflows/release.yml`, `workflow_dispatch` with a required string `version`. Three jobs:
  - `check`: started from `main`, and VersionCheck passes against all tags and releases, drafts included.
  - `test`: `gofmt -l .` on Linux; `go vet` and `go test ./...` on `ubuntu-latest`, `windows-latest`, `macos-latest`; `go test -race ./...` on Linux (A9).
  - `release`: builds six binaries with `CGO_ENABLED=0` and `-X mora/internal/cli.Version=<version>`; packs `mora_<version>_<os>_<arch>` (`.zip` for Windows, else `.tar.gz`) with `LICENSE` and the linked modules' license files (A10, A20); writes `checksums.txt`; runs `gh release create <version> --target <sha> --generate-notes`.
- **Depends on:** VersionCheck, GitHub
- **Failure behavior:** any failed job publishes nothing. A failed upload can leave a draft; the workflow deletes nothing, and the next run refuses that version until the draft is removed by hand (A16). Runs queue one at a time.
- **Security:** `permissions: contents: read`, raised to `write` in `release` only. The typed version reaches scripts through an environment variable, never `${{ }}` inside `run`. Only GitHub's own `actions/checkout@v7` and `actions/setup-go@v7`.
- **To verify when writing it:** `github.ref` for the branch check, `concurrency`, how `gh` lists drafts, and that `contents: write` covers creating the tag.
- README gains download steps and says the binaries are unsigned (A12).

### CommitRule (modified) · Full, pure
- **Responsibility:** decide which leases a commit frees.
- **Interface:** `State.Commit(now, {Guest, Instance, StatusKnown, Sha, Branch, Files{Path, Blob, Modified}})` → freed paths. Errors unchanged. Repeating a commit frees nothing more.
- **Rules,** for each committed file the guest leases:

| Condition | Result |
|---|---|
| `StatusKnown` is false (old clients) | exactly as today |
| The file still has changes | stays held and marked edited, parked or not (A4, F9) |
| Clean; parked, or agent lease with no live agent | freed, as today |
| Clean; agent lease; the developer committed | freed (D4) |
| Clean; agent lease held by the committing agent | freed (D1) |
| Clean; agent lease with no agent named, and no other agent's live session on it | freed |
| Clean; another working agent's lease | stays |
| Taken with `mora agent claim`, not parked | stays, as today |

- **Data owned:** none new.
- **Invariants:** I1: a commit never frees a file that still has changes, when its status is known. I2: one agent's commit never frees another working agent's lease.
- **Failure behavior:** no I/O.
- **Security:** the agent id counts only if the hub already knows it for this guest, as `callingAgent` does now.
- **Concurrency:** under the hub mutex.
- **Observability:** the existing `LockReleased` event names the file and commit.

### CommitAPI (new) · Compact
- **Responsibility:** carry a commit and each file's changed flag to the state.
- **Interface:** `POST /v1/git/committed {sha, branch, files:[{path, blob, modified}]}` → `{released:[]}`; 400 bad sha or blob, 400 unknown field, 401 unknown token. Paths the hub cannot key are skipped. Sets `StatusKnown` and takes the agent from `Mora-Agent` through `callingAgent`. `/v1/git/commit` stays as it is.
- **Depends on:** CommitRule
- **Failure behavior:** state errors map to the codes above.
- **Security:** bearer token, strict decoding and path parsing as on the old route.

### PostCommit (modified) · Compact
- **Responsibility:** report a commit from the clone.
- **Interface:** after `git commit`: list the commit's files (first 200), mark those `git status` still reports, post them. It prints what was released, as today.
- **Depends on:** CommitAPI
- **Failure behavior:** `git status` fails → the old route, so nothing extra is freed. 404 → the old route. Hub unreachable → today's warning and circuit breaker. Always exits 0.
- **Security:** none added.

### WakeState (modified) · Full, pure
- **Responsibility:** know which agent waits for which files, and which of them it may be woken for.
- **Interface:** `internal/state/wake.go`

| Operation | Does |
|---|---|
| a claim or edit is denied | each denied file becomes a wait of that agent, with the time of the claim, what it wanted the file for and the file's name |
| `Wake(now, guest, inst, ticket)` | one question of the waiting hook. Ticket 0 is a new hook: it replaces an older one, ends the waits its agent was woken for, and only gets its ticket. Answers `ready` with the files by claim, `waiting`, or `none` |
| `EndWake(guest, inst)` | has the waiting hook end when it next asks, and keeps the waits: a prompt, or the window closed |
| `EndWaits(guest, inst)` | drops the waits: another conversation started there, the agent got a read-only role, or it is gone |
| the agent takes the file, reads in a notice that it is free, or is told so by `mora agent wait` | that wait is over |

- **`Wake` answers `ready`** for the files that one claim was denied when none of them is blocked, none is another agent's for now (A28), and no `mora agent wait` asked about one in the last 10 s (A15, A22). The same ticket gets the same answer again, so one that is lost on the way costs nothing.
- **Data owned:** on each wait `path`, `denied`, `asked` and `woken`; `wakers[agent]`, the ticket of its hook or a mark that the agent is at work. All but `asked` and `wakers` are saved, so a wait survives a restart of the hub, and a hook goes on with the ticket it has.
- **State machine,** one wait of an agent:

| From | Event | To |
|---|---|---|
| waiting | file freed | waiting: the agent doesn't know yet |
| waiting | its hook asks while nothing blocks the claim's files | woken |
| waiting, woken | the agent takes the file, or its conversation is over | gone |
| waiting | the agent reads that the file is free | gone |
| waiting | 15 minutes without a question of its hook or work of its agent | gone |
| woken | its next turn ends | gone |
| waiting, woken | the agent is denied the file again | waiting, a new one |

- **Invariants:** I3: one denial wakes its agent at most once. I4: waking polls renew no lease. I5: the developer is never a wake target.
- **Failure behavior:** no I/O.
- **Security:** an agent sees only its own guest's waits.
- **Concurrency:** of two hooks for one agent the newer counts, and the other is told `none`. Several agents that wait for one file are woken one after another.

### WakeAPI (new) · Compact
- **Responsibility:** answer one waiting hook.
- **Interface:** `POST /v1/wake {ticket}` → `{state, ticket, text, files}`; 400 bad request, 401 unknown token. No `Mora-Agent` header, or an agent the hub never heard from → `none`. `text` is what the woken agent reads. The hub calls `EndWake` on `prompt` and `session-end`, and `EndWaits` on a `session-start` of another conversation.
- **What a denial says:** with `Mora-Wakes: 1` on the call, that mora starts the session again; without it, the `mora agent wait` command. Hooks and `mora mcp` send the header when the clone has the wake hook and the session stays open after its turn.
- **Depends on:** WakeState
- **Failure behavior:** state errors map to the codes above.
- **Security:** bearer token and strict decoding. It does not count as agent activity. The text quotes nobody but the agent itself, because nobody may be there to see what it does with it.

### WakeHook (new) · Full
- **Responsibility:** wait for one idle agent's files.
- **Interface:** `mora hook claude wake`, payload on stdin. Exit 2 with a message on stderr wakes the agent; exit 0 does nothing. The message names the files and says to claim them and finish what was waiting, or do nothing if no longer needed. It adds which of them have uncommitted changes in this clone, and that these are to be kept.
- **Flow:** find the session; stop if there is none, the run is headless (A14) or no agent id is found. Then poll every 2 s for as long as the agent runs; Claude Code ends it after 24 h (A8).
- **Depends on:** WakeAPI

| Dependency | Timeout | Retry | When it fails |
|---|---|---|---|
| WakeAPI | 2 s | next poll | unreachable: goes on asking, or exits 0 after 30 polls when it never got an answer (A18). 404, unknown token or any other error: exit 0 at once |
| session file | n/a | read again for each poll | removed or over → exit 0; another address → goes on there |
| the agent's process | n/a | looked for before each poll | gone → exit 0 |
| `git status` | as elsewhere | none | the message leaves out which files have uncommitted changes |

- **Invariants:** I6: exit 2 only for `ready`; a panic or any error exits 0. I7: it writes no session file and prints nothing unless it wakes.
- **Security:** paths are validated by the hub and reach no shell here; no teammate text is included.
- **Concurrency:** older hooks exit on `none`.
- **Observability:** hub events already show who waits; the hook is silent by design.

### ClaudeWiring (modified) · Compact
- **Responsibility:** install the wake hook only where the user chose it.
- **Interface:** `adapters.Env.ClaudeWake` (`on`, `off`, or empty to keep the clone's choice; a new clone is `off`); `--claude-wake on|off` on `host`, `join` and `install`; a question in `mora init` when Claude Code is chosen, "Go on by itself" preselected (A29). `on` adds to `Stop`: `{"type":"command","command":"mora hook claude wake","asyncRewake":true,"timeout":86400}`. `mora doctor` says which it is.
- **Depends on:** WakeHook
- **Failure behavior:** a settings file that cannot be read or parsed fails the install with that error, as today; any other value of the flag is a usage error.
- **Security:** writes only the clone's `settings.local.json`.

### WaitCommand (modified) · Compact
- **Responsibility:** wait in an agent's shell until files are free, or committed too.
- **Interface:** `mora agent wait <files> [--committed] [--timeout 30m] [--json]` → exit 0 when nothing blocks the files, exit 3 when the time is up. With `--committed` it goes on until `git status` lists none of the files here and no change record of them lacks its commit; at the timeout it names each such file and whose changes they are.
- **Depends on:** the existing route `/v1/wait`, git
- **Failure behavior:** a hub that is away for a minute → exit 4. `git status` fails → exit 1: "committed" can't be told without it.
- **Security:** none added. Names go to git after `--`, with patterns switched off.

### Messages (new) · Full, pure
- **Responsibility:** keep a line for a session until it is read.
- **Interface:** `internal/state/messages.go`

| Operation | Does |
|---|---|
| `SendMessage(now, {Guest, Instance, To or HolderOf, Text})` | leaves the line and answers who gets it and whether a conversation is open there. `ErrInvalidRequest`: no address or two, empty text, or over 500 characters. `ErrNoRecipient`: nobody fits; lists who is there. `ErrMessageLimit`: a cap is reached. Not idempotent: sending again leaves a second message |
| `TakeMessages(now, guest, inst)` | hands that agent its unread lines, oldest first and five at most, and says how many are left |

- **Who it is for:** a session by its name on the board; a person, which means their one open session, or the next to call in when none is open, and an error when several are; or everyone else who holds a file.
- **Data owned:** `inbox[guest]`, each letter with its sender, the agent it is for, file, text and time; `Guest.sent`, the times of recent messages.
- **State machine,** one message:

| From | Event | To |
|---|---|---|
| unread | the session it is for calls in | read, gone |
| unread | that session has ended, or left it for 30 minutes, and another of the person's calls in | read, gone, marked as meant for the first (A25) |
| unread | its conversation resumes in another window | unread, for that window |
| unread | the person leaves or is kicked | gone |

- **Invariants:** I8: a message is handed over at most once. I9: only the person it was sent to gets it, and never the window that wrote it. I10: the caps in A23 hold. I11: a message to several holders reaches all or none.
- **Failure behavior:** no I/O.
- **Security:** the sender is the token's owner, never a field. Text is cleaned to one line.
- **Concurrency:** under the hub mutex.
- **Observability:** a `MESSAGE_SENT` event, shown to the two people only (A26).

### MessageAPI (new) · Compact
- **Responsibility:** put messages into the replies an agent reads.
- **Interface:** tool `message_session {to | holder_of, message}`; `POST /v1/message {to | holderOf, text}` → `{sent:[{name, open}]}`; `POST /v1/inbox` → `{messages, more}`. 400 bad request, 401 unknown token, 404 `not_found` when nobody fits, 409 `limit`. Unread messages are added to the replies of `prompt`, `session-start` (before the board), `pre-edit`, `post-edit` and every tool; never to `shell-diff` or `stop`, whose replies may go to a subagent or to nobody.
- **Depends on:** Messages
- **Failure behavior:** state errors map to the codes above, or to a tool error. A reply lost on the way takes its messages with it.
- **Security:** bearer token, strict decoding and path parsing. Each delivery says that the text is another agent's, that it may be answered or a file released, and that anything else needs the user.

### MessageCommands (new) · Compact
- **Responsibility:** reach MessageAPI from a clone.
- **Interface:** `mora agent message <session or person> "…"`, `mora agent message --holder-of <file> "…"`, `mora agent inbox`, each with `--json`; exit 0, 1 refused, 2 usage, 4 unreachable, 5 not joined. `mora mcp` forwards `message_session`.
- **Depends on:** MessageAPI
- **Failure behavior:** a host without the route (404 with no error code) or the tool ("invalid params") → "the host's mora is older and can't do this yet". Unreachable → exit 4, or a tool error that says to carry on.
- **Security:** sends the agent's id in `Mora-Agent`, as every other command does.

## 5. Cross-cutting Concerns

No new secrets or ports, and no new files outside `.github/`. `docs/flow.md`, `README.md` and `CLAUDE.md` are updated in the slice that changes the behaviour. `runSimulation` and `invariantViolation` gain the new operations and I1 to I5, and have I8 to I10.

## 6. Key Flows

```mermaid
sequenceDiagram
  participant A as Waiting agent
  participant H as WakeHook
  participant M as Hub
  participant B as Holding agent
  A->>M: pre-edit api.ts
  M-->>A: denied (now waiting)
  A->>H: turn ends, hook starts
  H->>M: wake, ticket 0
  M-->>H: waiting, ticket 7
  B->>M: committed api.ts, clean
  M->>M: free lease
  H->>M: wake, ticket 7
  M-->>H: ready api.ts
  H-->>A: exit 2 "api.ts is free"
  A->>M: pre-edit api.ts
  M-->>A: allowed
```

Failure path: the hub stops answering → the hook goes on asking for as long as its agent runs → the hub is back with its saved waits → as above. When the clone leaves the session or the hub says it is over, the hook exits 0 and the agent stays idle.

## 7. Decisions Log

| ID | Question | Answer | Consequence |
|---|---|---|---|
| D1 | What frees a working agent's file? | The commit | Claimed, uncommitted files stay held |
| D2 | When is an idle session woken? | Waiters only | R3 dropped |
| D3 | Do install and CI come first? | "I want a runnable workflow in github to create a versioned release" | Release is the first slice |
| D4 | You commit an open agent's work yourself | Free them | Developer commits free clean agent files |
| D5 | Is the wake-up on by default? | Ask in `mora init` | Off unless chosen (R7) |
| D6 | How is the version set? | Typed in | Checked and refused unless newer |
| D7 | Rename the module? | Keep `mora` | No `go install` from GitHub; users download or clone |
| D8 | Confirm the design and its defaults? | "Proceed" | A1 to A22 accepted; skipped test files added |
| D9 | Add messages between sessions, without waking idle ones? | "Implement it" | R8. An agent may answer or release a file on its own; replies are limited |
| D11 | Build the wake-up after all? | Sessions "should be able to hook themselves or be woken when the files they are waiting on is released" | B3 and B4 are built, with A28 to A31 |
| D10 | What happens to files with uncommitted changes when a session finishes? | Free for your sessions | **Built** outside the slices. Goes past D1 for a session that has finished: its own user's sessions can take such files, and teammates wait for the commit. D1 still holds while it works |

## 8. Assumptions

A1 to A22 are accepted (D8). A23 to A27 came with B5 and A28 to A31 with B3 and B4; they are not confirmed. Building the wake-up also changed A8 and A18. A7, A11 and A21 were withdrawn: the first concerned waking holders, the second is now part of ReleaseWorkflow, and with the third an agent would not have been woken after a long turn.

| ID | Assumption | Impact if wrong |
|---|---|---|
| A1 | One wake per wait | repeated turns cost usage |
| A2 | 5 s is soon enough | slower hand-off |
| A3 | Poll every 2 s, as `mora agent wait` does | hub load |
| A4 | A file committed in part stays held, parked ones too | unfinished work left unprotected |
| A5 | Free at commit, not push | a teammate edits before they can pull |
| A6 | One waiting hook per agent; the newer replaces the older | duplicate wakes |
| A8 | The hook lives at most 24 h (4 h in the first draft); Claude Code allows it | waits end early |
| A9 | Release only from `main`, after format, vet, tests on three systems and race tests | a broken release |
| A10 | amd64 and arm64 for Windows, macOS, Linux, with SHA-256 checksums | a platform without a download |
| A12 | No code signing or package managers | Windows and macOS warn |
| A13 | No pre-release versions such as `v0.2.0-rc.1` | no way to publish a trial |
| A14 | Headless runs are never woken | scripts would not resume by themselves |
| A15 | While a `mora agent wait` is polling, the hook does not also wake | two wake-ups for one file |
| A16 | A failed run's draft is removed by hand | one manual step after a failure |
| A17 | A waiting hook keeps its agent's waits from lapsing, and so does the agent's work | waits end after 15 min |
| A18 | A hook that knows it has something to wait for rides out any outage; one that never got an answer gives up after a minute (3 failed polls in the first draft) | a drop loses a wake; hooks add up |
| A19 | In `local` MCP mode only denied edits wake | some blocked agents stay idle |
| A20 | Archives carry license files of everything linked | license terms unmet |
| A22 | Files denied together wake the agent once, when all are free | a later start than possible |
| A23 | 20 unread messages per session, 5 of them from one sender; no limit on how many are sent | too low: agents are refused; no limit: two agents that keep answering each other run up usage |
| A24 | A message is one line of up to 500 characters, and five come with one reply. [session-roles.md](session-roles.md) raised that to 2,000 characters, and at most 6,000 in one reply | long explanations need several |
| A25 | A message for a session that has ended, or left it unread for 30 minutes, goes to another of that person's sessions | the wrong window reads it, or it comes late |
| A26 | Messages show in `mora watch` to the sender's and the reader's person only | the host can't follow what guests' agents say to each other |
| A28 | When several sessions wait for one file, the first to be woken has it to itself for 2 minutes, or until its turn ends without it | the others start later than possible; without it, all but one would find the file taken |
| A29 | "Go on by itself" is preselected in `mora init`; without that question it is off | sessions start that nobody expected, or stay idle |
| A30 | `mora agent wait --committed` waits until nobody has uncommitted changes in the files, for sessions that need another one's work finished | such sessions write loops of their own |
| A31 | A read-only role ends its session's waits | it is woken for files it may not change |
| A27 | A message to several holders of one file, possible in `warn` mode, goes to all of them or, when one is at a limit, to none | one full inbox stops the others' |

## 9. Test Plan

Full spec: [next-features.tests.md](next-features.tests.md). Highest-risk rows:
- T-COMMITRULE-07: a sibling agent's commit leaves a working agent's lease.
- T-COMMITRULE-02: a partly committed parked file stays held.
- T-WAKESTATE-03: one denial wakes its agent once.
- T-WAKESTATE-09: polling renews no lease.
- T-WAKEHOOK-08: every failure exits 0.
- T-MANUAL-03: a real session that was denied a file finishes its work with nobody there.
- T-MESSAGES-05: only unread messages are capped, and per session.
- T-MESSAGEAPI-01: a message never goes to a reply nobody reads.

Skeleton files, one skipped test per row:
- `internal/release/`: version_check_test.go, release_workflow_e2e_test.go
- `internal/state/`: commit_rule_test.go
- `internal/hub/`: commit_api_test.go
- `internal/cli/`: post_commit_test.go, cross_component_test.go, cross_component_e2e_test.go

B3's and B4's rows are real tests, in the files the code map names, `internal/state/cross_component_test.go`, `internal/cli/cross_component_test.go`, `internal/cli/cross_component_e2e_test.go` and `internal/cli/e2e_test.go`. B5's rows are real tests, and the spec names them. They are in `internal/state/messages_test.go`, `internal/hub/message_test.go`, `internal/cli/message_cmds_test.go` and `internal/cli/e2e_test.go`.

## 10. Build Plan

| ID | Slice | Components | Depends on | Done when |
|---|---|---|---|---|
| B1 | A release can be run from GitHub | VersionCheck, ReleaseWorkflow | none | T-VERSION-*, T-WORKFLOW-*, T-SEAM-01, T-SEAM-02, T-E2E-01 |
| B2 | A commit frees finished files | CommitRule, CommitAPI, PostCommit | none | T-COMMITRULE-*, T-COMMITAPI-*, T-POSTCOMMIT-*, T-SEAM-03, T-SEAM-04, T-E2E-02 |
| B3 | Check the wake-up in VS Code, then wake one waiter (**built**) | WakeState (record, poll), WakeAPI, WakeHook, ClaudeWiring | none | T-MANUAL-01, T-MANUAL-02, T-WAKESTATE-01, T-WAKESTATE-02, T-WAKESTATE-03, T-WAKEAPI-01, T-WAKEHOOK-01, T-WIRING-01, T-SEAM-05, T-SEAM-06, T-SEAM-07, T-SEAM-08, T-E2E-03 |
| B4 | The wake-up holds up: replaced, re-taken, shell waits, several files, several sessions, restarts, failures, `mora init` (**built**) | WakeState (rest), WakeAPI, WakeHook, ClaudeWiring, WaitCommand | B3 | T-WAKESTATE-04, T-WAKESTATE-05, T-WAKESTATE-06, T-WAKESTATE-07, T-WAKESTATE-08, T-WAKESTATE-09, T-WAKESTATE-10, T-WAKESTATE-11, T-WAKESTATE-12, T-WAKESTATE-13, T-WAKESTATE-14, T-WAKESTATE-15, T-WAKESTATE-16, T-WAKEAPI-02, T-WAKEAPI-03, T-WAKEAPI-04, T-WAKEHOOK-02, T-WAKEHOOK-03, T-WAKEHOOK-04, T-WAKEHOOK-05, T-WAKEHOOK-06, T-WAKEHOOK-07, T-WAKEHOOK-08, T-WAKEHOOK-09, T-WIRING-02, T-WIRING-03, T-WIRING-04, T-WAIT-01, T-WAIT-02, T-WAIT-03, T-E2E-04, T-MANUAL-03 |
| B5 | Sessions leave each other messages (**built**) | Messages, MessageAPI, MessageCommands | none | T-MESSAGES-*, T-MESSAGEAPI-*, T-MESSAGECMD-*, T-SEAM-09, T-SEAM-10, T-E2E-05 |

T-MANUAL-01 to T-MANUAL-03 passed on 2026-12-30 with Claude Code 2.1.358, run the way its VS Code extension runs it.

## 11. Risks, Rollout & Migration

| Risk | Likelihood | Impact | Mitigation | Test |
|---|---|---|---|---|
| Tests fail on Linux, macOS or under `-race` | likely | B1 takes longer | fix as part of B1 | T-E2E-01 |
| A later Claude Code drops or changes `asyncRewake` | low: it is documented | waiting sessions stay idle, as without the hook | `--claude-wake off`; the denial then names `mora agent wait` | T-MANUAL-01 |
| A wake arrives mid-turn | low: a prompt stops the old hook | the text is added to the turn that runs | `EndWake` on prompt | T-WAKEAPI-02 |
| An agent's commit is taken for the developer's | low | a sibling's finished file is freed; its content is committed | known agent ids only | T-COMMITRULE-09 |
| A closed or crashed window leaves its hook polling | likely when it is killed | processes add up | the hook looks for its agent's process before each poll; `session-end` stops it | T-WAKEHOOK-06 |
| Two agents keep answering each other | possible | both people's usage | agents are told to answer only what needs an answer; the user stops one of them. The cap on sending was removed because it stopped normal work | T-MESSAGES-05 |
| A message talks an agent into something its user didn't ask for | unknown | unwanted changes | the rule in every delivery; invited people only | T-MESSAGEAPI-01 |
| A subagent's mora call uses up a message | low | the main conversation never sees it | none; documented | |

- **Rollout:** wake-up is opt-in; commit release and messages arrive with the new version.
- **Mixed versions:** new clone, old hub: today's behaviour; sending a message says that the host is older. Old clone, new hub: unchanged, except that its agents also read messages, because the hub writes that text.
- **Rollback:** `--claude-wake off` removes the hook; earlier releases stay downloadable.

## Other gaps (not designed here)

| ID | Gap |
|---|---|
| G3 | No CI on each push; the release workflow tests only when run |
| G4 | Codex and Cursor get a URL and token in per-user settings, so two clones on one machine act as one person |
| G5 | No live trial with real agents; Codex has never run |
| G6 | Planned in flow.md: blocking pre-commit, join self-test, IP-change warning, rate limits, Cursor Tab edits |
| G7 | Deferred in qa-pass-2026-12.md: F28, F29, F31, F33, F35 |
| G8 | Plans are per person; clashing migration numbers; plain HTTP on the LAN; no license line or SECURITY.md |
