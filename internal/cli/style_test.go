package cli

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"mora/internal/api"
)

var ansiRE = regexp.MustCompile("\x1b\\[[0-9;]*m")

func sampleStatus() api.StatusResponse {
	return api.StatusResponse{
		SessionID: "abc123", HostName: "alice", You: "alice", CrossBranch: "deny", IntegrationBranch: "main",
		Guests: []api.Guest{{Name: "alice", Host: true, Hooks: true}, {Name: "bob"}},
		Leases: []api.Lease{
			{Path: "src/api.go", Name: "alice", Instance: "claude 1", Branch: "main", Intent: "pagination", Edited: true, HeldSecs: 240, LeftSecs: 900},
			{Path: "src/a-much-longer-file-name.tsx", Name: "bob", Branch: "main", Intent: "filters", Waiting: 2, HeldSecs: 60, LeftSecs: 800},
			{Path: "src/left.go", Name: "bob", Instance: "claude 1", Branch: "main", Intent: "sorting", Edited: true, Parked: true, HeldSecs: 60, LeftSecs: 14000},
		},
	}
}

func TestStatusColorsKeepColumnsAligned(t *testing.T) {
	var plain, colored bytes.Buffer
	renderStatus(&Env{Stdout: &plain}, sampleStatus(), nil)
	renderStatus(&Env{Stdout: &colored, Color: true}, sampleStatus(), nil)

	if strings.Contains(plain.String(), "\x1b[") {
		t.Fatalf("colour without a terminal:\n%q", plain.String())
	}
	if !strings.Contains(colored.String(), "\x1b[") {
		t.Fatal("no colour on a terminal")
	}
	if got := ansiRE.ReplaceAllString(colored.String(), ""); got != plain.String() {
		t.Fatalf("colour changed the layout.\nwithout colour:\n%s\nwith colour, codes removed:\n%s", plain.String(), got)
	}
	var intentCols []int
	for line := range strings.Lines(plain.String()) {
		if i := strings.Index(line, "INTENT"); i >= 0 {
			intentCols = append(intentCols, i)
		}
		for _, intent := range []string{"pagination", "filters"} {
			if i := strings.Index(line, intent); i >= 0 {
				intentCols = append(intentCols, i)
			}
		}
	}
	if len(intentCols) != 3 || intentCols[0] != intentCols[1] || intentCols[1] != intentCols[2] {
		t.Fatalf("INTENT column starts at %v; want one column:\n%s", intentCols, plain.String())
	}
}

func TestStatusShowsWhoIsAtRest(t *testing.T) {
	var out bytes.Buffer
	st := sampleStatus()
	st.Tasks = []api.Task{
		{Name: "alice", Instance: "claude 1", Task: "invite expiry", ForSecs: 7200, IdleSecs: 2400},
		{Name: "bob", Task: "docs", ForSecs: 60},
	}
	renderStatus(&Env{Stdout: &out}, st, nil)
	if want := "Working on:\n  alice (claude 1)  invite expiry  2h00m, idle for 40m\n  bob               docs           1m\n"; !strings.Contains(out.String(), want) {
		t.Fatalf("status:\n%s\nwant in it:\n%s", out.String(), want)
	}
}

func TestStatusGroupsWhatNobodyWorksOn(t *testing.T) {
	left := func(path, name, instance string, waiting int, secs int64) api.Lease {
		return api.Lease{Path: path, Name: name, Instance: instance, Branch: "main", Edited: true, Parked: true, Waiting: waiting, LeftSecs: secs}
	}
	board := func(leases ...api.Lease) string {
		var out bytes.Buffer
		st := sampleStatus()
		st.Leases = leases
		renderStatus(&Env{Stdout: &out}, st, nil)
		_, files, _ := strings.Cut(out.String(), "\n\n") // what follows the people
		return files
	}
	const head = "Uncommitted changes nobody is working on. A commit frees the files for teammates:\n"

	if got, want := board(
		left("a.go", "alice", "claude 2", 0, 600),
		left("b.go", "alice", "claude 2", 0, 14280),
		left("c.go", "bob", "", 0, 600),
		left("d.go", "alice", "claude 2", 0, 600),
		left("e.go", "alice", "claude 2", 0, 600),
		left("wanted.go", "alice", "claude 2", 1, 600),
	), head+
		"  alice (claude 2)  main  3h58m left  wanted.go (1 waiting), a.go, b.go and 2 more\n"+
		"  bob               main  10m left    c.go\n"; got != want {
		t.Errorf("only files left behind:\n%s\nwant:\n%s", got, want)
	}
	got := board(api.Lease{Path: "held.go", Name: "bob", Branch: "main", Intent: "filters"}, left("a.go", "alice", "", 0, 600))
	if !strings.HasPrefix(got, "FILE") || !strings.HasSuffix(got, "filters\n\n"+head+"  alice  main  10m left  a.go\n") {
		t.Errorf("held files and files left behind:\n%s", got)
	}
	if got := board(); got != "Nobody holds any file.\n" {
		t.Errorf("no files:\n%s", got)
	}
}

func TestMenusWithoutColourStillShowTheCursor(t *testing.T) {
	var out bytes.Buffer
	p := ttyHarness(t, "j\r")
	p.out = &out
	if _, err := p.MultiSelect("Agents", "space toggles", []option{{Label: "Claude"}, {Label: "Codex"}}, []bool{false, false}); err != nil {
		t.Fatal(err)
	}
	if ansiRE.MatchString(out.String()) {
		t.Fatalf("colour with colour off:\n%q", out.String())
	}
	if !strings.Contains(out.String(), "› ◻ Codex") {
		t.Fatalf("no pointer on the cursor row:\n%s", out.String())
	}
}

func TestColorAllowed(t *testing.T) {
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	if !colorAllowed(env(nil)) || colorAllowed(env(map[string]string{"NO_COLOR": "1"})) || colorAllowed(env(map[string]string{"TERM": "dumb"})) {
		t.Fatal("NO_COLOR or TERM=dumb must turn colour off, and nothing else")
	}
}
