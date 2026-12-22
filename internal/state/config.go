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
	ActiveTTL time.Duration // idle time before an agent lease ends
	MaxAge    time.Duration // no renewal extends a lease past this age
	Grace     time.Duration // wait after an agent session ends before letting its leases go
	ParkedTTL time.Duration // how long uncommitted work with no live agent stays held
	PlanTTL   time.Duration // how long an announced plan stays visible
	RecordTTL time.Duration // how long a change record drives stale-base warnings
	WaiterTTL time.Duration // how long a denial counts for waiter and stalemate tracking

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
	}
}
