# Release workflow, commit release, wake-up and messages: Test Specification

Design: [next-features.md](next-features.md)

Rows marked "manual" are run by a person; the rest are automated. Rows about messages (B5) are built and name their Go tests in brackets.

## VersionCheck

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-VERSION-01 | tags v0.1.0 | a higher version is checked | exit 0 | v0.1.1; v0.2.0; v1.0.0; v0.10.0 above v0.9.0 | unit | R6, D6 |
| T-VERSION-02 | tags v0.2.0 | a version that is not higher is checked | exit 1 naming the newest tag | v0.2.0; v0.1.9; v0.1.10 | unit | R6, D6 |
| T-VERSION-03 | any tags | a malformed version is checked | exit 1 showing the expected form | empty; 0.1.0; v0.1; v01.0.0; v0.1.0-rc.1; v0.1.0 with a space; `v0.1.0;id`; a newline inside | unit | R6, A13 |
| T-VERSION-04 | no tags | any well-formed version is checked | exit 0 | v0.1.0; v3.0.0 | unit | R6, D6 |
| T-VERSION-05 | tags that are not versions, beside v0.1.0 | v0.2.0 is checked | exit 0; the other tags are ignored | `latest`; `v9`; `v9.0.0-rc.1` | unit | R6, A13 |

## ReleaseWorkflow

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WORKFLOW-01 | manual: a run started from a branch other than main | it runs | the check job fails; no tag or release | | e2e | R6, A9 |
| T-WORKFLOW-02 | manual: a failing test on any of the three systems | it runs | nothing is published | gofmt; vet; test; race | e2e | R6, A9 |
| T-WORKFLOW-03 | manual: a finished release | its files are downloaded | six archives and checksums.txt whose sums match; each archive holds the binary, LICENSE and the modules' license files | | e2e | R6, A10, A20 |
| T-WORKFLOW-04 | manual: the Windows binary from a release | `mora version` runs | it prints the typed version | | e2e | R6, D6 |
| T-WORKFLOW-05 | manual: a draft release of the same version exists | it runs | the check job fails and the draft is left as it was | | e2e | R6, A16 |

## CommitRule

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-COMMITRULE-01 | a working agent's edited lease | that agent commits the file clean | freed; event names file and commit | hook lease; MCP claim then edit | unit | R1, D1 |
| T-COMMITRULE-02 | a parked lease | a commit reports the file still modified | it stays parked and marked edited | developer commit; agent commit | unit | R1, A4, F9 |
| T-COMMITRULE-03 | a working agent's lease | that agent commits the file and it still has changes | it stays held and marked edited | | unit | R1, A4 |
| T-COMMITRULE-04 | a parked lease, or one whose agent has no live conversation | a clean commit | freed, as today | | unit | R1, F1 |
| T-COMMITRULE-05 | two working agents' edited leases | the developer commits both files clean | both freed | no agent id; an id the hub has never seen | unit | R1, D4 |
| T-COMMITRULE-06 | a working agent's claimed, unedited lease and a commit that does not include it | the agent commits other files | that lease stays | | unit | R1, D1 |
| T-COMMITRULE-07 | agent A's working lease | agent B of the same guest commits the file clean | it stays with A | | unit | R1, D4 |
| T-COMMITRULE-08 | a lease with no agent named, attached to a live session | a clean commit | freed for that session's agent and for the developer; kept for another agent | | unit | R1, D1 |
| T-COMMITRULE-09 | agent A's lease and an unknown agent id | a clean commit sent with that id | treated as the developer's: freed | | unit | R1, D4 |
| T-COMMITRULE-10 | a `mora agent claim` lease | anyone commits it clean | it stays until released | | unit | R1, CLAUDE, F1 |
| T-COMMITRULE-11 | a request without status | a clean or dirty commit | the same result as before this change | live agent; parked; CLI lease | unit | R5 |
| T-COMMITRULE-12 | a teammate's lease on the same path on another branch | the guest commits clean | only the committer's guest's lease can be freed | | unit | R1, D4 |
| T-COMMITRULE-13 | random operation sequences | each commit is applied | I1 and I2 hold after every step | runSimulation and the fuzz target | unit | R1, A4, D4 |

## CommitAPI

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-COMMITAPI-01 | an agent's lease | its commit is posted with `modified:false` | 200 with the path in `released` | | integration | R1, D1 |
| T-COMMITAPI-02 | a session | a bad request is posted | 400 and no state change | bad sha; bad blob; unknown field; not JSON | integration | R1, R5 |
| T-COMMITAPI-03 | no token or a kicked guest's | the route is called | 401 | | integration | R5 |
| T-COMMITAPI-04 | a path outside the clone among valid ones | it is posted | it is skipped, the others are handled | | integration | R1, F2 |
| T-COMMITAPI-05 | an agent's lease | its commit is posted to the old route | it stays, as today | | integration | R5 |

## PostCommit

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-POSTCOMMIT-01 | a clone in a session | a commit leaves some committed files changed | those are reported modified, the others not | plain; `-a`; path commit with another file staged; a deleted file; a rename | integration | R1, A4, F10 |
| T-POSTCOMMIT-02 | a hub without the new route | a commit | the old route is used and git succeeds | | integration | R5 |
| T-POSTCOMMIT-03 | `git status` fails | a commit | the old route is used | | integration | R5, A4 |
| T-POSTCOMMIT-04 | the hub unreachable | a commit | git succeeds with one warning; later git calls skip the hub | | integration | R5 |

## WakeState

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WAKESTATE-01 | agent W was denied a file | it polls with ticket 0 | `waiting` with a ticket | | unit | R2 |
| T-WAKESTATE-02 | W is waiting | the file is freed and W polls | `ready` with the path | release; commit; expiry; unlock; kick of the holder | unit | R2, F1 |
| T-WAKESTATE-03 | W was told `ready` | it polls again | `none` | | unit | R4, A1 |
| T-WAKESTATE-04 | two hooks of one agent | the older polls | `superseded`; the newer goes on | | unit | R4, A6 |
| T-WAKESTATE-05 | an ended wait | another agent takes the file before W polls | `waiting`, not `ready` | | unit | R2, R4 |
| T-WAKESTATE-06 | an ended wait | W claims the file, or `EndWake` runs, then W polls | `none` | | unit | R4, A1 |
| T-WAKESTATE-07 | a wait a `mora agent wait` polled | the file frees within 10 s of that poll, or later | not ended within; ended later | 2 s; exactly 10 s; 60 s | unit | R4, A15 |
| T-WAKESTATE-08 | the developer was denied | the file frees | no ended wait is recorded | | unit | R2, A19 |
| T-WAKESTATE-09 | W holds another file and polls for longer than `ActiveTTL` | time passes | that lease still lapses | | unit | Q2, A17, CLAUDE |
| T-WAKESTATE-10 | waits and a waiting hook | `EndWake` runs, the guest leaves, or nothing polls for `WaiterTTL` | the hook and ended waits are gone, and a blocked wait survives `EndWake`; polled waits outlive `WaiterTTL` | | unit | R2, A17, A21 |
| T-WAKESTATE-11 | W was denied two files in one claim | one frees, W polls, then the other frees | `waiting` after the first; `ready` with both after the second | two separate claims give two wakes | unit | R4, A22 |

## WakeAPI

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WAKEAPI-01 | a denied agent | `/v1/wake` with its agent header | the state's answer as JSON | | integration | R2 |
| T-WAKEAPI-02 | a polling hook | that agent's `prompt`, `session-start` or `session-end` hook arrives, then it polls | `superseded` or `none` | | integration | R4, A6 |
| T-WAKEAPI-03 | a session | a bad request is posted | 400 or 401; no header gives `none` | bad session id; unknown field; no token; no header; malformed header | integration | R5 |

## WakeHook

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WAKEHOOK-01 | the hub answers `waiting` then `ready` | the hook runs | exit 2; stderr names the files; stdout empty | one path; several | integration | R2, F3 |
| T-WAKEHOOK-02 | no session, an ended one, or a headless run | the hook runs | exit 0 without calling the hub | `sdk-cli`; `sdk-ts` | unit | R5, A14 |
| T-WAKEHOOK-03 | the extension or a terminal | the hook runs | it polls | `claude-vscode`; unset | unit | R2, F7, A14 |
| T-WAKEHOOK-04 | no agent id can be found | the hook runs | exit 0 | | unit | R5 |
| T-WAKEHOOK-05 | the hub answers `none` or `superseded` | the hook polls | exit 0, silent | | integration | R4, A6 |
| T-WAKEHOOK-06 | a waiting hook | polls fail | two failures then an answer goes on; three in a row exit 0 | | integration | R5, A18 |
| T-WAKEHOOK-07 | a waiting hook | the session file is removed or its token changes | exit 0 at the next poll | leave; kick; rejoin | integration | R5 |
| T-WAKEHOOK-08 | an old hub, a gone session, a panic or bad stdin | the hook runs | exit 0, never 2 | 404; 401; panic; empty payload; BOM | unit | R5, F3 |
| T-WAKEHOOK-09 | a hub that keeps answering `waiting` | 4 h pass | exit 0; calls are at least 2 s apart | | unit | A8, Q2 |

## ClaudeWiring

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WIRING-01 | a new clone | Claude is installed with `on` | `Stop` holds the old hook and the wake hook with `asyncRewake` and timeout 14400 | | unit | R7, D5, A8 |
| T-WIRING-02 | a clone with the wake hook, or without | it is reinstalled with no choice, `on` or `off` | no choice keeps it; `on` adds once; `off` removes it; other people's hooks stay | | unit | R7, D5 |
| T-WIRING-03 | `mora init` with Claude Code chosen | the questions run | "No" is preselected; "Yes" wires the hook; without Claude it is not asked | host; join | integration | R7, D5 |
| T-WIRING-04 | a clone with the wake hook on or off | `mora doctor`, uninstall, and `--claude-wake maybe` | doctor reports no drift; uninstall removes every mora hook; the bad value is a usage error | | unit | R7, D5 |

## Messages

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-MESSAGES-01 | two open sessions (TestAMessageReachesTheSessionItNamesOnce) | one messages the other | that session reads it once, with the sender's name; the person's other session doesn't get it | | unit | R8, D9 |
| T-MESSAGES-02 | several people and sessions (TestWhoAMessageIsFor) | a message is addressed by name | it goes to the one session that fits, or fails and lists who is there | full name; person with one, no or several sessions; other window; any case; unknown name; yourself; another person's label | unit | R8, D9 |
| T-MESSAGES-03 | a held, parked, shared, free or own file (TestAMessageToWhoeverHoldsTheFile, TestEveryHolderOfAFileGetsTheMessage) | a message is sent to its holder | the holder reads it with the file's name; a parked file's owner reads it in any session; the others fail with the reason | two holders on two branches; one of them at a limit | unit | R8, A27 |
| T-MESSAGES-04 | a message for a session that can't read it (TestAMessageIsNotLostWithItsSession, TestAMessageForYourClosedWindowIsNotReadBackToYou) | another session of that person calls in | it reads the message, marked as meant for the first; the window that wrote it never does | nobody open; closed before or after sending; resumed in another window, or in the one that wrote it; unread for 30 minutes; known through MCP only | unit | R8, A25 |
| T-MESSAGES-05 | the limits (TestMessageLimits) | one more message is sent | it fails and says how many there are; it works again once some are read | 5 unread from one sender; the most unread in all; 200 rounds of two agents that read and answer, and five sessions of one person sending 60 between them: none is refused | unit | R8, A23 |
| T-MESSAGES-06 | a text (TestMessageText, TestAMessageNeedsOneAddress) | it is sent | one clean line; an empty or too long one, and one with no address or two, is refused | several lines; control characters; 500 and 501 characters; characters longer than a byte | unit | R8, A24 |
| T-MESSAGES-07 | more unread messages than one reply carries (TestMessagesComeAFewAtATime) | the session calls in | five, oldest first, and how many are left; the rest with the next call | | unit | R8, A24 |
| T-MESSAGES-08 | three people (TestMessagesShowInBothPeoplesFeedOnly) | one messages another | the feed shows it to those two; notices show it to nobody | | unit | R8, A26 |
| T-MESSAGES-09 | unread messages to and from a person (TestLeavingAndMessages) | that person leaves | the ones for them are gone, the ones from them are still read | | unit | R8 |
| T-MESSAGES-10 | random operation sequences (runSimulation, FuzzStateInvariants) | messages are sent and read among them | each is read at most once, by the right person; no cap is passed | | unit | R8, A23 |

## MessageAPI

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-MESSAGEAPI-01 | an unread message (TestMessagesReachTheMainConversationOnce) | the agent gets a reply it reads | the message is in it once, with the rule on what an agent may do about it, and before the board | prompt; session start; edit allowed; edit denied; after an edit; a mora tool; and not used up by `shell-diff`, `stop` or `rehydrate` | integration | R8, D9 |
| T-MESSAGEAPI-02 | the tool (TestMessageSessionTool) | it is called | it says who gets the message and that nobody is woken; a mistake is a tool error that names it | person; nobody open; file by absolute path; unknown name; no address or two; empty; too long; bad path; free file | integration | R8, D9 |
| T-MESSAGEAPI-03 | the two routes (TestMessageEndpoints) | they are called | 200, 400, 401, 404 `not_found` or 409 `limit`; an empty inbox is an empty list | unknown field; no token | integration | R8, R5 |
| T-MESSAGEAPI-04 | an agent holding a file (TestSendingAMessageKeepsAnAgentsFiles) | it sends a message, or only reads its inbox | sending keeps the file; reading doesn't | | integration | R8, CLAUDE |
| T-MESSAGEAPI-05 | messages of every kind (TestInboxText) | they are written out for the agent | sender, age, file, who it was meant for and how many are left, with quotes made safe | | unit | R8 |
| T-MESSAGEAPI-06 | the briefing and the standing rules (TestBriefingNamesWhoCanBeMessaged, TestInstructionsFitWhatClaudeCodeKeeps) | a session starts | it says who else is here; the rules stay under 2,048 characters | alone; two others | unit | R8, F13 |

## MessageCommands

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-MESSAGECMD-01 | two joined clones (TestMessageCommands) | the commands are run | a message is left, read once, and printed with who and when; a mistake exits 2, a refusal 1, after leaving 5 | `--holder-of`; `--json`; no text; a file outside the clone; unknown name; free file | integration | R8 |
| T-MESSAGECMD-02 | an agent's window that runs them (TestMessageCommandsActForTheAgentThatRunsThem) | it sends, and gets an answer | the message names the window; the answer reaches that window and not the person's terminal | | integration | R8 |

## Cross-component

| ID | Seam / Flow | Given | When | Then | Level | Covers |
|---|---|---|---|---|---|---|
| T-SEAM-01 | S1 | the repository's tags | the check job's command runs with a taken version | it fails with VersionCheck's message | integration | R6 |
| T-SEAM-02 | S2 | manual: a passing run | the release step runs | tag at the built commit, published release, generated notes | e2e | R6, F11 |
| T-SEAM-03 | S3 | a real hub and clone | PostCommit posts a commit | the hub frees what CommitRule says | integration | R1, F10 |
| T-SEAM-04 | S4 | a commit posted with an agent header | the hub handles it | the state receives that agent and `StatusKnown` | integration | R1, F2 |
| T-SEAM-05 | S5 | W waits on a file | a commit frees it | W's next poll is `ready` | unit | R1, R2 |
| T-SEAM-06 | S6 | a real hub | the hook's requests are decoded | every field is accepted and answered | integration | R2 |
| T-SEAM-07 | S7 | two guests | one polls | it never sees the other's waits | integration | R2 |
| T-SEAM-08 | S8 | the installed command string | it is run as `mora` arguments | it reaches the wake hook | integration | R7, CLAUDE |
| T-SEAM-09 | S9 | a real hub (TestMessagesReachTheMainConversationOnce) | a message sent over HTTP is read through a hook, then the hook runs again | the second reply doesn't have it | integration | R8 |
| T-SEAM-10 | S10 | a host without the routes and the tool (TestMessagesWithAnOlderHost) | the commands run, and the tool is called through `mora mcp` | each says that the host's mora is older | integration | R5, R8 |
| T-E2E-01 | R6 flow | manual: `main` as merged | the workflow is run with v0.1.0 | a downloadable release whose Windows binary hosts a session | e2e | R6, D3 |
| T-E2E-02 | R1 flow | two clones, an agent holding a file in one | it edits and commits | a teammate's agent can claim the file at once | e2e | R1, D1 |
| T-E2E-03 | R2 flow | W denied, its wake hook running | the holder commits | the hook exits 2 within 5 s and W's edit is then allowed | e2e | R2, Q1 |
| T-E2E-04 | R2 failure path | a waiting hook | the hub ends | the hook exits 0 and nothing is woken | e2e | R5 |
| T-E2E-05 | R8 flow | two people's agents in two clones (TestEndToEnd) | one asks whoever holds a file, the other answers | each reads the other's line at its next prompt or mora call, once | e2e | R8, D9 |
| T-MANUAL-01 | S8 | manual: a throwaway `Stop` hook with `asyncRewake` in Claude Code in VS Code | it exits 2 after the turn has ended | a new turn starts by itself and shows the hook's text | e2e | R2, F3 |
| T-MANUAL-02 | S8 | manual: a `Stop` hook with timeout 14400 | it waits 11 minutes, then exits 2 | the session still wakes | e2e | A8, F4 |

## Coverage matrix

| Req | Release | Commit release | Wake | Messaging | Cross |
|---|---|---|---|---|---|
| R1 | | T-COMMITRULE-01 | | | T-E2E-02 |
| R2 | | | T-WAKESTATE-02 | | T-E2E-03 |
| R4 | | | T-WAKESTATE-03 | | |
| R5 | | T-POSTCOMMIT-02 | T-WAKEHOOK-08 | T-MESSAGEAPI-03 | T-E2E-04 |
| R6 | T-VERSION-01 | | | | T-E2E-01 |
| R7 | | | T-WIRING-01 | | T-SEAM-08 |
| R8 | | | | T-MESSAGES-01 | T-E2E-05 |
| Q1 | | | | | T-E2E-03 |
| Q2 | | | T-WAKESTATE-09 | | |
