# Session roles: System Design

**Status:** Built
**Last updated:** 2026-12-27 · **Design of what exists:** [flow.md](../flow.md) · **Test spec:** [session-roles.tests.md](session-roles.tests.md)

## Decision brief

Agreed on 2026-12-27, with D1 to D9 (§7), and built the same day, all six slices (§10). It was tried with real Claude Code sessions: a test runner started by itself on a request and on a finished change, ran the tests and answered.

**Changed while building:**
- A15: a turn the session started itself can be recognised, so nothing has to be guessed about "the first prompt after an automatic start".
- R9: a role session's teammates' messages are also held back when its conversation is compacted, because that can happen in the middle of a turn it started itself.

**Changed since:** a session that ends its turn without releasing what it changed counts as done with it after 2 minutes, because mora then lets those files go ([flow.md](../flow.md#7-turn-end-release-commit-push)). It starts a watching session like a release does.
- A4: switching to another conversation in the same window ends the role too, not only `/clear`.

**Defaults accepted with the design:** A1 to A21 (§8). The ones most likely to need changing:
- A19: the session that asked isn't woken by the answer. It reads it at its next edit, mora call or prompt.
- A10: a role session may answer a teammate from what it already knows, without asking you. If wrong: a teammate learns something you wanted to check first.
- A11: mora changes no permission settings. If wrong: a role session sits at a permission prompt until you allow its commands.
- A14: agents that only have a shell, such as Aider, get no roles.

**A limit to remember:** read-only stops an agent's edit tools, not its shell. A command that changes files is only reported afterwards.

**Build vs. buy:** build it into mora. Claude Code's agent teams have roles, but are experimental, keep their mailboxes in local files and are led by one session. Nothing documented lets them span people or clones.

**Top risks**
- A role session stops at a permission prompt that nobody sees.
- A teammate's request, passed on by one of your own sessions, looks like yours.
- A test runner runs while another window is still editing, and reports failures that aren't real.

## 1. Context & Goal

Several agent sessions work on one repository, often several on one developer's machine. A developer may want one of them to do a particular job, such as running tests or looking things up, and the others need to know which one to ask. mora shows each session's task, but a task changes with every request and says nothing about what a session can be asked for.

## 2. Requirements

| ID | Requirement | Source |
|---|---|---|
| R1 | A user gives a running session a role by asking it, in their own words | user |
| R2 | The other sessions learn of the role: when it is given, when they start, and on the board | user |
| R3 | A session can be addressed by its role | A3 |
| R4 | A user can change or remove a session's role | A1 |
| R5 | A role session that nobody is typing in starts on a request by itself (Claude Code) | D1 |
| R6 | A role session carries out, without asking its user, only requests from that user's own sessions | D2 |
| R7 | A role can be read-only: mora then denies that session's edits | D3 |
| R8 | A message can be up to 2,000 characters | D4 |
| R9 | A teammate's request doesn't wake a role session; its user is asked at their next prompt | D5 |
| R10 | Only the user lifts a read-only mark: a new conversation, or a command in their own terminal | D6 |
| R11 | A watching role session also starts when another session is done with its files, or on a commit | D7, D8 |
| R12 | Automatic starts on finished work stop after 10 in 30 minutes per person | D9 |

| ID | Quality attribute | Target | Source |
|---|---|---|---|
| Q1 | A request reaches a listening session; finished work does, once quiet | within 5 s; after 30 s | A17, A20 |
| Q2 | Cost of a session that waits | no agent usage; one hub request every 2 s | A9 |

**Non-goals:** a fixed list of roles; giving a role to a session from outside it (A2); waking Codex or Cursor (A6); waking on teammates' requests or work (D5, A7); waking a blocked agent for files, which [next-features.md](next-features.md) covers.

**Constraints:** a new operation gets a new route and tool; hook command strings never change; hooks fail open; the standing rules stay within 2,048 characters.

### Findings in existing code and tools

| ID | Finding | Where | Effect here |
|---|---|---|---|
| F1 | A message is one line of up to 500 characters | `internal/state/messages.go` | Raised for R8 |
| F2 | A message wakes nobody | flow.md, "Messages between sessions" | Changes for role sessions (R5) |
| F3 | Every message tells the reader to ask its user before doing what it asks | `inboxText`, `internal/hub/text.go` | Changes for role sessions (R6) |
| F4 | A local Claude Code session, VS Code included, puts no time limit on a background command. Unattended ones stop it after 30 minutes by default | Claude Code tools reference | A session can wait in the background |
| F5 | A finished background command wakes an idle session. The public docs read don't say so. Tested on 2026-12-27 in VS Code with a plain command: a new turn started by itself, and the command ran under the same `claude.exe` as a normal one | tested; Claude Code's own description of its shell tool | "Starts by itself" works. T-MANUAL-03 repeated it with the real command, on 2.1.358 |
| F6 | The hub forgets a session only when the session says it ended | `internal/state/state.go` | A crashed window keeps its role for a while (A4) |
| F7 | The standing rules are at 2,038 of 2,048 characters | `protocolText` | What a role session must do goes into the reply that gives it the role |
| F8 | Codex, Cursor and `--claude-mcp local` call the hub's tools without saying which window is calling | `mcpInstance`, `internal/hub/mcptools.go` | There a role is set from the session's shell |
| F9 | A role session that starts by itself still meets its agent's permission prompts | Claude Code permissions | It works unattended only for commands its user has allowed |
| F10 | A person in mora is one clone: a second clone joins under another name | `AddGuest` | "Your own sessions" are the sessions in that clone |
| F11 | The prompt hook also fires on turns Claude Code starts by itself, and no field tells them apart. The end of a background command is one: its `prompt` begins with `<task-notification>` | Claude Code hooks reference; T-MANUAL-04, on 2.1.358 | A15 |
| F12 | A commit reaches the state without the agent that made it | `handleCommit` | The hub passes it on, as next-features.md also needs |
| F13 | Hooks fail open | project decision | A read-only mark isn't enforced while the hub is unreachable |
| F14 | A shell-edit report names no agent, but names the conversation | `shell-diff`, `internal/hub/hooks.go` | The hub finds the session's role through it |

## 3. Architecture Overview

| Subsystem | Responsibility | Data owned | Serves |
|---|---|---|---|
| Roles | Knows what each session is for, and what that allows | roles | R1, R2, R4, R7, R10 |
| Listening | Starts a role session that has work | finished work not yet seen, listening times, automatic starts | R5, R9, R11, R12 |
| Messaging | Carries messages between sessions | inboxes | R3, R6, R8 |

| Subsystem | Component | Status | Tier | Responsibility | Serves |
|---|---|---|---|---|---|
| Roles | Roles | new | Full, pure | Keeps each session's role for as long as it holds | R1, R4, R10 |
| Roles | RoleAPI | new | Compact | Lets a session or its user set a role, which the others then see | R1, R2, R4, R10 |
| Roles | ReadOnlyGate | new | Compact | Keeps a read-only session from changing files | R7 |
| Roles | RoleCommands | new | Compact | Reaches RoleAPI from a clone | R1, R4, R10 |
| Listening | StartRules | new | Full, pure | Decides when a waiting role session starts, on what | R5, R9, R11, R12 |
| Listening | ListenAPI | new | Compact | Answers one waiting command | R5, R11 |
| Listening | ListenCommand | new | Compact | Waits in a session's background until there is work | R5 |
| Messaging | Messages | modified | Full, pure | Keeps a message for its reader until it is read | R3, R8, R9 |
| Messaging | MessageAPI | modified | Compact | Puts messages into the right replies | R6, R9 |
| Messaging | AgentText | modified | Pure | Words what an agent is told, with what it may do about it | R5, R6, R10, R11 |

"Pure" means what it means for all of `internal/state`: no I/O, and the clock is passed in.

### Flow walk

- R1, R4: user → agent → RoleCommands (`set_role` through `mora mcp`, or `mora agent role`) → RoleAPI → Roles
- R2: Roles → RoleAPI (briefing, notices, board) → other sessions; `mora status` → RoleCommands
- R3, R8: agent → `message_session` → MessageAPI → Messages → Roles
- R5, R6: the role reply (AgentText) → agent runs `mora agent listen` → ListenCommand → ListenAPI → StartRules → Messages
- R7: edit → pre-edit hook → ReadOnlyGate → Roles → denied
- R9: teammate's message → Messages; the user's next prompt → MessageAPI
- R10: `mora role drop` → RoleCommands → RoleAPI → Roles; `/clear` → session start → Roles
- R11, R12: release or commit (existing) → StartRules; ListenCommand → ListenAPI → StartRules

### Seams

| ID | From → To | Mechanism | Contract | On failure | Test |
|---|---|---|---|---|---|
| S1 | RoleAPI → Roles | call | set, drop, list | 4xx, or a tool error | T-SEAM-11 |
| S2 | ReadOnlyGate → Roles | call | is this agent read-only | none: same process | T-READONLYGATE-01 |
| S3 | StartRules → Roles | call | who has a role, who watches | none | T-STARTRULES-03 |
| S4 | StartRules → Messages | call | unread messages from this user's sessions | none | T-STARTRULES-01 |
| S5 | Leases (existing) → StartRules | call | a release or commit that finishes work | none | T-STARTRULES-05 |
| S6 | Messages → Roles | call | sessions with a given role | none | T-MESSAGES-11 |
| S7 | ListenAPI → StartRules | call | one poll | 4xx | T-LISTENAPI-01 |
| S8 | ListenAPI → AgentText | call | the text to print | none | T-LISTENAPI-04 |
| S9 | ListenCommand → ListenAPI | HTTP | `POST /v1/listen {ticket}` | retries a minute, then exit 4 | T-SEAM-12 |
| S10 | RoleCommands → RoleAPI | HTTP | `POST /v1/role`, tool `set_role` | older host: says so | T-SEAM-13 |
| S11 | MessageAPI → Messages | call | unread messages, with or without teammates' | none | T-MESSAGEAPI-08 |
| S12 | MessageAPI → Roles | call | is the reader a role session | none | T-MESSAGEAPI-07 |
| S13 | RoleAPI → StartRules | call | is a session listening | none | T-ROLEAPI-01 |
| S14 | MessageAPI → AgentText | call | the rule for this reader | none | T-MESSAGEAPI-07 |
| S15 | RoleAPI → AgentText | call | what the new role means | none | T-ROLEAPI-02 |

```mermaid
flowchart LR
  subgraph RS [Roles]
    RC[RoleCommands] --> RA[RoleAPI] --> R[Roles]
    RG[ReadOnlyGate] --> R
  end
  subgraph LS [Listening]
    LC[ListenCommand] --> LA[ListenAPI] --> SR[StartRules]
  end
  subgraph MS [Messaging]
    MA[MessageAPI] --> M[Messages]
    MA --> T[AgentText]
  end
  SR --> R
  SR --> M
  M --> R
  MA --> R
  RA --> SR
  RA --> T
  LA --> T
  L[Leases] --> SR
```

### Code map

It follows the packages the repository has. Routes are registered in `internal/hub/http.go`, commands in `internal/cli/cli.go`.

```
internal/                                                   * = new
  state/  roles.go*  listen.go*  messages.go  config.go
  hub/    roles.go*  readonly.go*  listen.go*  hooks.go  text.go  mcptools.go  http.go
  cli/    role_cmds.go*  listen_cmd.go*  mcp_cmd.go  cli.go
```

| Component | File | Shape | Tested alone with | Test file |
|---|---|---|---|---|
| Roles | `internal/state/roles.go` | methods | nothing: a fixed clock | `internal/state/roles_test.go` |
| StartRules | `internal/state/listen.go` | methods | Roles, Messages, a fixed clock | `internal/state/listen_test.go` |
| Messages | `internal/state/messages.go` | methods | Roles, a fixed clock | `internal/state/messages_test.go`, `internal/state/messages_roles_test.go` |
| RoleAPI | `internal/hub/roles.go`, `internal/hub/mcptools.go` | handlers | Roles, StartRules, AgentText, a fixed clock | `internal/hub/roles_test.go` |
| ReadOnlyGate | `internal/hub/readonly.go`, called from `internal/hub/hooks.go` | functions | Roles, a fixed clock | `internal/hub/readonly_test.go` |
| ListenAPI | `internal/hub/listen.go` | handler | StartRules, AgentText, a fixed clock | `internal/hub/listen_test.go` |
| MessageAPI | `internal/hub/hooks.go`, `internal/hub/handlers.go`; the mark on a prompt comes from `internal/adapters/claude.go` | functions | Messages, Roles, AgentText, a fixed clock | `internal/hub/message_test.go`, `internal/hub/message_roles_test.go` |
| AgentText | `internal/hub/text.go` | functions | nothing, plain values | `internal/hub/role_text_test.go` |
| RoleCommands | `internal/cli/role_cmds.go`, `internal/cli/mcp_cmd.go` | commands | a stub server | `internal/cli/role_cmds_test.go` |
| ListenCommand | `internal/cli/listen_cmd.go` | command | a stub server, a fixed clock, a fake process check | `internal/cli/listen_cmd_test.go` |

**Change walk:**
- "Allow more automatic starts" → `internal/state/config.go`
- "A role should also start when a teammate pushes" → `internal/state/listen.go`
- "Listen in Codex too" → `internal/hub/text.go`

## 4. Components

### Roles (new) · Full, pure
- **Responsibility:** keep each session's role for as long as it holds.
- **Interface:**

| Operation | Does | Errors |
|---|---|---|
| `SetRole(now, {guest, instance, name, about, readOnly, watch})` | gives that session the role in place of any; the same again changes nothing; answers the files it holds when it turns read-only | invalid: no window, empty or over 40 characters, a person's name or a label such as `claude 2`. Locked: its role is read-only |
| `DropRole(now, {guest, by, target})` | removes a role | locked: `by` is an agent and the role is read-only. Not yours: an agent dropping another session's role, or anyone another person's |
| `RoleOf`, `Roles` | reads | none |

- **Data owned:** per session: name, about (up to 500 characters), read-only, watching, since, deadline. Memory only.
- **State machine:**

| From | Event | To |
|---|---|---|
| no role | its session sets one | role, or read-only role |
| role | its session sets another | that one |
| role | dropped by its session, or by a person | no role |
| read-only role | any change or drop by an agent | refused |
| read-only role | dropped by a person | no role |
| any | another conversation in its window, new or resumed; the session is gone; the person leaves | no role |
| any | its conversation resumes in another window | the same role there |
| role that isn't read-only | 4 hours with no sign of the session, listening included | no role |

- **Invariants:** I1: a session has at most one role. I2: no call from an agent removes or weakens a read-only role. I3: a role belongs to an agent's window, never to the developer.
- **Depends on:** nothing new.
- **Failure behavior:** no I/O.
- **Security:** the actor is the token's person and a known agent id. A role name is cleaned text and never an identity.
- **Concurrency:** under the hub mutex.
- **Observability:** one `ROLE_UPDATED` event per change.

### StartRules (new) · Full, pure
- **Responsibility:** decide when a waiting role session starts, on what.
- **Interface:**

| Operation | Does |
|---|---|
| `Finished(now, {guest, by, files, summary, commit})` | notes a finished piece of work for each watching session of that person except `by`; `files` is all that `by` released since it last held none |
| `Listen(now, guest, instance, ticket)` | `stop` (no role), `superseded`, `waiting` with a ticket, or `work`: messages and finished work |
| `Listening(guest, instance)` | whether it checked in within 10 s |

- **Rules,** at each poll:

| Condition | Result |
|---|---|
| A message one of this user's sessions sent to this one is unread | start |
| Only a teammate's message is unread | wait; it stays unread (D5) |
| Watching, finished work pending, nothing new for 30 s, under 10 automatic starts in 30 minutes | start with all of it |
| The same, at the limit | wait; kept until a start is allowed (D9) |

- **Finished** means a release that leaves its releaser holding nothing, changed files let go of after their session's turn ended, or a commit (D8), by this user's sessions only (A7). The 30 s of quiet make a release and the commit that follows it one start (A20).
- **Data owned:** per watcher: pending work (20 at most, oldest dropped), ticket, last check-in. Per person: times of automatic starts. Per session still holding files: what it has released so far.
- **Invariants:** I4: a message and a piece of work are each handed out once. I5: at most 10 automatic starts per person in 30 minutes. I6: a poll renews no lease (A18).
- **Depends on:** Roles, Messages
- **Failure behavior:** no I/O.
- **Security:** a session sees only its own messages and its user's finished work.
- **Concurrency:** under the hub mutex; the newer of two listeners wins.
- **Observability:** the board shows listening, watching and a reached limit.

### Messages (modified) · Full, pure
- **Responsibility:** keep a message for its reader until it is read.
- **Changes:**
  - `to` may be a role, tried after people's names and session labels: your own session with it first, else a teammate's; several is an error that names them (A3).
  - up to 2,000 characters, with a setting of its own.
  - a read can leave teammates' messages unread.
  - one reply carries at most 5 messages and 6,000 characters, but always at least one (A13).
  - the sender learns the reader's role and whether it listens.
  - the `mora watch` line keeps the first 200 characters (A13).
- **Invariants:** those of the existing design (I8 to I10 in next-features.md) still hold.
- **Depends on:** Roles
- **Failure behavior:** no I/O.
- **Security:** text stays cleaned to one line.

### RoleAPI (new) · Compact
- **Responsibility:** let a session or its user set a role, which the others then see.
- **Interface:** tool `set_role {role, about?, read_only?, watch?}`, where an empty role drops it. `POST /v1/role {role, about, readOnly, watch, target}` → `{role, holding, text}`; `target` drops another session's role. 400 bad name or unknown window; 403 read-only or not yours; 401. Roles appear on the board (`GET /v1/status`), in the briefing, in notices and in `check_workspace_intents`. The tool's description says to call it when the user gives the agent a role, so the standing rules don't change (F7). A `set_role` that names no window is a tool error that says to run `mora agent role` in the shell (F8).
- **Depends on:** Roles, StartRules, AgentText
- **Failure behavior:** state errors map to the codes above, or to a tool error. Setting the same role twice changes nothing.
- **Security:** bearer token, strict decoding; no field names the actor.

### ReadOnlyGate (new) · Compact
- **Responsibility:** keep a read-only session from changing files.
- **Interface:** before an edit of a file mora would lease (in the clone, not ignored by git): deny, claim nothing, and say to report the change instead. `claim_scope` and a claim over HTTP: refused. After a shell command: warn the session, found by its conversation (F14), about changed files that no other session holds.
- **Depends on:** Roles
- **Failure behavior:** with the hub unreachable, hooks fail open and nothing is enforced (F13).
- **Security:** the role comes from the agent id the hook sends, never from the tool's input. It guards against mistakes, not against an agent set on getting around it: its shell can still write, and a command detached from its window looks like a person's.

### RoleCommands (new) · Compact
- **Responsibility:** reach RoleAPI from a clone.
- **Interface:** for agents: `mora agent role "<name>" [--about "…"] [--read-only] [--watch]`, `mora agent role --drop`. For people: `mora role` (list), `mora role drop <session>`. `mora mcp` forwards `set_role`; `mora status` lists roles. Exit 0, 1 refused, 2 usage, 4 unreachable, 5 not joined.
- **Depends on:** RoleAPI
- **Failure behavior:** an older host → says so. Unreachable → exit 4.
- **Security:** sends the agent id, so the hub can tell a person's terminal from an agent's shell. A command typed with `!` inside Claude Code is the agent's.

### ListenAPI (new) · Compact
- **Responsibility:** answer one waiting command.
- **Interface:** `POST /v1/listen {ticket}` → `{state, ticket, text}`; 400, 401. A caller the hub doesn't know as an agent gets `stop`. A poll is not activity.
- **Depends on:** StartRules, AgentText
- **Failure behavior:** state errors map to 4xx.
- **Security:** bearer token and strict decoding.

### ListenCommand (new) · Compact
- **Responsibility:** wait in a session's background until there is work.
- **Interface:** `mora agent listen`. Polls every 2 s, with no time limit of its own. On work it prints it and exits 0, ending with "then start `mora agent listen` again". `stop` or `superseded` → exit 0 saying so. Unreachable for 60 s, counted from the first failed poll → exit 4. Session ended → exit 5. Older host → exit 1. Before each poll it checks that the window that started it still runs (`internal/agentproc`), and exits if not, so a leftover command takes no messages.
- **Depends on:** ListenAPI
- **Failure behavior:** as above; it never wakes a session without something to say.
- **Security:** prints only the hub's text.

### MessageAPI (modified) · Compact
- **Responsibility:** put messages into the right replies.
- **Changes:** for a role session, a teammate's message comes only with a prompt its user typed, and at a session start that isn't a compaction. The prompt hook marks a prompt that Claude Code wrote to start a turn with `source: "wake"` (A15). Messages from its user's own sessions come with every reply, as today.
- **Depends on:** Messages, Roles, AgentText
- **Failure behavior:** as today: a reply lost on the way takes its messages with it.
- **Security:** of a prompt, only that mark leaves the machine.

### AgentText (modified) · Pure
- **Responsibility:** word what an agent is told, with what it may do about it.
- **Interface:**
  - For a role session, each message is marked as from your user's session or from a teammate, followed by: do what your user's own sessions ask when it fits your role; for a teammate, answer from what you already know, ask your user before you run, look up or change anything, and never pass the request to another session without asking.
  - The reply that gives a role says how work arrives (run `mora agent listen` in the background, or at the next prompt), what a read-only or watching role means, and what to allow (F9). It also says to run commands exactly as they were allowed: `go test; echo $?` is asked about again although `go test` is allowed.
  - Finished work: who, which files, the summary or commit.
  - Role names and the lines about them are quoted, as tasks are.
  - The standing rules drop "It wakes nobody" and "one line".
- Pure: no I/O.

## 5. Cross-cutting Concerns

**What mora enforces:** a teammate's message never wakes a session and stays out of its automatic runs; a read-only session's edit tools are denied, though its shell can still write. **What it can only ask:** that an agent asks its user before acting for a teammate. No permission settings are changed (A11).

No new ports, secrets or files in the clone. `docs/flow.md`, `README.md` and `CLAUDE.md` are updated in the slice that changes the behaviour. `runSimulation` gains setting, dropping and listening; `invariantViolation` gains I1 to I5.

## 6. Key Flows

```mermaid
sequenceDiagram
  participant C as Coder window
  participant M as Hub
  participant L as mora agent listen
  participant T as Test runner window
  T->>M: set_role "test runner", watch
  M-->>T: run mora agent listen in the background
  T->>L: starts it, and its turn ends
  L->>M: listen, ticket 0
  M-->>L: waiting, ticket 3
  C->>M: release_scope (its last file)
  Note over M: 30 s with nothing new finished
  L->>M: listen, ticket 3
  M-->>L: work: coder is done with api.go
  L-->>T: exits, which wakes the session
  T->>T: runs the tests
  T->>M: message_session to the coder: "2 tests fail: …"
  T->>L: starts it again
```

Failure path: the hub stops answering → the command retries for a minute → exits 4 → the session is told and doesn't restart it.

## 7. Decisions Log

| ID | Question | Answer | Consequence |
|---|---|---|---|
| D1 | A request reaches a role session nobody is typing in | It starts by itself | R5. A command waits in the background; Claude Code first |
| D2 | Whose requests may it carry out without asking | Only its user's own sessions | R6 |
| D3 | May a role keep a session from changing files | A role can be read-only | R7 |
| D4 | How does it send results back | Up to 2,000 characters | R8 |
| D5 | Does a teammate's request wake your session | No, it waits for you | R9 |
| D6 | Who may lift a read-only mark | Only you | R10 |
| D7 | Only when asked, or also when something happens | Also on finished files | R11 |
| D8 | When does a watching session start | When a session is done, or on a commit | R11 |
| D9 | What stops two watching sessions setting each other off | A limit per 30 minutes | R12: 10 automatic starts |

## 8. Assumptions

| ID | Assumption | Impact if wrong | Accepted? |
|---|---|---|---|
| A1 | A session has one role at a time, changed or dropped by asking it | a session can't be both tester and reviewer | yes |
| A2 | Only that session's own user gives it a role | you can't set up another window from this one | yes |
| A3 | "test runner" means your own session with that role, else a teammate's; several → you're told their names. A role can't be a person's name or `claude 2` | a request goes to nobody until the sender picks | yes |
| A4 | A role ends with its conversation; resume and compaction keep it. One that isn't read-only also ends after 4 hours with no sign of its session | a role is lost after `/clear`, or lingers after a crash | yes |
| A5 | A role is a name of up to 40 characters, with an optional line about it | long names don't fit | yes |
| A6 | Listening is built for Claude Code first; Codex and Cursor role sessions read requests when prompted. Whether mora knows their shell commands as the window their hooks run in is untested | they don't start by themselves, or can't take a role | yes |
| A7 | Only your own sessions' releases and commits start a watching session | a teammate's pushed work isn't tested by itself | yes |
| A8 | Work finished while it was busy arrives in one start, the newest 20 pieces | older pieces are dropped | yes |
| A9 | A session counts as listening for 10 s after it checked in, every 2 s; a newer listener replaces an older one | the board is briefly wrong | yes |
| A10 | A role session may answer a teammate from what it already knows; it asks you before running, looking up or changing anything | a teammate learns something unasked, or waits for no reason | yes |
| A11 | mora changes no permission settings; you allow `mora agent listen` and the role's commands | it stops at a prompt until you do | yes |
| A12 | A session that turns read-only keeps the files it holds and is told to release them | they stay blocked until it does | yes |
| A13 | A reply carries at most 5 messages and 6,000 characters; `mora watch` shows the first 200 of each | long exchanges need several replies | yes |
| A14 | Agents that only have a shell get no roles, because mora can't tell their windows apart without hooks | Aider and the like can't be a test runner | yes |
| A15 | A prompt that begins with `<task-notification>` is a wake, any other was typed. T-MANUAL-04 made this possible; it replaces "the first prompt after an automatic start is the wake" | Claude Code changes that text, or starts a turn for another reason, such as `/loop`: a teammate's request reaches that run, where only the rule holds it back | yes, in its first form |
| A16 | The agent marks a role as watching from your words; a test runner or reviewer watches unless you say otherwise | it runs more, or less, than you meant | yes |
| A17 | 5 seconds is soon enough | slower hand-offs | yes |
| A18 | Listening doesn't count as activity, so files a waiting session holds still lapse | a role session loses files while it waits | yes |
| A19 | The session that asked isn't woken: it reads the answer at its next edit, mora call or prompt | an idle asker sits on the result until you prompt it | yes |
| A20 | A watching session starts after 30 s with nothing new finished | hand-offs are slower; a commit made later starts it again | yes |
| A21 | Requests and answers count towards the limit on messages. That limit is only on unread ones since 2026-12-29 | a busy hand-off hits it | yes |

## 9. Test Plan

Full spec: [session-roles.tests.md](session-roles.tests.md), 79 rows, all built. The manual ones were run on 2026-12-27 with Claude Code 2.1.358. Highest-risk rows:
- T-MANUAL-03: a finished background command wakes an idle session. Passed: about a second after the request, a turn started by itself.
- T-MANUAL-04: what the prompt hook receives on that wake. Found: F11.
- T-MANUAL-05: a test runner and a coder in real sessions. Passed: the runner started about 31 s after the coder's release, and its answer reached the coder's next prompt.
- T-MESSAGEAPI-08: a teammate's message stays out of automatic runs.
- T-ROLES-06: an agent can't lift its own read-only mark.
- T-STARTRULES-10: two watching sessions can't loop for ever.

Where the tests are:

- `internal/state/`: `roles_test.go`, `listen_test.go`, `messages_roles_test.go`, and the simulation in `invariants_test.go`
- `internal/hub/`: `roles_test.go`, `readonly_test.go`, `listen_test.go`, `message_roles_test.go`, `role_text_test.go`
- `internal/cli/`: `role_cmds_test.go`, `listen_cmd_test.go`, `session_roles_test.go`, and T-E2E-06 in `e2e_test.go`
- `internal/adapters/adapters_test.go` (the mark on a prompt), `internal/agentproc/agentproc_test.go` (whether a window still runs)

## 10. Build Plan

| ID | Slice | Components | Depends on | Done when |
|---|---|---|---|---|
| B1 | A session takes a role and starts on a request by itself | Roles (set), RoleAPI (set), RoleCommands (agent role, mcp), AgentText (role reply), StartRules (own messages), ListenAPI, ListenCommand | none | T-MANUAL-03, T-MANUAL-04, T-ROLES-01, T-STARTRULES-01, T-LISTENAPI-01, T-AGENTTEXT-02, T-LISTENCOMMAND-01, T-SEAM-11, T-SEAM-12, T-SEAM-13, T-E2E-06 |
| B2 | The others see the role and can address it | Roles (drop, list), RoleAPI (shown), RoleCommands (status), Messages (by role) | B1 | T-ROLES-02, T-ROLES-03, T-ROLES-04, T-ROLES-05, T-ROLEAPI-01, T-ROLEAPI-02, T-ROLEAPI-03, T-ROLEAPI-04, T-ROLEAPI-05, T-MESSAGES-11, T-MESSAGES-12, T-MESSAGES-13, T-MESSAGES-14, T-ROLECOMMANDS-01, T-ROLECOMMANDS-04 |
| B3 | What a role session may do; teammates wait; long answers | Messages, MessageAPI, AgentText, ListenAPI | B2 | T-MESSAGES-15, T-MESSAGES-16, T-MESSAGES-17, T-STARTRULES-02, T-STARTRULES-14, T-LISTENAPI-03, T-LISTENAPI-04, T-MESSAGEAPI-07, T-MESSAGEAPI-08, T-MESSAGEAPI-09, T-MESSAGEAPI-10, T-AGENTTEXT-01, T-AGENTTEXT-04, T-E2E-09 |
| B4 | Read-only roles | Roles (lock), ReadOnlyGate, RoleAPI, RoleCommands (role drop), AgentText | B2 | T-ROLES-06, T-ROLES-07, T-ROLES-08, T-ROLES-09, T-ROLEAPI-06, T-READONLYGATE-*, T-ROLECOMMANDS-02, T-AGENTTEXT-05, T-E2E-08 |
| B5 | Finished work starts a watching session | StartRules (finished, limit), AgentText | B1 | T-STARTRULES-03, T-STARTRULES-04, T-STARTRULES-05, T-STARTRULES-06, T-STARTRULES-07, T-STARTRULES-08, T-STARTRULES-09, T-STARTRULES-10, T-AGENTTEXT-03, T-AGENTTEXT-06, T-E2E-07 |
| B6 | It holds up: lifetime, second listener, outages, older host | Roles, StartRules, ListenAPI, ListenCommand, RoleCommands | B2, B4, B5 | T-ROLES-10, T-ROLES-11, T-ROLES-12, T-STARTRULES-11, T-STARTRULES-12, T-STARTRULES-13, T-LISTENAPI-02, T-LISTENCOMMAND-02, T-LISTENCOMMAND-03, T-LISTENCOMMAND-04, T-LISTENCOMMAND-05, T-LISTENCOMMAND-06, T-ROLECOMMANDS-03, T-MANUAL-05 |

## 11. Risks, Rollout & Migration

| Risk | Likelihood | Impact | Mitigation | Test |
|---|---|---|---|---|
| A later Claude Code no longer starts a turn when a background command ends, or marks it differently | low | no "starts by itself", or a teammate's request in an automatic run | repeat the manual tests after an upgrade | T-MANUAL-03, T-MANUAL-04 |
| A role session stops at a permission prompt | likely at first | work waits for you | the role reply says what to allow | T-MANUAL-05 |
| A teammate's request reaches an automatic run | low | your machine runs it unasked | held back by mora; the rule | T-MESSAGEAPI-08, T-MESSAGEAPI-09 |
| One of your sessions passes a teammate's request on as its own | low | the same | the rule says to ask first | T-AGENTTEXT-01 |
| Two watching sessions loop | medium | usage | 10 automatic starts per 30 minutes | T-STARTRULES-10 |
| A test runner runs while another session is still editing | medium | wrong failures | it starts when a session is done, and says which | T-STARTRULES-04 |
| A read-only session changes a file through its shell | medium | the change happens | warned afterwards; the role reply says so | T-READONLYGATE-03 |
| Two role sessions keep messaging each other | medium | usage | none in mora since the user removed the send limit: agents are told to answer only what needs an answer, and the user stops one of them | T-E2E-06 |
| A crashed window keeps its role | low | requests wait | the board says not listening; `mora role drop` | T-ROLES-12 |

- **Rollout:** nothing changes until a role is given. A newer clone with an older host is told the host is older.
- **Migration:** none; the hub keeps everything in memory.
- **Rollback:** drop the role, or go back to the previous version.
