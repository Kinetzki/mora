package state

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"mora/internal/pathkey"
)

// restarted saves s and loads it again, as a hub does that is started anew.
func restarted(t *testing.T, s *State, now time.Time) *State {
	t.Helper()
	s.Advance(now)
	data, err := s.Save()
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(s.cfg, data, now)
	if err != nil {
		t.Fatalf("Load: %v\n%s", err, data)
	}
	again, err := loaded.Save()
	if err != nil {
		t.Fatalf("Save after Load: %v", err)
	}
	if !bytes.Equal(data, again) && !graceGiven(s, now) {
		t.Fatalf("the state changed by saving and loading it:\n%s\n%s", data, again)
	}
	return loaded
}

// graceGiven reports whether loading s at once lengthens a lease or a wait that
// was about to run out, which is the one thing it may change.
func graceGiven(s *State, now time.Time) bool {
	for _, ls := range s.leases {
		if slices.ContainsFunc(ls, func(l *Lease) bool { return !l.Parked && l.Deadline.Before(now.Add(s.cfg.Grace)) }) {
			return true
		}
	}
	for _, ws := range s.waiters {
		for _, w := range ws {
			if w.at.Add(s.cfg.WaiterTTL).Before(now.Add(s.cfg.Grace)) {
				return true
			}
		}
	}
	return false
}

func (f *fixture) restart(down time.Duration) {
	f.t.Helper()
	data, err := f.s.Save()
	if err != nil {
		f.t.Fatal(err)
	}
	f.tick(down)
	if f.s, err = Load(f.s.cfg, data, f.now); err != nil {
		f.t.Fatal(err)
	}
}

func TestARestartLosesNothing(t *testing.T) {
	f := newMessageFixture(t)
	f.agentClaim(alice1, "backend", "api.go")
	f.agentEdit(alice2, "a2", "app.tsx")
	f.take("bob", "main", "db.go")
	f.agentClaim(alice1, "backend", "db.go") // denied: waits
	f.s.StartTask(f.now, "alice", alice1, "pagination")
	if _, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: alice2, Name: "tester", ReadOnly: true, Watch: true}); err != nil {
		t.Fatal(err)
	}
	listening, _ := f.s.Listen(f.now, "alice", alice2, 0)
	f.message("bob", bob1, "alice (claude 1)", "mind the index")
	f.tell("claude 1", "take your time")
	running, waiting := f.lane(alice2, "rust", 0), f.lane(alice1, "rust", 0)
	f.open("bob", "mcp")
	f.found("", "", 0, "notes.md")

	f.restart(20 * time.Second)

	for path, holder := range map[string]InstanceID{"api.go": alice1, "app.tsx": alice2} {
		if l := f.lease("alice", path); l == nil || l.Instance != holder || l.Parked {
			t.Errorf("%s = %+v, want it with %s", path, l, holder)
		}
	}
	if got := f.s.TaskOf("alice", alice1); got != "pagination" {
		t.Errorf("task = %q", got)
	}
	if r, ok := f.s.RoleOf(f.now, "alice", alice2); !ok || r.Role != "tester" || !r.ReadOnly || !r.Watch {
		t.Errorf("role = %+v", r)
	}
	if res, err := f.s.Listen(f.now, "alice", alice2, listening.Ticket); err != nil || res.State != ListenWaiting {
		t.Errorf("the command that waits for work gets %+v, %v", res, err)
	}
	f.wantInbox("alice", alice1, "alice: take your time", "bob (codex 1): mind the index")
	wantLane(t, "the running command", f.lane(alice2, "rust", running.Ticket), LaneYours, 0)
	wantLane(t, "the waiting command", f.lane(alice1, "rust", waiting.Ticket), LaneWaiting, 1)
	if got := types(f.notices("bob", "mcp")); !slices.Equal(got, []EventType{EventLeaseParked}) {
		t.Errorf("bob's unread notices = %v, want what he had not read before", got)
	}
	f.release("bob", "new index", "db.go")
	if got := f.messages(EventFileAvailable); len(got) != 1 {
		t.Errorf("the one who waited hears %q", got)
	}
	f.window("alice", "a4", "claude:4:4")
	if got := f.s.InstanceLabel("alice", "claude:4:4"); got != "claude 3" {
		t.Errorf("the next window is called %q", got)
	}
}

func TestAgentsAtWorkSurviveALongerOutage(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	f.agentEdit(window1, "a1", "api.go")
	f.agentClaim(window1, "backend", "free.go")
	f.restart(40 * time.Minute)
	f.wantHeld("the agent had nobody to call", "held held", "api.go", "free.go")
	f.tick(f.s.cfg.Grace)
	f.wantHeld("it doesn't call in", "left free", "api.go", "free.go")

	f = newFixture(t)
	f.resume("a1", window1)
	f.agentEdit(window1, "a1", "api.go")
	f.restart(5 * time.Hour)
	f.wantHeld("past the longest time a file is held", "left", "api.go")
}

func TestWindowsClosedDuringAnOutage(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	f.resume("a2", window2)
	f.agentEdit(window1, "a1", "one.go")
	f.agentEdit(window2, "a2", "two.go")
	f.restart(time.Minute)
	f.s.EndAgents(f.now, "alice", func(id InstanceID) bool { return id == window1 })
	f.tick(f.s.cfg.Grace)
	f.wantHeld("only window 1 is gone", "left held", "one.go", "two.go")
}

func TestAWaitOutlastsAnOutage(t *testing.T) {
	f := newFixture(t)
	f.take("bob", "main", "api.go")
	f.agentClaim(window1, "login", "api.go") // denied: waits
	f.restart(time.Hour)
	f.pass(f.s.cfg.Grace-2*time.Second, "", "")
	if len(f.s.waiters) != 1 {
		t.Fatal("it had no time to ask again")
	}
	f.pass(2*time.Second, "", "")
	if len(f.s.waiters) != 0 {
		t.Fatal("nobody asked again, and it still waits")
	}
}

func TestLoadingWithOtherSharedFiles(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "gen/api.ts")
	f.take("bob", "main", "gen/api.ts")
	data, err := f.s.Save()
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.s.cfg
	cfg.Shared = pathkey.MustParsePatterns("gen/")
	s, err := Load(cfg, data, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if msg := invariantViolation(s, f.now); msg != "" || len(s.leases) != 0 {
		t.Fatalf("%s; leases = %v", msg, s.leases)
	}
}

func TestLoadRefusesWhatItCannotRead(t *testing.T) {
	f := newFixture(t)
	f.take("alice", "main", "api.go")
	f.tell2(t)
	good, err := f.s.Save()
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"nothing":               "",
		"cut short":             string(good[:len(good)/2]),
		"null":                  "null",
		"another format":        strings.Replace(string(good), `"format":1`, `"format":2`, 1),
		"a file of nobody":      strings.Replace(string(good), `"Owner":"alice"`, `"Owner":"mallory"`, 1),
		"a path mora refuses":   strings.Replace(string(good), `"Path":"api.go"`, `"Path":"../api.go"`, 1),
		"a file without a path": strings.Replace(string(good), `"Path":"api.go",`, ``, 1),
		"null for a file":       `{"format":1,"leases":[null]}`,
		"null for a change":     `{"format":1,"records":[null]}`,
		"null for a task":       `{"format":1,"tasks":[null]}`,
		"null for a plan":       `{"format":1,"plans":[null]}`,
		"a role of nobody":      `{"format":1,"roles":[{"Guest":"x"}]}`,
		"a lane of nobody":      `{"format":1,"lanes":[{"guest":"x"}]}`,
	} {
		if data == string(good) {
			t.Fatalf("%s: the test changed nothing", name)
		}
		if s, err := Load(f.s.cfg, []byte(data), f.now); err == nil {
			t.Errorf("%s: loaded as %+v", name, s)
		}
	}
	if _, err := Load(f.s.cfg, good, f.now); err != nil {
		t.Fatalf("the original: %v", err)
	}
}

func (f *fixture) tell2(t *testing.T) {
	t.Helper()
	f.resume("a1", window1)
	f.tell("claude 1", "x")
}

func TestAskingForWorkDoesNotChangeWhatIsSaved(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	f.now = f.now.Truncate(time.Minute).Add(time.Second)
	if _, err := f.s.SetRole(f.now, RoleRequest{Guest: "alice", Instance: window1, Name: "tester"}); err != nil {
		t.Fatal(err)
	}
	res, _ := f.s.Listen(f.now, "alice", window1, 0)
	lane := f.lane(window1, "rust", 0)
	f.take("bob", "main", "a.go")
	f.agentClaim(window1, "the discount field", "a.go")
	wake := f.turnEnds("alice", window1)
	before, _ := f.s.Save()
	for range 25 {
		f.tick(2 * time.Second)
		f.s.Listen(f.now, "alice", window1, res.Ticket)
		f.lane(window1, "rust", lane.Ticket)
		wake.wants("bob has it", "waiting")
	}
	if after, _ := f.s.Save(); !bytes.Equal(before, after) {
		t.Fatalf("within a minute it became\n%s\ninstead of\n%s", after, before)
	}
}

// Every field of the state is either written by encoding/json because it is
// exported, or listed here with how it survives. A new one that isn't fails.
func TestEverythingIsSaved(t *testing.T) {
	kept := map[string]string{
		"State.guests": "saved.Guests", "State.sessions": "saved.Sessions", "State.instances": "saved.Instances", "State.leases": "saved.Leases",
		"State.records": "saved.Records", "State.plans": "saved.Plans", "State.tasks": "saved.Tasks", "State.waiters": "saved.Waits",
		"State.stalemates": "saved.Stalemates", "State.inbox": "saved.Letters", "State.roles": "saved.Roles", "State.released": "saved.Released",
		"State.lanes": "saved.Lanes", "State.cursors": "saved.Cursors", "State.feed": "saved.Events and NextEvent",
		"State.lastLease": "saved.LastLease", "State.lastRecord": "saved.LastRecord", "State.lastTicket": "saved.LastTicket",
		"State.cfg": "the host's flags", "State.lastCall": "the first call after loading counts from there",
		"Guest.starts": "savedGuest.Starts", "Session.seen": "savedSession.Seen", "Session.restedAt": "savedSession.Rested", "Session.letGo": "savedSession.LetGo",
		"State.wakers": "a waiting command names its ticket again",
		"wait.path":    "savedWait.Path", "wait.branch": "savedWait.Branch", "wait.at": "savedWait.At", "wait.denied": "savedWait.Denied", "wait.why": "savedWait.Why", "wait.told": "savedWait.Told",
		"wait.woken": "savedWait.Woken", "wait.asked": "mora agent wait asks again within 2 s",
		"waiter.guest": "savedWait.Guest", "waiter.inst": "savedWait.Inst",
		"sessionKey.guest": "Session.Guest", "sessionKey.id": "Session.ID", "instanceKey.guest": "with each", "instanceKey.id": "with each",
		"letter.from": "savedLetter.From and By", "letter.sender": "savedLetter.Sender", "letter.to": "savedLetter.To", "letter.path": "savedLetter.Path",
		"letter.text": "savedLetter.Text", "letter.at": "savedLetter.At", "letter.user": "savedLetter.User",
		"Role.conversation": "savedRole.Conversation", "Role.listener": "savedRole.Ticket and Work",
		"listener.ticket": "savedRole.Ticket", "listener.work": "savedRole.Work", "listener.checked": "its command asks again within 2 s",
		"Finished.at":   "savedWork.At",
		"laneKey.guest": "savedLane.Guest", "laneKey.name": "savedLane.Name, folded",
		"lane.name": "savedLane.Name", "lane.queue": "savedLane.Queue", "lane.last": "savedLane.Last",
		"laneUser.ticket": "savedLaneUser.Ticket", "laneUser.by": "savedLaneUser.By", "laneUser.what": "savedLaneUser.What", "laneUser.first": "savedLaneUser.First",
		"laneUser.hold": "savedLaneUser.Hold", "laneUser.within": "savedLaneUser.Within", "laneUser.begun": "savedLaneUser.Begun", "laneUser.since": "savedLaneUser.Since",
		"laneUser.seen": "set to the time of loading", "LaneRun.at": "savedLaneRun.At",
		"cursorKey.guest": "savedCursor.Guest", "cursorKey.channel": "savedCursor.Channel",
		"feed.buf": "saved.Events", "feed.start": "restore starts at 0", "feed.n": "counted again", "feed.next": "saved.NextEvent", "feed.perActor": "counted again", "feed.quota": "the host's flags",
	}
	seen := map[reflect.Type]bool{}
	used := map[string]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(typ.Elem())
		case reflect.Map:
			walk(typ.Key())
			walk(typ.Elem())
		case reflect.Struct:
			if seen[typ] || typ.PkgPath() != reflect.TypeFor[State]().PkgPath() || typ == reflect.TypeFor[Config]() {
				return
			}
			seen[typ] = true
			for i := range typ.NumField() {
				field := typ.Field(i)
				name := typ.Name() + "." + field.Name
				if _, ok := kept[name]; ok {
					used[name] = true
				} else if !field.IsExported() || field.Tag.Get("json") == "-" {
					t.Errorf("%s isn't saved: add it to saved.go, or say here why it needn't be", name)
				}
				walk(field.Type)
			}
		}
	}
	walk(reflect.TypeFor[State]())
	for name := range kept {
		if !used[name] {
			t.Errorf("%s is listed here, but there is no such field", name)
		}
	}
}

func TestSavingABusySessionIsQuick(t *testing.T) {
	f := newFixture(t)
	f.resume("a1", window1)
	for i := range 450 {
		f.agentEdit(window1, "a1", fmt.Sprintf("src/very/deep/folder/file%03d.go", i))
	}
	for i := range 1600 {
		f.s.StartTask(f.now, []GuestID{"alice", "bob", "carol"}[i%3], "", fmt.Sprintf("a task with a longer line about it, number %d", i))
	}
	start := time.Now()
	data, err := f.s.Save()
	saving := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(f.s.cfg, data, f.now); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d KB, saved in %v, both in %v", len(data)/1024, saving, time.Since(start))
	if len(data) > 4<<20 || saving > time.Second {
		t.Fatalf("%d KB in %v: too much to do every ten seconds with every call waiting", len(data)/1024, saving)
	}
}
