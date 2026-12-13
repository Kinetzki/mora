package state

import (
	"fmt"
	"slices"
	"testing"

	"mora/internal/pathkey"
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

// T-STATE-04
func TestGuestAtQuotaStillReachesWaiters(t *testing.T) {
	for _, busy := range []int{3, 40} { // quota just reached, and long passed
		f := newFixture(t, func(c *Config) { c.EventQuotaPerGuest = 4 })
		for i := range busy {
			f.take("alice", "main", fmt.Sprintf("busy%d.go", i))
		}
		f.take("alice", "main", "shared.go")
		f.open("bob", "mcp")
		if res := f.take("bob", "main", "shared.go"); res.Granted {
			t.Fatal("bob got a file alice holds")
		}

		f.release("alice", "done", "shared.go")

		got := types(f.notices("bob", "mcp"))
		if !slices.Contains(got, EventLockReleased) || !slices.Contains(got, EventFileAvailable) {
			t.Fatalf("after %d earlier events bob heard %v; a busy guest's release must still reach the waiter", busy, got)
		}
	}
}

// T-STATE-05
func TestFeedAtQuotaDropsTheActorsOldestEvent(t *testing.T) {
	f := newFeed(8, 2)
	contents := func() (msgs []string, seqs []uint64) {
		for e := range f.after(0) {
			msgs, seqs = append(msgs, e.Message), append(seqs, e.Seq)
		}
		return msgs, seqs
	}
	for _, e := range []Event{{Actor: "alice", Message: "a1"}, {Actor: "bob", Message: "b1"}, {Actor: "alice", Message: "a2"}} {
		f.push(e)
	}

	f.push(Event{Actor: "alice", Message: "a3"}) // alice's oldest is the buffer's first
	if msgs, _ := contents(); !slices.Equal(msgs, []string{"b1", "a2", "a3"}) {
		t.Fatalf("buffer = %v, want alice's a1 gone and the new event kept", msgs)
	}
	f.push(Event{Actor: "bob", Message: "b2"})
	f.push(Event{Actor: "alice", Message: "a4"}) // alice's oldest is in the middle
	f.push(Event{Message: "hub"})                // the hub's own events have no quota

	msgs, seqs := contents()
	if !slices.Equal(msgs, []string{"b1", "a3", "b2", "a4", "hub"}) {
		t.Fatalf("buffer = %v, want only alice's a2 evicted and everyone else's events in order", msgs)
	}
	if !slices.IsSorted(seqs) || len(slices.Compact(slices.Clone(seqs))) != len(seqs) {
		t.Fatalf("sequence numbers %v are not strictly increasing", seqs)
	}
	if f.perActor["alice"] != 2 || f.perActor["bob"] != 2 || f.firstSeq() != seqs[0] {
		t.Fatalf("counts = %v, first = %d; want both at quota and first matching the buffer", f.perActor, f.firstSeq())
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
