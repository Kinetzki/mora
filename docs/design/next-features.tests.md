# Release workflow, commit release, wake-up and messages: Test Specification

Design: [next-features.md](next-features.md)

Rows marked "manual" are run by a person; the rest are automated. Rows about waking (B3, B4) and messages (B5) are built. Where a Go test doesn't carry the row's id, the row names it in brackets.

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
| T-WAKESTATE-01 | agent W was denied a file | a new hook asks | `waiting` with a ticket, also when the file is free by then; its next question gets the answer | | unit | R2 |
| T-WAKESTATE-02 | W is waiting | the file is freed and W's hook asks | `ready` with the path, what W wanted it for and how long it waited | release; commit; revert; expiry; unlock; kick of the holder | unit | R2, F1 |
| T-WAKESTATE-03 | W was told `ready` | the hook asks again, W starts, and its turn ends without the file | the same answer again; then `none`, for this hook and the next | | unit | R4, A1 |
| T-WAKESTATE-04 | two hooks of one agent | the older asks; W is prompted | `none` for the older, and for both after the prompt | | unit | R4, A6 |
| T-WAKESTATE-05 | a free file W waits for | another agent takes it before W's hook asks | `waiting`, and that agent is told that W wants the file; `ready` once it is free again. A new denial wakes W again | | unit | R2, R4 |
| T-WAKESTATE-06 | a free file W waits for | W takes it, another conversation starts there, W gets a read-only role, or W's window closes | `none`; nothing is left of a closed window | | unit | R4, A1, A31 |
| T-WAKESTATE-07 | a `mora agent wait` asked about the file | the file is free and the hook asks | `waiting` within 10 s of that question, `ready` later; `none` once that command has told W | 2 s; exactly 10 s; 60 s; two files of one claim, one of them asked about | unit | R4, A15 |
| T-WAKESTATE-08 | the developer was denied | the file frees | their wait is gone, and nobody is woken | | unit | R2, A19 |
| T-WAKESTATE-09 | W holds another file and its hook asks for longer than `ActiveTTL` | time passes | that lease still lapses | | unit | Q2, A17, CLAUDE |
| T-WAKESTATE-10 | waits and a waiting hook | the hook keeps asking for over an hour, W is prompted, the machine sleeps for 8 h, nobody asks for 15 minutes, or the guest leaves | the waits outlive the first three and lapse with the fourth; nothing is left of a guest who left | | unit | R2, A17 |
| T-WAKESTATE-11 | W was denied two files in one claim, and a third in another | they are freed one by one | `waiting` until both of the first claim are free; the other claim doesn't wait for them | both claims free at once: one start, the longest wait first | unit | R4, A22 |
| T-WAKESTATE-12 | W is at work | it reads in a notice that the file is free | `none`; but `ready` when the notice was left out for lack of room, or the file was taken and freed again since | | unit | R4, A1 |
| T-WAKESTATE-13 | two agents wait for one file | it is freed | the first to ask is woken; the other when the first releases it, ends its turn without it, or hasn't taken it after 2 minutes | the first one holds it for over an hour; the first one reads a notice about it | unit | R2, A28 |
| T-WAKESTATE-14 | W gets a role that isn't read-only, and works on for two hours after the denial | its turn ends and the file is free | `ready` | | unit | R2, A17, A31 |
| T-WAKESTATE-15 | W's conversation is resumed in another window | the file is freed | the old window's hook is told `none`, the new one's `ready` | | unit | R2 |
| T-WAKESTATE-16 | two waiting hooks | the hub is started anew from its saved state | they go on with their tickets, and who was woken still goes first | saved by a version that kept only the folded name (TestAWaitSavedByAnOlderMora) | unit | R2, R5, A28 |

## WakeAPI

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WAKEAPI-01 | a denied agent | its hook asks before and after the release | `waiting` with a ticket, then `ready` with the files and a text that names them, how long ago they were denied and what they were wanted for | denied by `claim_scope`; by an edit, which names no reason | integration | R2 |
| T-WAKEAPI-02 | a waiting hook | the agent's next hook arrives, then the waiting one asks | `none` after a prompt, a closed window or another conversation; the wait itself is gone only with the last | compaction and a late `stop` change nothing; nor do other windows and other people | integration | R4, A6 |
| T-WAKEAPI-03 | a session | a bad request is posted | 400 or 401; a call that names no known agent gets `none`, and takes nobody's answer | unknown field; no token; no header; malformed header; a terminal; another person's agent | integration | R5 |
| T-WAKEAPI-04 | an agent that is woken, and one that isn't (TestADenialSaysHowTheAgentHearsThatTheFileIsFree) | each is denied a file | the first is told to end its turn, the second gets the `mora agent wait` command | `claim_scope`; an edit | integration | R2, R5, A14 |

## WakeHook

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WAKEHOOK-01 | the hub answers `waiting` then `ready` | the hook runs | exit 2; stderr has the hub's text; stdout empty | one of the files has uncommitted changes: they are named; git can't tell: they aren't | integration | R2, F3 |
| T-WAKEHOOK-02 | no session, an ended one, a headless run, or another agent program | the hook runs | exit 0 without calling the hub | `sdk-cli`; `sdk-ts`; `sdk-py`; a GitHub workflow; Cursor; `mora hook codex wake` | unit | R5, A14 |
| T-WAKEHOOK-03 | the extension, the desktop app or a terminal | the hook runs | it polls | `claude-vscode`; `claude-desktop`; `cli`; unset under Claude Code's own process | unit | R2, F7, A14 |
| T-WAKEHOOK-04 | no agent id can be found | the hook runs | exit 0 | | unit | R5 |
| T-WAKEHOOK-05 | the hub answers `none` | the hook asks | exit 0 after one question, silent | | integration | R4, A6 |
| T-WAKEHOOK-06 | a waiting hook | its window closes, or the hub is away | it ends with its window, in an outage too; it rides out 8 hours without a hub, and gives up after 30 questions when it never got an answer | the hub is back just before that; the hook is stopped | unit | R5, A18, F15 |
| T-WAKEHOOK-07 | a waiting hook | the clone leaves, is kicked, or joins again | exit 0 at the next question, silent | leave; kick; rejoin | integration | R5 |
| T-WAKEHOOK-08 | an old hub, a gone session, an unknown answer, a panic or bad stdin | the hook runs | exit 0, never 2 | 404; 401; 410; 500; panic; empty payload; a BOM before a good one | unit | R5, F3 |
| T-WAKEHOOK-09 | a hub that keeps answering `waiting` | hours pass | it goes on with the ticket it got; questions are at least 2 s apart | | unit | A8, Q2 |

## ClaudeWiring

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WIRING-01 | a new clone | Claude is installed with `on` | `Stop` holds the old hook and the wake hook with `asyncRewake` and timeout 86400; no other event runs it | | unit | R7, D5, A8 |
| T-WIRING-02 | a clone with the wake hook, or without | it is reinstalled with no choice, `on` or `off` | no choice keeps it; `on` adds once; `off` removes it; other people's hooks stay | | unit | R7, D5 |
| T-WIRING-03 | `mora init` with Claude Code chosen | the questions run | "Go on by itself" is preselected and wires the hook; "Wait for you" doesn't; without Claude Code it is not asked. `mora restart` keeps what was chosen since | host; join | integration | R7, D5, A29 |
| T-WIRING-04 | a clone with the wake hook on or off | `mora doctor`, uninstall, and `--claude-wake maybe` | doctor says which it is and reports no drift, except for a changed timeout; uninstall removes every mora hook; the bad value is a usage error | `mora install`; `host`; `join` | unit | R7, D5 |

## WaitCommand

| ID | Given | When | Then | Probes | Level | Covers |
|---|---|---|---|---|---|---|
| T-WAIT-01 | a released file with uncommitted changes, and one without (TestWaitForTheCommit) | `mora agent wait --committed` runs for both, in the same clone and in a teammate's | exit 3 at the timeout, naming the first file and whose changes they are; exit 0 soon after the commit; without the flag it returns at once | `--json`; a broken git index: exit 1 | integration | R2, A30 |
| T-WAIT-02 | files with changes and without (TestDirtyOfSomeFiles) | git is asked about some of them | only those are looked at | another letter case; `app/[id]/page.tsx`; a deleted, a new and an unknown file | unit | A30 |
| T-WAIT-03 | a file two sessions changed and released, one after the other (TestCommitCompletesTheRecordOfEverySession) | it is committed | both change records get the commit | | unit | A30 |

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
| T-SEAM-06 | S6 | a real hub and a clone with the wake hook | a session is denied a file, ends its turn, and the file is released | the denial promises a start, the installed hook exits 2 with the text, and the edit is then allowed; a headless run and a clone without the hook get the `mora agent wait` command | integration | R2, R7 |
| T-SEAM-07 | S7 | two guests | one polls | it never sees the other's waits | integration | R2 |
| T-SEAM-08 | S8 | the installed command string | it is run as `mora` arguments | it reaches the wake hook | integration | R7, CLAUDE |
| T-SEAM-09 | S9 | a real hub (TestMessagesReachTheMainConversationOnce) | a message sent over HTTP is read through a hook, then the hook runs again | the second reply doesn't have it | integration | R8 |
| T-SEAM-10 | S10 | a host without the routes and the tool (TestMessagesWithAnOlderHost) | the commands run, and the tool is called through `mora mcp` | each says that the host's mora is older | integration | R5, R8 |
| T-E2E-01 | R6 flow | manual: `main` as merged | the workflow is run with v0.1.0 | a downloadable release whose Windows binary hosts a session | e2e | R6, D3 |
| T-E2E-02 | R1 flow | two clones, an agent holding a file in one | it edits and commits | a teammate's agent can claim the file at once | e2e | R1, D1 |
| T-E2E-03 | R2 flow | W denied, its wake hook running (TestEndToEnd) | the holder commits | the hook exits 2 and W's edit is then allowed, with the advice to fetch that commit | e2e | R2 |
| T-E2E-04 | R2 failure path | waiting hooks of the host and of a guest | the session ends | each exits 0 once it hears of it or its clone leaves; nobody is woken | e2e | R5 |
| T-E2E-05 | R8 flow | two people's agents in two clones (TestEndToEnd) | one asks whoever holds a file, the other answers | each reads the other's line at its next prompt or mora call, once | e2e | R8, D9 |
| T-MANUAL-01 | S8 | manual: a throwaway `Stop` hook with `asyncRewake` in Claude Code in VS Code | it exits 2 after the turn has ended | a new turn starts by itself and shows the hook's text | e2e | R2, F3 |
| T-MANUAL-02 | S8 | manual: a `Stop` hook with a timeout of hours | it waits 11 minutes, then exits 2 | the session still wakes | e2e | A8, F4 |
| T-MANUAL-03 | R2 flow | manual: a real Claude Code session with the installed hooks, denied a file another session holds | it ends its turn, the file is released, and nobody types anything | a turn starts within 5 s, and the session finishes its work on top of the other's | e2e | R2, Q1 |

T-MANUAL-03 was run with the file committed, with uncommitted changes left in it, with a question typed while the session waited, and with the session's process killed, which ended the hook within 2 s.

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
| Q1 | | | | | T-MANUAL-03 |
| Q2 | | | T-WAKESTATE-09 | | |
