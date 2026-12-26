# Session roles: Test Specification

Design: [session-roles.md](session-roles.md)

Rows marked "manual" are run by a person; the rest are automated.

## Roles

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-ROLES-01 | an agent session with no role | it sets "test runner" | it has that role; others get one event, it gets none | | unit | R1, R2 |
| T-ROLES-02 | a session with a role | it sets a role again | a new one replaces it; the same one changes nothing and tells nobody | other name; same name; new line about it | unit | R4, A1 |
| T-ROLES-03 | any session | it sets an unusable name | refused; its role is unchanged | 40 and 41 characters; only control characters; a person's name; `claude 2`; any case | unit | A3, A5 |
| T-ROLES-04 | a call that names no agent window | it sets a role | refused, saying a role belongs to a session | the developer; an unknown id | unit | F8, A14 |
| T-ROLES-05 | a session with a role | it drops it | gone; one event | | unit | R4 |
| T-ROLES-06 | a read-only role | an agent changes or drops it | refused; nothing changes | the session itself: drop, rename, not read-only; another agent of the clone | unit | R10, D6 |
| T-ROLES-07 | a read-only role | its user drops it from a terminal | gone | | unit | R10, D6 |
| T-ROLES-08 | a role that isn't read-only | another agent of the same clone drops or sets it | refused | | unit | A2 |
| T-ROLES-09 | a role | another person drops it | refused | a teammate; the host | unit | A2 |
| T-ROLES-10 | a role | its window starts a conversation | a new one ends the role; a continued one keeps it | clear; startup; resume; compact; resumed in another window | unit | A4, R10 |
| T-ROLES-11 | a role | its session ends and the grace period passes, or the person leaves | gone, read-only or not | | unit | A4 |
| T-ROLES-12 | two roles, one read-only, no sign of either session | 4 hours pass | the plain one is gone, the read-only one stays; listening keeps the plain one | | unit | A4, R10 |

## StartRules

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-STARTRULES-01 | a listening role session | another session of its user sends it a message, and it polls | `work` with the message; the next poll doesn't have it | to its name; to its role | unit | R5, D1 |
| T-STARTRULES-02 | a listening role session | a teammate sends it a message, and it polls | `waiting`; the message stays unread | | unit | R9, D5 |
| T-STARTRULES-03 | a watching session | another of its user's sessions releases its last file, and 30 s pass | `work` naming the session, every file it released since it last held none, and the summary | one release; two, the second emptying it | unit | R11, D8 |
| T-STARTRULES-04 | a watching session | a release leaves its releaser holding files | `waiting` | one of two files; release of nothing | unit | D8 |
| T-STARTRULES-05 | a watching session | something is committed in the clone, and 30 s pass | `work` with the commit; its own commits and releases give none | agent commit; developer commit; its own | unit | R11, D8 |
| T-STARTRULES-06 | a watching session | a teammate releases or commits | `waiting` | | unit | A7 |
| T-STARTRULES-07 | a role that doesn't watch | another session is done | `waiting` | | unit | A16 |
| T-STARTRULES-08 | work finished while nobody polled, or within 30 s of each other | it polls | one start with all of it, the newest 20 | 3 pieces; 25 pieces; a release, then its commit 10 s later | unit | A8, A20 |
| T-STARTRULES-09 | 10 automatic starts in 30 minutes | more work is finished | `waiting` until a start is allowed again, then all of it; messages still arrive | | unit | R12, D9 |
| T-STARTRULES-10 | two watching sessions that release files on every start | they run unattended | they stop after 10 starts | | unit | R12, D9 |
| T-STARTRULES-11 | a polling listener | a second one starts | the older gets `superseded`; the newer goes on | | unit | A9 |
| T-STARTRULES-12 | a polling listener | the role is dropped or the conversation replaced | `stop` | | unit | R4, A4 |
| T-STARTRULES-13 | a session that polled and holds a file | time passes | it counts as listening for 10 s, and the file still lapses | 9 s; 10 s; the idle limit | unit | A9, A18 |
| T-STARTRULES-14 | a listening role session | the only unread message it could read was sent to another of its user's sessions | `waiting`; it is still delivered as today, with a later reply | the other session gone; unread for 30 minutes | unit | R5 |

## Messages

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-MESSAGES-11 | one session with the role "test runner" | a message is sent to "test runner" | it gets it; the sender learns its name and whether it listens | any case | unit | R3, A3 |
| T-MESSAGES-12 | your session and a teammate's share a role | you send to the role | yours gets it; with only the teammate's, theirs does | | unit | R3, A3 |
| T-MESSAGES-13 | two of your sessions share a role | you send to it | refused, naming both | | unit | A3 |
| T-MESSAGES-14 | no session has the role | you send to it | refused, listing sessions with their roles | | unit | R3, A3 |
| T-MESSAGES-15 | a message text | it is sent | up to 2,000 characters accepted, one more refused | 500; 2,000; 2,001; several lines | unit | R8, D4 |
| T-MESSAGES-16 | long unread messages | the reader calls in | at most 5 and 6,000 characters, at least one, oldest first; the rest later | three of 2,000; one of 2,000 then short ones | unit | A13 |
| T-MESSAGES-17 | unread messages from own sessions and a teammate | they are read without teammates' | only the own ones are taken; the other stays unread | | unit | R9 |

## RoleAPI

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-ROLEAPI-01 | a session that sets a role | others look | it shows in their notices, briefing, board and `check_workspace_intents`, with whether it listens | same clone; teammate | integration | R2 |
| T-ROLEAPI-02 | a role being set | the reply is read | it says how work will reach this agent | Claude Code; Codex; Cursor | integration | R5, A6 |
| T-ROLEAPI-03 | `set_role` with no window named | it is called | a tool error that says to run `mora agent role` | direct HTTP registration | integration | F8 |
| T-ROLEAPI-04 | a session | a bad request is posted | 400 or 401 with the error code; no role changes | too long; reserved name; unknown field; no token | integration | R1, A5 |
| T-ROLEAPI-05 | a role session | it starts again after resume or compaction | the briefing says its role and, when not listening, to listen | | integration | R5, A4 |
| T-ROLEAPI-06 | a read-only role | an agent's call changes or drops it | 403 or a tool error; unchanged | MCP; the agent's shell | integration | R10, D6 |

## ReadOnlyGate

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-READONLYGATE-01 | a read-only session | it is about to edit | denied, told to report the change; nothing is claimed | free file; held file; shared file; several files; each agent's hook | integration | R7, D3 |
| T-READONLYGATE-02 | a read-only session | it claims files | refused; a dry run is still answered | `claim_scope`; `mora agent claim`; `check` | integration | R7 |
| T-READONLYGATE-03 | a read-only session | its shell command changes files | the reply warns it about files no other session holds; they are claimed as today | success; failed command; another session edited meanwhile | integration | R7, D3 |
| T-READONLYGATE-04 | a read-only session beside a normal one | the normal one edits | allowed as today | | integration | R7 |
| T-READONLYGATE-05 | a read-only session and an unreachable hub | it edits | allowed with the offline warning | | integration | F13 |
| T-READONLYGATE-06 | a read-only session | it edits a file mora doesn't lease | allowed | ignored by git; outside the clone | integration | R7 |

## ListenAPI

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-LISTENAPI-01 | a role session with a message from its user's other window | `POST /v1/listen` with its agent header | 200 with `work`, a ticket and the text | ticket 0; its ticket | integration | R5 |
| T-LISTENAPI-02 | a session | a bad or anonymous poll | 400 or 401; no known agent gets `stop` | unknown field; no token; no header; malformed header | integration | A14 |
| T-LISTENAPI-03 | a teammate's unread message | the session polls | the message is not in the answer | | integration | R9 |
| T-LISTENAPI-04 | work to report | it is answered | the text says what may be done without asking and to listen again | message; finished work; both | integration | R6, R11 |

## MessageAPI

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-MESSAGEAPI-07 | a role session with a message from its user's other window | it gets a reply it reads | the message is there, marked as its user's, with the role rule | prompt; session start; edit; after edit; mora tool | integration | R6, D2 |
| T-MESSAGEAPI-08 | a role session with a teammate's message | it gets replies | only a typed prompt and a session start that isn't a compaction carry it, marked as a teammate's | typed prompt; resume; a wake; compact; pre-edit; post-edit; mora tool; `mora agent inbox` | integration | R9, D5 |
| T-MESSAGEAPI-09 | a role session with a teammate's message unread | a prompt marked as a wake arrives, then a typed one | the first carries no teammate message; the next does | two wakes before one typed prompt | integration | A15, F11 |
| T-MESSAGEAPI-10 | a session with no role | it gets messages | delivered and worded as before this change | | integration | R6 |

## AgentText

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-AGENTTEXT-01 | messages for a role session and for another | they are written out | a role session reads who each is from and the role rule, including never to pass a teammate's request on; the other reads today's rule | | unit | R6, D2, A10 |
| T-AGENTTEXT-02 | a role just given | its reply is written | it says how work arrives and what to allow | listening agent; prompt-only agent | unit | R5, A6, A11 |
| T-AGENTTEXT-03 | finished work | it is written out | who, which files (capped), the summary or commit, all quoted | release; commit; 30 files; a summary with quotes | unit | R11, A8 |
| T-AGENTTEXT-04 | the standing rules and the `set_role` and `message_session` descriptions | they are written | each under 2,048 characters, and nothing claims that nobody is ever woken | | unit | F7 |
| T-AGENTTEXT-05 | a read-only role | its reply is written | it says edits are denied and that only `/clear` or `mora role drop` in a terminal of their own lifts it; held files are listed | holding files; holding none | unit | R10, A12 |
| T-AGENTTEXT-06 | a watching role | its reply is written | it says what will start it and the limit | | unit | R11, R12 |

## RoleCommands

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-ROLECOMMANDS-01 | an agent's window | `mora agent role` sets and drops | exit 0 and the reply's text; a refusal exits 1, a usage mistake 2 | `--about`; `--drop`; `--json`; no name | integration | R1, R4 |
| T-ROLECOMMANDS-02 | a read-only role | `mora role drop` runs | the request carries the id of the process it runs under, so the hub can tell; a refusal is shown and exits 1 | a terminal; an agent's shell | integration | R10, D6 |
| T-ROLECOMMANDS-03 | a host without the route and tool | the commands and `set_role` run | each says that the host's mora is older | | integration | R1 |
| T-ROLECOMMANDS-04 | roles in a session | `mora status` and `mora role` | each role with its session, listening or not, watching, read-only | `--json`; no roles | integration | R2, A9 |

## ListenCommand

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-LISTENCOMMAND-01 | a hub that answers `waiting` then `work` | the command runs | it prints the text and exits 0 | | integration | R5 |
| T-LISTENCOMMAND-02 | a hub that answers `stop` or `superseded` | the command polls | exit 0 saying so | | integration | R4, A9 |
| T-LISTENCOMMAND-03 | a waiting command | the hub stops answering or the session ends | a minute of retries then exit 4; an ended session exits 5 | recovers within the minute | integration | R5 |
| T-LISTENCOMMAND-04 | a host without the route | the command runs | it says the host is older, exit 1 | | integration | R5 |
| T-LISTENCOMMAND-05 | a hub that keeps answering `waiting` | an hour passes | still waiting; polls are at least 2 s apart | | unit | Q2, F4 |
| T-LISTENCOMMAND-06 | a waiting command | the window that started it is gone | it exits without polling again | | integration | R5, A4 |

## Cross-component

| ID | Seam / Flow | Given | When | Then | Level | Covers |
|---|---|---|---|---|---|---|
| T-SEAM-11 | S1 | a real hub | a role is set over HTTP and over MCP | the state holds it for the calling window | integration | R1 |
| T-SEAM-12 | S9 | a real hub and clone | `mora agent listen` polls | the hub answers every field it sends | integration | R5 |
| T-SEAM-13 | S10 | a real hub and `mora mcp` | `set_role` is called | the role is set for that window | integration | R1 |
| T-E2E-06 | R5 flow | two windows in one clone, one a listening test runner (TestEndToEnd) | the other asks it to run the tests | its listener exits with the request; its answer reaches the asker | e2e | R5, R6, Q1 |
| T-E2E-07 | R11 flow | a watching test runner | the other window edits, then releases its last file | the listener exits naming the file and summary | e2e | R11, R12 |
| T-E2E-08 | R7 flow | a read-only reviewer | it tries to edit; its user runs `mora role drop` | denied, then allowed | e2e | R7, R10 |
| T-E2E-09 | R9 flow | alice's test runner listening | bob asks it for a run | it isn't woken; alice's next prompt there shows the request | e2e | R9 |
| T-MANUAL-03 | R5 flow | manual: Claude Code in VS Code, a background command that ends after the turn | it exits | a new turn starts by itself and reads its output; the command ran under that window's process, so mora knows it | e2e | R5, F5 |
| T-MANUAL-04 | R9 flow | manual: a prompt hook that records its input | that wake happens | note whether the hook fires and what `prompt` holds, and use it for A15 if it tells | e2e | F11, A15 |
| T-MANUAL-05 | R5 flow | manual: a test runner and a coder in real windows | the coder finishes a change | the runner tests it and answers, after you allow its commands once | e2e | R5, F9 |

## Coverage matrix

| Req | Roles | Listening | Messaging | Cross |
|---|---|---|---|---|
| R1 | T-ROLES-01 | | | T-SEAM-11 |
| R2 | T-ROLEAPI-01 | | | |
| R3 | | | T-MESSAGES-11 | |
| R4 | T-ROLES-02 | T-STARTRULES-12 | | |
| R5 | T-ROLEAPI-02 | T-STARTRULES-01 | | T-E2E-06 |
| R6 | | T-LISTENAPI-04 | T-MESSAGEAPI-07 | T-E2E-06 |
| R7 | T-READONLYGATE-01 | | | T-E2E-08 |
| R8 | | | T-MESSAGES-15 | |
| R9 | | T-STARTRULES-02 | T-MESSAGEAPI-08 | T-E2E-09 |
| R10 | T-ROLES-06 | | | T-E2E-08 |
| R11 | | T-STARTRULES-03 | T-AGENTTEXT-03 | T-E2E-07 |
| R12 | | T-STARTRULES-09 | | |
| Q1 | | | | T-E2E-06 |
| Q2 | | T-LISTENCOMMAND-05 | | |
