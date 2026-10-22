package state

import (
	"fmt"
	"slices"
	"testing"

	"vibe-team/internal/pathkey"
)

func TestNoticeChannelsAreIndependent(t *testing.T) {
	f := newFixture(t)
	f.open("bob", "mcp")
	f.open("bob", "session:s1")
	f.open("alice", "mcp")

	f.take("alice", "main", "a.go")

	if got := types(f.notices("bob", "mcp")); !slices.Equal(got, []EventType{EventLockAcquired}) {
		t.Fatalf("bob mcp = %v", got)
	}
	if got := types(f.notices("bob", "session:s1")); !slices.Equal(got, []EventType{EventLockAcquired}) {
		t.Fatalf("bob session = %v; reading one channel must not consume another", got)
	}
	if got := f.notices("alice", "mcp"); len(got) != 0 {
		t.Fatalf("alice saw her own events: %v", types(got))
	}
}

func TestNoticeChannelStartsAtTheEnd(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")

	if got := f.notices("bob", "late"); len(got) != 0 {
		t.Fatalf("a new channel got backlog %v; the briefing covers earlier state", types(got))
	}
}

func TestNoticePeekAndPathFilter(t *testing.T) {
	f := newFixture(t)
	f.open("bob", "mcp")
	f.take("alice", "main", "a.go")
	f.take("alice", "main", "b.go")

	peek, err := f.s.Notices(f.now, NoticeQuery{Guest: "bob", Channel: "mcp", Paths: []pathkey.Ref{pathkey.MustParse("b.go")}, Peek: true})
	if err != nil || len(peek.Events) != 1 || peek.Events[0].Paths[0] != "b.go" {
		t.Fatalf("peek = %+v, %v; want only the b.go event", peek, err)
	}
	if got := f.notices("bob", "mcp"); len(got) != 2 {
		t.Fatalf("after peek got %d events, want both still unread", len(got))
	}
}

func TestNoticeLimitAndGap(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.EventBuffer = 4 })
	f.open("bob", "mcp")
	for i := range 3 {
		f.take("alice", "main", fmt.Sprintf("%d.go", i))
	}

	limited, err := f.s.Notices(f.now, NoticeQuery{Guest: "bob", Channel: "mcp", Limit: 2, Peek: true})
	if err != nil || len(limited.Events) != 2 || limited.More != 1 || limited.Gap {
		t.Fatalf("limited = %d events, more %d, gap %v; want 2, 1, false", len(limited.Events), limited.More, limited.Gap)
	}
	for i := 3; i < 8; i++ {
		f.take("alice", "main", fmt.Sprintf("%d.go", i))
	}
	b, _ := f.s.Notices(f.now, NoticeQuery{Guest: "bob", Channel: "mcp"})
	if !b.Gap {
		t.Fatal("events were evicted unread but Gap is false")
	}
}

func TestEventQuotaPerGuest(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.EventQuotaPerGuest = 3 })
	f.open("carol", "mcp")

	for i := range 10 {
		f.take("alice", "main", fmt.Sprintf("spam%d.go", i))
	}
	f.take("bob", "main", "real.go")

	if n := f.s.feed.perActor["alice"]; n != 3 {
		t.Fatalf("alice has %d events in the buffer, want the quota of 3 (her join counts)", n)
	}
	got := f.notices("carol", "mcp")
	if !slices.ContainsFunc(got, func(e Event) bool { return e.Actor == "bob" }) {
		t.Fatal("bob's event was lost to alice's spam")
	}
}

func TestFeedIncludesOwnEvents(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "a.go")

	events, gap, err := f.s.Feed(f.now, "alice", 0, 0)

	if err != nil || gap || !slices.Contains(types(events), EventLockAcquired) {
		t.Fatalf("feed = %v, gap %v, %v; want alice's own LOCK_ACQUIRED", types(events), gap, err)
	}
}
