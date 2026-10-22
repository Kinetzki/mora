# vibe-team

When several developers each run coding agents (Claude Code, Codex, Cursor) on the same repository, the agents can't see each other's work and edit the same files at the same time. vibe-team gives them a shared view. One developer hosts a session on the LAN and teammates join with a link. Every agent claims files before editing; when someone else holds a file, the edit is blocked and the agent is told who holds it and why. When the holder is done, the next person sees a summary of what changed.

## Install

You need Go 1.26 or later and git. From this repository:

```
go install ./cmd/vibe
```

This puts `vibe` in Go's bin folder (`%USERPROFILE%\go\bin` on Windows, `~/go/bin` elsewhere), which must be on your PATH: agent hooks and git hooks call `vibe` by name. Every teammate installs the same version.

## Start a session

In your clone of the shared repository:

```
vibe init
```

This asks a few questions:
1. Host or join.
2. Your name.
3. Which agents you use. Agents found on your machine are pre-selected; use the arrow keys and space, then enter.
4. With Claude Code: how it connects to the session.
   - **Through `.mcp.json`** (recommended): the entry just runs `vibe mcp`, so it holds no address or token and is safe to commit.
   - **Through `claude mcp add`**: registers the hub for this folder only.

   Either way works in the VS Code extension and the `claude` CLI.
5. Hosts only: what happens when a file is held on another branch.

The host gets an invite link like `http://192.168.1.20:7420/j/…` and keeps that terminal open; it shows activity live. Each teammate runs `vibe init` in their own clone, picks **Join** and pastes the link.

The repository needs at least one commit: vibe identifies the project by its first commit, so it can turn away someone who joins from a different repo. In a brand-new repository, `vibe init` offers to create an empty first commit; push it so teammates can clone. Teammates join from a clone of that repository, never from a fresh `git init`.

After joining, restart any agent sessions that were already open so they load the MCP server and hooks.

You can skip the questions with `vibe host` and `vibe join <link>`; see `vibe host -h` for flags.

## Try it alone on one machine

Make two clones and give each terminal its own vibe state folder with `VIBE_HOME` (PowerShell shown):

```powershell
# Terminal 1: the host
git clone <repo-url> C:\tmp\alice; cd C:\tmp\alice
$env:VIBE_HOME = "C:\tmp\vibe-alice"
vibe host --listen 127.0.0.1 --agents none      # or vibe init, then "Just me, on this machine"

# Terminal 2: a guest
git clone <repo-url> C:\tmp\bob; cd C:\tmp\bob
$env:VIBE_HOME = "C:\tmp\vibe-bob"
vibe join <link printed in terminal 1> --agents none

# Terminal 1: stand in for an agent (a wired agent's hooks do this on their own)
vibe agent claim README.md --intent "rewrite the intro"

# Terminal 2
vibe agent claim README.md --intent "fix typos"   # denied, exit code 3
vibe status
```

To see the real thing, run `vibe install claude` (or `codex`, `cursor`) in both clones. Then ask one agent to edit a file and the other to edit the same file: the second is blocked and told who holds it.

## What gets wired up

| Agent | Where vibe writes | Notes |
|---|---|---|
| Claude Code | MCP server `vibe`, set with `--claude-mcp`:<br>• `project` (default): a `.mcp.json` entry that runs `vibe mcp`, approved in `.claude/settings.local.json`<br>• `local`: `claude mcp add --scope local`, kept in `~/.claude.json`<br>Hooks go in `.claude/settings.local.json` | `.mcp.json` mode:<br>• needs no `claude` CLI<br>• follows a re-join without restarting Claude<br>• in a clone you've never opened in Claude Code, accept the workspace-trust prompt once<br>`local` mode uses the `claude` CLI on PATH or the one bundled with the editor extension |
| Codex | a marked `[mcp_servers.vibe]` section in `~/.codex/config.toml` (or `$CODEX_HOME`); hooks in `.codex/hooks.json` | In Codex, run `/hooks` and trust the vibe hooks, or they won't run |
| Cursor | `mcpServers.vibe` in `~/.cursor/mcp.json`; hooks in `.cursor/hooks.json` | |
| git | `pre-commit`, `post-commit`, `pre-push` in `.git/hooks` | Existing hooks are kept and still run first. With `core.hooksPath` (husky, lefthook) vibe prints what to add instead |

- **Backups.** Before vibe changes an existing config file for the first time, it saves a copy next to it as `<file>.vibe-bak`.
- **The token** stays in user-level files (`~/.vibe-team`, your agent configs) and never in the repository.
- **Removing it.** `vibe uninstall all` takes all of this out again.

## How agents and people use it

**Agents** get four MCP tools: `claim_scope`, `release_scope`, `check_workspace_intents` and `broadcast_plan`, plus a short briefing when a session starts. Their hooks enforce the rules even if they never call the tools:
- An edit to a file a teammate holds is denied, with the holder's name and intent.
- An edit to a free file claims it automatically.
- Shell commands that change files (formatters, codegen) are noticed after they run.
- Teammates' updates reach the agent with your next prompt.

**Several agents in one clone** (two Claude Code windows, say) are told apart automatically. Each window is its own process, and vibe recognizes it from both its hooks and its `vibe mcp`.
- A file one window holds is denied to the others, as if a teammate held it.
- `vibe status` shows which window holds what, such as `alice (claude 2)`.
- Each window hears what the others do.
- You yourself are never blocked by your own agents: `vibe agent` from a terminal and the git hooks act for you.

**People** don't claim or release anything by hand. The `vibe` command is for setting up, watching and managing the session:

| Command | What it does |
|---|---|
| `vibe init`, `vibe host`, `vibe join <link>`, `vibe leave` | Start, join or leave a session |
| `vibe status [--watch] [--mine]` | Who holds which files, plans and recent changes |
| `vibe watch` | Follow activity live |
| `vibe log [file]` | Change history |
| `vibe whoami`, `vibe doctor` | This clone's session; check every link in the chain |
| `vibe install`, `vibe uninstall` | Wire or unwire an agent or the git hooks |
| `vibe invite`, `vibe kick <name>`, `vibe unlock <file>`, `vibe end` | Host only: more links, remove someone, free a stuck file, end the session |

Agents that only have a shell (Aider, Gemini CLI, your own loops) use `vibe agent claim|release|plan|check`. Give such an agent the text that `vibe instructions` prints.

Every command takes `--json` where it prints data. Exit codes: 0 ok, 1 error, 2 bad arguments, 3 denied (someone else holds a file), 4 hub unreachable, 5 not joined or session ended.

## Rules worth knowing

- **Claims are all-or-nothing and never wait.** If one file is taken, nothing is claimed.
- **Unused leases end on their own.** A lease ends after 15 minutes without activity. Uncommitted edits stay *parked* (still held) for up to 4 hours, so nobody overwrites work that only exists in one clone.
- **Branches:**
  - On the same branch a held file is always denied. So is a file another of your agents holds in the same clone.
  - Across branches, the host chooses deny (default) or warn.
  - Before an agent edits a file a teammate changed, vibe fetches that teammate's branch (never pulls: your files aren't touched). It then tells the agent exactly what to do: `git pull --rebase`, merge, or wait because the teammate hasn't pushed yet.
  - When an agent releases files whose changes aren't committed or pushed, it's told to commit and push, because teammates can't get the work until then.
- **If the hub is down, agents keep working.** Edits go ahead with a warning and are re-claimed when it's back. Restarting the host means everyone runs `vibe join` with the new link.
- **Plain HTTP:** use vibe-team only on a network you trust, or over a VPN.

## Known gaps

Some agent hook payload fields aren't fully documented by their vendors:
- the file field of Cursor's `Write` tool;
- the exact shape of Codex's `apply_patch` payload.

vibe reads several likely fields. If an agent's edits aren't being blocked, run `vibe doctor` and check `vibe status`: a person marked `[no agent hooks yet]` has an agent whose hooks never called in. The design and its open items are in [docs/flow.md](docs/flow.md).
