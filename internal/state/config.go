package state

import (
	"time"

	"mora/internal/pathkey"
)

// CrossBranchMode decides what happens when a file is held on a branch other
// than the caller's. A holder on the caller's own branch always blocks.
type CrossBranchMode int

const (
	// CrossBranchDeny blocks the caller whatever branch the holder is on, so
	// the clash can't surface later at PR merge either.
	CrossBranchDeny CrossBranchMode = iota
	// CrossBranchWarn grants the caller a co-lease for their own branch and
	// warns both sides. A path has at most one holder per branch.
	CrossBranchWarn
)

func (m CrossBranchMode) String() string {
	if m == CrossBranchWarn {
		return "warn"
	}
	return "deny"
}

// Config holds the host-configurable timers and caps.
type Config struct {
	ActiveTTL time.Duration // idle time before the lease of an agent at work ends
	MaxAge    time.Duration // no renewal extends a lease past this age
	Grace     time.Duration // wait after an agent finished its turn, or its session ended, before letting its leases go
	ParkedTTL time.Duration // how long uncommitted work that no agent is working on stays held
	PlanTTL   time.Duration // how long an announced plan stays visible
	RecordTTL time.Duration // how long a change record drives stale-base warnings
	WaiterTTL time.Duration // how long a denial counts for waiter and stalemate tracking

	MessageWait time.Duration // how long a message waits for the session it names before the person's other sessions get it

	ListenFor   time.Duration // how long after it last asked a command counts as still waiting
	HeadStart   time.Duration // how long an agent started for a free file has it to itself, before others that wait for it are started
	StartQuiet  time.Duration // nothing new may have been finished for this long before a watching session starts, so a release and its commit start it once
	StartWindow time.Duration // the time StartQuota is counted over

	LaneSilence time.Duration // how long a command that waits for its turn or has it may stay silent before it loses its place

	CrossBranch CrossBranchMode
	Shared      pathkey.Patterns // files nobody can hold; teammates are told of changes instead

	MaxGuests          int
	MaxLeasesPerGuest  int
	MaxPathsPerCall    int
	MaxTextLen         int // runes, for intents, summaries, branches and agent labels
	MaxNameLen         int // runes, for display names
	MaxRecordsPerPath  int
	EventBuffer        int // events kept for notices and the feed
	EventQuotaPerGuest int // most events one guest may have in the buffer at once
	MaxInbox           int // unread messages one session may have
	MaxInboxPerSender  int // how many of those may come from one other session
	MessagesPerReply   int // unread messages handed over at once; the rest follow with the next reply
	MaxMessageLen      int // runes in one message
	MaxReplyLen        int // runes of message text handed over at once, though always one message: Cursor drops a long text whole
	MaxRoleNameLen     int // runes
	MaxFinished        int // finished pieces of work kept for one watching session
	MaxLanes           int // things one guest's sessions take turns on
	MaxLaneQueue       int // who may be in line for one of them
	StartQuota         int // how often finished work may start one guest's sessions within StartWindow, so two that watch can't keep each other going
}

// DefaultConfig returns the defaults from the approved design.
func DefaultConfig() Config {
	return Config{
		ActiveTTL: 15 * time.Minute,
		MaxAge:    4 * time.Hour,
		Grace:     2 * time.Minute,
		ParkedTTL: 4 * time.Hour,
		PlanTTL:   30 * time.Minute,
		RecordTTL: 24 * time.Hour,
		WaiterTTL: 15 * time.Minute,

		MessageWait: 30 * time.Minute,

		ListenFor:   10 * time.Second,
		HeadStart:   2 * time.Minute,
		StartQuiet:  30 * time.Second,
		StartWindow: 30 * time.Minute,

		LaneSilence: 30 * time.Second,

		CrossBranch: CrossBranchDeny,
		Shared:      pathkey.MustParsePatterns(DefaultShared...),

		MaxGuests:          32,
		MaxLeasesPerGuest:  500,
		MaxPathsPerCall:    200,
		MaxTextLen:         500,
		MaxNameLen:         40,
		MaxRecordsPerPath:  10,
		EventBuffer:        2000,
		EventQuotaPerGuest: 400,
		MaxInbox:           20,
		MaxInboxPerSender:  5,
		MessagesPerReply:   5,
		MaxMessageLen:      2000,
		MaxReplyLen:        6000,
		MaxRoleNameLen:     40,
		MaxFinished:        20,
		MaxLanes:           20,
		MaxLaneQueue:       50,
		StartQuota:         10,
	}
}
