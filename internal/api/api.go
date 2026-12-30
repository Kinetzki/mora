// Package api is the JSON contract between the hub and its clients (the mora
// CLI, its agent hooks and git hooks). Changing a field is a protocol change:
// bump Version and keep old clients working or reject them clearly.
package api

import "time"

// Version is the protocol version. Clients send it in VersionHeader and the
// hub rejects a mismatch with 426 and ErrorCodeUpgrade.
const Version = "1"

const (
	VersionHeader = "Mora-Protocol"
	MaxBodyBytes  = 1 << 20
	// AgentHeader names the running agent (one Claude Code window, say) that
	// a hook or mora mcp call comes from, as "<program>:<pid>:<start time>".
	// One developer's agents then can't edit the same file at once. Calls
	// for the developer (people, git hooks) leave it out.
	AgentHeader = "Mora-Agent"
	// BranchHeader is the branch that the clone, or the work tree a call is about,
	// is on, path-escaped. mora mcp sends it, because MCP tool calls carry none.
	BranchHeader = "Mora-Branch"
	// RanHeader is how long the shell command ran that a hook reports changed
	// files after, in milliseconds. The hub then knows who else was at work.
	RanHeader = "Mora-Ran"
	// WakesHeader is "1" when the calling agent is started again once files it
	// was denied are free, so it needn't be told how to wait for them.
	WakesHeader = "Mora-Wakes"
	// TreeHeader names the linked git work tree inside the clone that a call is
	// about, as its path there, path-escaped. A file in it is the clone's file on
	// another branch, so the call names it by the path it has in the clone. Calls
	// about the clone itself leave this out.
	TreeHeader = "Mora-Tree"
	// CompleteHeader is "1" when the stop hook of a linked work tree lists all
	// files modified there. The body can't say so: an older hub knows no work
	// trees, and would free what is still modified in the clone itself.
	CompleteHeader = "Mora-Complete"
)

// Error codes in ErrorBody. Each maps to one CLI exit code.
const (
	ErrorCodeBadRequest   = "bad_request"
	ErrorCodeUnauthorized = "not_joined"
	ErrorCodeForbidden    = "forbidden"
	ErrorCodeNotFound     = "not_found"
	ErrorCodeConflict     = "conflict"
	ErrorCodeLimit        = "limit"
	ErrorCodeUpgrade      = "upgrade_required"
	ErrorCodeInternal     = "internal"
)

// ErrorBody is the body of every non-2xx response.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// JoinRequest exchanges an invite code for a guest token.
type JoinRequest struct {
	Invite          string `json:"invite"`
	Name            string `json:"name"`
	RepoFingerprint string `json:"repoFingerprint"`
	RepoRoot        string `json:"repoRoot"` // the guest's clone, so the hub can relativize absolute paths agents send
	ClientVersion   string `json:"clientVersion"`
}

type JoinResponse struct {
	GuestID           string `json:"guestId"`
	Name              string `json:"name"`
	Token             string `json:"token"`
	SessionID         string `json:"sessionId"`
	HostName          string `json:"hostName"`
	CrossBranch       string `json:"crossBranch"`
	IntegrationBranch string `json:"integrationBranch"`
}

// Holder is someone else's lease as a client sees it: a teammate's, or (Self)
// one of the caller's other running agents'.
type Holder struct {
	Name     string `json:"name"`
	Agent    string `json:"agent,omitempty"` // which of their agents, such as "claude 2"
	Self     bool   `json:"self,omitempty"`
	Branch   string `json:"branch"`
	Intent   string `json:"intent"`
	Parked   bool   `json:"parked,omitempty"`
	HeldSecs int64  `json:"heldSecs"`
	LeftSecs int64  `json:"leftSecs"`
}

// Record is a change record: who last changed a file and where the change lives.
type Record struct {
	ID       uint64    `json:"id"`
	Path     string    `json:"path"`
	Name     string    `json:"name"`
	Branch   string    `json:"branch"`
	Summary  string    `json:"summary,omitempty"`
	Diffstat string    `json:"diffstat,omitempty"`
	Commit   string    `json:"commit,omitempty"`
	Blob     string    `json:"blob,omitempty"`
	Pushed   bool      `json:"pushed,omitempty"`
	Settled  bool      `json:"settled,omitempty"`
	At       time.Time `json:"at"`
}

// PathResult is one path of a claim, check or edit report.
type PathResult struct {
	Path     string   `json:"path"`
	Outcome  string   `json:"outcome"` // granted, renewed, co-leased, denied, skipped, conflict, shared (never locked)
	LeaseID  uint64   `json:"leaseId,omitempty"`
	Holders  []Holder `json:"holders,omitempty"`
	Records  []Record `json:"records,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// Event is one feed entry.
type Event struct {
	Seq     uint64    `json:"seq"`
	Type    string    `json:"type"`
	Actor   string    `json:"actor,omitempty"`
	Paths   []string  `json:"paths,omitempty"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

// Notices are feed events for the caller's channel, attached to most responses.
type Notices struct {
	Events []Event `json:"events,omitempty"`
	More   int     `json:"more,omitempty"`
	Gap    bool    `json:"gap,omitempty"`
}

// ClaimRequest serves mora agent claim (Source "cli") and mora agent check (DryRun).
type ClaimRequest struct {
	Paths    []string `json:"paths"`
	Intent   string   `json:"intent,omitempty"`
	Branch   string   `json:"branch,omitempty"`
	HoldSecs int64    `json:"holdSecs,omitempty"`
	DryRun   bool     `json:"dryRun,omitempty"`
}

type ClaimResponse struct {
	Granted bool         `json:"granted"`
	Paths   []PathResult `json:"paths"`
	Notices Notices      `json:"notices"`
}

// WaitRequest serves mora agent wait, which repeats it until Granted. Each one
// keeps the caller in line for the files; it claims and renews nothing.
type WaitRequest struct {
	Paths  []string `json:"paths"`
	Branch string   `json:"branch,omitempty"`
}

type WaitResponse struct {
	Granted bool         `json:"granted"` // nothing blocks the files now
	Yield   bool         `json:"yield"`   // waiting won't help: the caller has to release a file first, as Warnings say
	Paths   []PathResult `json:"paths"`
}

type ReleaseRequest struct {
	Paths   []string `json:"paths,omitempty"`
	All     bool     `json:"all,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Force   bool     `json:"force,omitempty"`
}

type ReleaseResponse struct {
	Released    []string `json:"released"`
	Recorded    []string `json:"recorded"`
	Uncommitted []string `json:"uncommitted,omitempty"` // released with uncommitted edits: teammates can't get them
	Unpushed    []string `json:"unpushed,omitempty"`    // committed but not seen pushed
	Notices     Notices  `json:"notices"`
}

type PlanRequest struct {
	Paths   []string `json:"paths"`
	Summary string   `json:"summary"`
}

type PlanOverlap struct {
	Path     string   `json:"path"`
	Holders  []Holder `json:"holders,omitempty"`
	Planners []string `json:"planners,omitempty"`
}

type PlanResponse struct {
	Overlaps []PlanOverlap `json:"overlaps"`
	Notices  Notices       `json:"notices"`
}

// TaskRequest declares what the calling agent is working on.
type TaskRequest struct {
	Description string `json:"description"`
}

type TaskResponse struct {
	Previous string   `json:"previous,omitempty"` // the task this one replaced
	Holding  []string `json:"holding,omitempty"`  // files still held from that task
	Others   string   `json:"others,omitempty"`   // what everyone else is working on and holds, for the agent to read
	Notices  Notices  `json:"notices"`
}

// RoleRequest gives the calling agent's session a role in place of any it has.
// With no Role it drops one: the caller's own, or that of the session Target
// names.
type RoleRequest struct {
	Role     string `json:"role,omitempty"`
	About    string `json:"about,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Watch    bool   `json:"watch,omitempty"`
	Target   string `json:"target,omitempty"`
}

type RoleResponse struct {
	Role    string   `json:"role,omitempty"`    // the role that was given; "" when one was dropped
	Holding []string `json:"holding,omitempty"` // files the session holds and, being read-only now, has to release
	Text    string   `json:"text"`              // what the role means for the session, in words for its agent
}

// Role is what one of a person's running agents is for.
type Role struct {
	Name      string `json:"name"`
	Instance  string `json:"instance"`        // which of their running agents, such as "claude 2"
	Agent     string `json:"agent,omitempty"` // which coding agent that is, such as "claude"
	Role      string `json:"role"`
	About     string `json:"about,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"` // mora denies its edits
	Watch     bool   `json:"watch,omitempty"`    // work its user's other sessions finish starts it
	Listening bool   `json:"listening"`          // it waits for work right now
	Paused    bool   `json:"paused,omitempty"`   // finished work has started that user's sessions as often as it may for now
	ForSecs   int64  `json:"forSecs"`
}

// ListenRequest is one question of the command that waits for work in the
// background of a session with a role. Ticket is 0 in its first one, and then
// what the last answer gave.
type ListenRequest struct {
	Ticket uint64 `json:"ticket"`
}

type ListenResponse struct {
	State  string `json:"state"` // one of the Listen constants
	Ticket uint64 `json:"ticket,omitempty"`
	Text   string `json:"text,omitempty"` // with ListenWork: what there is to do, in words for the agent
}

const (
	ListenWaiting    = "waiting"
	ListenWork       = "work"
	ListenStop       = "stop"       // the session has no role
	ListenSuperseded = "superseded" // a newer command waits for the same session
)

// WakeRequest is one question of the command that waits, once an agent's turn is
// over, for files that agent was denied. Ticket is 0 in its first one, and then
// what the last answer gave.
type WakeRequest struct {
	Ticket uint64 `json:"ticket"`
}

type WakeResponse struct {
	State  string   `json:"state"` // one of the Wake constants
	Ticket uint64   `json:"ticket,omitempty"`
	Text   string   `json:"text,omitempty"`  // with WakeReady: what is free, in words for the agent
	Files  []string `json:"files,omitempty"` // with WakeReady
}

const (
	WakeWaiting = "waiting"
	WakeReady   = "ready"
	WakeNone    = "none" // that command has nothing to wait for, or a newer one does
)

// LaneRequest asks for the turn on a lane: something only one of a person's
// sessions can use at a time, such as a build or an editor. Repeating it with
// the ticket the last answer gave says where that stands, and keeps the place.
type LaneRequest struct {
	Lane   string   `json:"lane"`
	Ticket uint64   `json:"ticket,omitempty"`
	What   string   `json:"what,omitempty"`   // the command, or what the turn is for
	First  bool     `json:"first,omitempty"`  // before everyone who waits without it
	Hold   bool     `json:"hold,omitempty"`   // the agent has the turn until it gives it up, with no command behind it
	Within []string `json:"within,omitempty"` // lanes whose turn the command has already, because it runs inside theirs
}

type LaneResponse struct {
	State  string   `json:"state"` // one of the Lane constants
	Ticket uint64   `json:"ticket,omitempty"`
	Ahead  int      `json:"ahead"` // how many go before, the one whose turn it is included
	Now    LaneUser `json:"now"`
}

const (
	LaneYours   = "yours"
	LaneWaiting = "waiting"
	LaneLost    = "lost" // the ticket isn't known any more
)

// LaneUser is someone who has the turn on a lane or waits for it.
type LaneUser struct {
	Instance string `json:"instance,omitempty"` // which of the person's agents, such as "claude 2"; "" for the person
	What     string `json:"what,omitempty"`
	Hold     bool   `json:"hold,omitempty"`
	ForSecs  int64  `json:"forSecs"`
}

// LaneLeaveRequest gives a turn or a place in line back, with Run when it was a
// command that ended. Without a ticket an agent gives up the turn it holds, and
// a person ends whoever's turn it is.
type LaneLeaveRequest struct {
	Lane   string   `json:"lane"`
	Ticket uint64   `json:"ticket,omitempty"`
	Run    *LaneRun `json:"run,omitempty"`
}

// LaneRun is how the last command in a lane ended, and what it ran on.
type LaneRun struct {
	Instance    string   `json:"instance,omitempty"`
	What        string   `json:"what,omitempty"`
	Exit        int      `json:"exit"`
	TookSecs    int64    `json:"tookSecs"`
	AgoSecs     int64    `json:"agoSecs,omitempty"`
	Head        string   `json:"head,omitempty"`        // the commit it ran on
	Uncommitted int      `json:"uncommitted,omitempty"` // files with uncommitted changes it ran on as well
	Changed     []string `json:"changed,omitempty"`     // files that changed while it ran
	Ticket      uint64   `json:"ticket,omitempty"`      // names the run
}

// Lane is one lane of the reader's own on the board.
type Lane struct {
	Lane    string     `json:"lane"`
	Now     *LaneUser  `json:"now,omitempty"`
	Waiting []LaneUser `json:"waiting,omitempty"`
	Last    *LaneRun   `json:"last,omitempty"`
}

// MessageRequest sends a message to another agent session: To names it, or
// HolderOf is a file whose holder it is for. Exactly one of them is set.
type MessageRequest struct {
	To       string `json:"to,omitempty"`
	HolderOf string `json:"holderOf,omitempty"`
	Text     string `json:"text"`
}

type MessageResponse struct {
	Sent []Recipient `json:"sent"`
}

// Recipient is where a message went, such as "bob (claude 1)".
type Recipient struct {
	Name      string `json:"name"`
	Open      bool   `json:"open"`                // false: no conversation is open there, so the person's next session reads it
	Role      string `json:"role,omitempty"`      // what that session is for
	Own       bool   `json:"own,omitempty"`       // it is another of the sender's own sessions
	Listening bool   `json:"listening,omitempty"` // it waits for work, which starts it when Own is set too
	Idle      bool   `json:"idle,omitempty"`      // it finished its turn and reads nothing until its user types there
}

// TellRequest is what a person typed for their own sessions: the one To names,
// or TellAll. The hub refuses it from an agent, because a session follows it like
// a prompt.
type TellRequest struct {
	To   string `json:"to"`
	Text string `json:"text"`
}

const TellAll = "all"

// InboxResponse hands the calling agent messages it hasn't read, each once.
type InboxResponse struct {
	Messages []Message `json:"messages"`
	More     int       `json:"more,omitempty"` // unread ones left for the next call
}

type Message struct {
	From    string `json:"from"`
	Own     bool   `json:"own,omitempty"`  // it comes from another of the caller's user's own sessions
	User    bool   `json:"user,omitempty"` // the caller's user wrote it themselves
	For     string `json:"for,omitempty"`  // the caller's fellow agent it was meant for, such as "claude 2"
	Path    string `json:"path,omitempty"` // the file, when it was sent to whoever holds it
	Text    string `json:"text"`
	AgeSecs int64  `json:"ageSecs"`
}

// Lease is one row of the board.
type Lease struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Instance string `json:"instance,omitempty"` // which of the holder's running agents, such as "claude 2"
	Agent    string `json:"agent,omitempty"`
	Branch   string `json:"branch"`
	Intent   string `json:"intent"`
	Auto     bool   `json:"auto,omitempty"`
	Source   string `json:"source"` // agent or cli
	Edited   bool   `json:"edited,omitempty"`
	Parked   bool   `json:"parked,omitempty"`
	HeldSecs int64  `json:"heldSecs"`
	LeftSecs int64  `json:"leftSecs"`
	Waiting  int    `json:"waiting,omitempty"`
}

type Plan struct {
	Name     string   `json:"name"`
	Paths    []string `json:"paths"`
	Summary  string   `json:"summary"`
	LeftSecs int64    `json:"leftSecs"`
}

// Task is what one running agent says it is working on.
type Task struct {
	Name     string `json:"name"`
	Instance string `json:"instance,omitempty"` // which of their running agents, such as "claude 2"
	Task     string `json:"task"`
	ForSecs  int64  `json:"forSecs"`
	IdleSecs int64  `json:"idleSecs,omitempty"` // since that agent finished its turn; 0 while it is at work
}

type Guest struct {
	Name      string `json:"name"`
	Host      bool   `json:"host,omitempty"`
	Hooks     bool   `json:"hooks"` // false: no agent hook has called in, so edits are unprotected
	LastSeenS int64  `json:"lastSeenSecs"`
}

type StatusResponse struct {
	SessionID         string   `json:"sessionId"`
	HostName          string   `json:"hostName"`
	HubVersion        string   `json:"hubVersion,omitempty"` // of the mora the hub runs
	You               string   `json:"you"`
	CrossBranch       string   `json:"crossBranch"`
	IntegrationBranch string   `json:"integrationBranch"`
	Guests            []Guest  `json:"guests"`
	Leases            []Lease  `json:"leases"`
	Plans             []Plan   `json:"plans"`
	Tasks             []Task   `json:"tasks"`
	Roles             []Role   `json:"roles"`
	Lanes             []Lane   `json:"lanes,omitempty"` // the reader's own
	Records           []Record `json:"records"`
	Notices           Notices  `json:"notices"`
}

type LogResponse struct {
	Records []Record `json:"records"`
}

type FeedResponse struct {
	Events []Event `json:"events"`
	Gap    bool    `json:"gap,omitempty"`
	Last   uint64  `json:"last"`
}

// HookRequest is what mora hook sends for every agent hook event. Paths are
// already repo-relative and slash-separated.
type HookRequest struct {
	Session  string            `json:"session"`
	Agent    string            `json:"agent"`
	Source   string            `json:"source,omitempty"` // session-start: how the conversation began, such as startup or resume; prompt: SourceWake when the user didn't type it; stop: SourceFinished
	Branch   string            `json:"branch,omitempty"`
	Paths    []string          `json:"paths,omitempty"`
	Dirty    []string          `json:"dirty,omitempty"`    // stop, session-start: files modified vs HEAD
	Diffstat map[string]string `json:"diffstat,omitempty"` // by path
	Complete bool              `json:"complete,omitempty"` // Dirty was not truncated
}

// SourceWake marks a prompt that no user typed: a background command of the
// agent's ended, or another session wrote to it, which started a turn.
const SourceWake = "wake"

// SourceFinished marks the end of a turn that left nothing running, so the agent
// does nothing until someone prompts it. Without it the agent may only be
// waiting for its own background work, and an older mora can't tell.
const SourceFinished = "finished"

// ListenCommand is what a session with a role runs in its background to be
// started when there is work.
const ListenCommand = "mora agent listen"

// HookResponse tells the hook what to say to the agent. Context is plain text
// for the agent; Deny blocks the edit with Reason.
type HookResponse struct {
	Deny    bool         `json:"deny,omitempty"`
	Reason  string       `json:"reason,omitempty"`
	Context string       `json:"context,omitempty"`
	Paths   []PathResult `json:"paths,omitempty"`
	Trees   []string     `json:"trees,omitempty"` // stop: the work trees with changes that files are held for; "" is the clone itself
}

// CommitRequest comes from the post-commit git hook.
type CommitRequest struct {
	Sha    string       `json:"sha"`
	Branch string       `json:"branch"`
	Files  []CommitFile `json:"files"`
}

type CommitFile struct {
	Path string `json:"path"`
	Blob string `json:"blob,omitempty"`
}

type CommitResponse struct {
	Released []string `json:"released"`
}

// PushRequest comes from the pre-push git hook.
type PushRequest struct {
	Shas  []string `json:"shas"`
	Paths []string `json:"paths"`
}

// CheckFilesResponse answers pre-commit and pre-push: files that someone
// else holds, as warnings.
type CheckFilesResponse struct {
	Warnings []string `json:"warnings"`
}

type CheckFilesRequest struct {
	Paths []string `json:"paths"`
}

type SettleRequest struct {
	Records []uint64 `json:"records"`
}

type InviteRequest struct {
	ExpiresSecs int64  `json:"expiresSecs,omitempty"`
	Uses        int    `json:"uses,omitempty"`
	Revoke      string `json:"revoke,omitempty"`
}

type InviteResponse struct {
	Code      string    `json:"code,omitempty"`
	URL       string    `json:"url,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
}

type KickRequest struct {
	Name string `json:"name"`
}

// KickResponse says how many invite links the kick revoked: every open one,
// since the removed guest holds a link that would let them rejoin.
type KickResponse struct {
	InvitesRevoked int `json:"invitesRevoked"`
}

// Empty is the body of responses that carry nothing.
type Empty struct{}
