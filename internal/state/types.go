package state

import (
	"errors"
	"time"

	"mora/internal/pathkey"
)

// GuestID identifies one developer in a session. Leases belong to guests.
type GuestID string

// SessionID is an agent conversation's id as its hooks report it (Claude Code
// and Codex session_id, Cursor conversation_id).
type SessionID string

// InstanceID identifies one running agent of a guest, such as one Claude Code
// window, across its conversations. Hooks and mora mcp send it, so a
// developer's parallel agents in one clone don't edit the same file at once.
// Calls from people and git hooks carry none: they act for the developer.
// Format: "<program>:<pid>:<start time>".
type InstanceID string

// Source records who took a lease, which decides how the lease ends.
type Source int

const (
	// SourceAgent leases come from MCP tools and agent hooks. They follow the
	// agent sessions attached to them and end when those sessions are gone.
	SourceAgent Source = iota
	// SourceCLI leases come from a person running mora claim. They last for
	// an explicit hold time and ignore agent sessions and commits.
	SourceCLI
)

// Errors returned by State methods. The hub maps them to HTTP and CLI errors.
var (
	ErrUnknownGuest   = errors.New("unknown guest")
	ErrNameTaken      = errors.New("display name already taken")
	ErrBadName        = errors.New("display name is empty")
	ErrGuestLimit     = errors.New("session is full")
	ErrNoPaths        = errors.New("no paths given")
	ErrTooManyPaths   = errors.New("too many paths in one call")
	ErrLeaseLimit     = errors.New("lease limit reached for this guest")
	ErrBadSessionID   = errors.New("invalid agent session id")
	ErrBadObjectID    = errors.New("invalid git object id")
	ErrNotAdmin       = errors.New("only the host can do that")
	ErrNotFound       = errors.New("not found")
	ErrNoRecipient    = errors.New("can't tell who this message is for")
	ErrMessageLimit   = errors.New("message not sent")
	ErrRoleLocked     = errors.New("this session's role is read-only, and only its user can lift that: with a new conversation, such as /clear, or with mora role drop in a terminal of their own")
	ErrNotYourRole    = errors.New("that role belongs to another session, so only that session or its user can drop it")
	ErrStuck          = errors.New("waiting would never end")
	ErrInvalidRequest = errors.New("invalid request")
)

// Guest is one developer in the session.
type Guest struct {
	ID         GuestID
	Name       string
	Admin      bool
	JoinedAt   time.Time
	LastBranch string // used when a call, such as an MCP tool call, carries no branch

	starts []time.Time // when finished work started one of their sessions, for Config.StartQuota
}

// Session is one agent conversation of a guest.
type Session struct {
	Guest    GuestID
	ID       SessionID
	Instance InstanceID // the running agent the conversation belongs to, when known
	Agent    string
	EndedAt  time.Time // zero while live; ended sessions linger for Config.Grace

	seen     time.Time     // its last sign of life
	restedAt time.Time     // when its turn ended with nothing of it still running; zero while it is at work
	letGo    []pathkey.Ref // the files it lost because of that, until it has been told
}

func (s *Session) live() bool { return s.EndedAt.IsZero() }

// Lease is one guest's hold on one path.
type Lease struct {
	ID        uint64
	Path      pathkey.Ref
	Owner     GuestID
	Instance  InstanceID // which of the owner's agents holds it; "" means the developer
	Agent     string
	Branch    string
	Intent    string
	Auto      bool // taken without a declared intent, usually by a pre-edit hook
	Source    Source
	Hold      time.Duration // SourceCLI only: how long each claim holds the lease
	GrantedAt time.Time
	Deadline  time.Time // when an idle lease ends, or when a parked lease expires
	Edited    bool      // the owner's clone has uncommitted changes to the file
	Parked    bool      // edited, no agent working on it, still held so nobody overwrites the work
	Diffstat  string    // last reported change size, the fallback summary
	// Tree is where those changes are: a linked work tree inside the owner's clone,
	// or the clone itself (zero). What is committed or undone in one work tree says
	// nothing about the others.
	Tree pathkey.Ref `json:",omitzero"`
	// Sessions are the conversations at work on the file. On one parked under
	// nobody's name, they are those already asked whether they changed it.
	Sessions map[SessionID]struct{}
}

func (l *Lease) declaredIntent() string {
	if l.Auto {
		return ""
	}
	return l.Intent
}

// Record says who last changed a file and where that change lives, so the
// next person to edit it can tell whether their clone already has it.
type Record struct {
	ID       uint64
	Path     pathkey.Ref
	Guest    GuestID
	Name     string
	Branch   string
	Summary  string
	Diffstat string
	Commit   string      // empty while the change is uncommitted
	Tree     pathkey.Ref `json:",omitzero"` // where the change is until it is committed, as in Lease
	Blob     string      // file version in Commit
	Pushed   bool
	Settled  bool // the change reached the integration branch; no more warnings
	At       time.Time
}

// Plan is a guest's announced, non-blocking list of files they intend to touch.
type Plan struct {
	Guest    GuestID
	Name     string
	Files    []pathkey.Ref
	Summary  string
	Deadline time.Time
}

// Holder describes someone else's lease as the caller should see it: a
// teammate's, or one of the caller's other agents' (Self).
type Holder struct {
	Guest   GuestID
	Name    string
	Agent   string // which of the holder's agents, such as "claude 2"; "" when unknown
	Self    bool
	Branch  string
	Intent  string
	Parked  bool
	HeldFor time.Duration
	Left    time.Duration
}

// Want is a file the guest holds that someone else is waiting for.
type Want struct {
	Path pathkey.Ref
	By   string // who waits, such as "bob (claude 1)"
	Why  string // what they want it for; "" when they didn't say
	Left bool   // no agent works on the file; its uncommitted changes are what holds it
}

// Outcome is what happened to one path in a claim or edit report.
type Outcome int

const (
	OutcomeGranted  Outcome = iota // a new lease
	OutcomeRenewed                 // the caller already held it
	OutcomeCoLeased                // warn mode: also held on another branch
	OutcomeDenied                  // blocked; see Holders
	OutcomeSkipped                 // not blocked, but not acquired because another path was denied
	OutcomeConflict                // the caller already edited a file someone else holds
	OutcomeShared                  // a file nobody can hold (Config.Shared); the caller may edit it
)

func (o Outcome) String() string {
	return [...]string{"granted", "renewed", "co-leased", "denied", "skipped", "conflict", "shared"}[o]
}

// PathResult reports one path of a claim or edit report.
type PathResult struct {
	Path     pathkey.Ref
	Outcome  Outcome
	LeaseID  uint64
	Holders  []Holder // who blocks (denied, conflict) or overlaps (co-leased)
	Records  []Record // others' unsettled change records, newest first, for stale-base checks
	Warnings []string
	Yield    bool // the caller has to release a file for this wait ever to end
}
