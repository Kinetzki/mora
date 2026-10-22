package cli

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"vibe-team/internal/api"
)

var ansiRE = regexp.MustCompile("\x1b\\[[0-9;]*m")

func sampleStatus() api.StatusResponse {
	return api.StatusResponse{
		SessionID: "abc123", HostName: "alice", You: "alice", CrossBranch: "deny", IntegrationBranch: "main",
		Guests: []api.Guest{{Name: "alice", Host: true, Hooks: true}, {Name: "bob"}},
		Leases: []api.Lease{
			{Path: "src/api.go", Name: "alice", Instance: "claude 1", Branch: "main", Intent: "pagination", Edited: true, HeldSecs: 240, LeftSecs: 900},
			{Path: "src/a-much-longer-file-name.tsx", Name: "bob", Branch: "main", Intent: "filters", Parked: true, Waiting: 2, HeldSecs: 60, LeftSecs: 14000},
		},
	}
}

func TestStatusColorsKeepColumnsAligned(t *testing.T) {
	var plain, colored bytes.Buffer
	renderStatus(&Env{Stdout: &plain}, sampleStatus())
	renderStatus(&Env{Stdout: &colored, Color: true}, sampleStatus())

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
