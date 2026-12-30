package agentproc

import (
	"path/filepath"
	"strings"
	"testing"
)

func table(ps ...proc) func(int) (proc, bool) {
	m := map[int]proc{}
	for _, p := range ps {
		m[p.pid] = p
	}
	return func(pid int) (proc, bool) { p, ok := m[pid]; return p, ok }
}

func TestFind(t *testing.T) {
	claude := proc{pid: 100, ppid: 1, name: filepath.FromSlash("C:/ext/resources/native-binary/claude.exe"), start: 10}
	tests := []struct {
		name  string
		procs []proc
		want  string
	}{
		{"mora mcp started by the agent", []proc{claude, {pid: 300, ppid: 100, name: "mora.exe", start: 30}}, "claude:100:10"},
		{"hook run through shells", []proc{claude,
			{pid: 200, ppid: 100, name: "bash.exe", start: 20},
			{pid: 250, ppid: 200, name: "cmd.exe", start: 25},
			{pid: 300, ppid: 250, name: "mora.exe", start: 30}}, "claude:100:10"},
		{"git hook run by the agent's shell", []proc{claude,
			{pid: 200, ppid: 100, name: "bash.exe", start: 20},
			{pid: 210, ppid: 200, name: "bash.exe", start: 21},
			{pid: 220, ppid: 210, name: "git.exe", start: 22},
			{pid: 230, ppid: 220, name: "git.exe", start: 23},
			{pid: 240, ppid: 230, name: "sh.exe", start: 24},
			{pid: 250, ppid: 240, name: "sh.exe", start: 25},
			{pid: 300, ppid: 250, name: "mora.exe", start: 30}}, "claude:100:10"},
		{"linux comm names", []proc{{pid: 100, ppid: 1, name: "node", start: 10},
			{pid: 200, ppid: 100, name: "sh", start: 20},
			{pid: 300, ppid: 200, name: "mora", start: 30}}, "node:100:10"},
		{"parent gone", []proc{{pid: 300, ppid: 999, name: "mora", start: 30}}, ""},
		{"pid reused by a younger process", []proc{{pid: 100, ppid: 1, name: "notepad.exe", start: 99},
			{pid: 300, ppid: 100, name: "mora.exe", start: 30}}, ""},
		{"only shells above", []proc{{pid: 100, ppid: 100, name: "bash", start: 1},
			{pid: 300, ppid: 100, name: "mora", start: 30}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := find(table(tt.procs...), 300); got != tt.want {
				t.Fatalf("find = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAlive(t *testing.T) {
	self := proc{pid: 300, ppid: 100, name: "mora", start: 30}
	claude := proc{pid: 100, ppid: 1, name: "claude", start: 10}
	for name, tt := range map[string]struct {
		id    string
		procs []proc
		want  bool
	}{
		"running":                       {"claude:100:10", []proc{self, claude}, true},
		"gone":                          {"claude:100:10", []proc{self}, false},
		"its pid is another process's":  {"claude:100:10", []proc{self, {pid: 100, name: "notepad", start: 99}}, false},
		"start time not readable now":   {"claude:100:10", []proc{self, {pid: 100, name: "claude"}}, true},
		"start time was never known":    {"claude:100:0", []proc{self, claude}, true},
		"nothing can be looked up":      {"claude:100:10", nil, true},
		"no agent is known":             {"", []proc{self}, true},
		"an id that isn't one of these": {"claude:x:10", []proc{self}, true},
	} {
		if got := alive(table(tt.procs...), self.pid, tt.id); got != tt.want {
			t.Errorf("%s: alive = %v, want %v", name, got, tt.want)
		}
	}
}

func TestProgram(t *testing.T) {
	for in, want := range map[string]string{
		filepath.FromSlash("C:/x/claude.exe"): "claude",
		"Cursor Helper (Plugin)":              "cursor-helper--plugin-",
		"":                                    "agent",
		strings.Repeat("a", 40):               strings.Repeat("a", 24),
	} {
		if got := program(in); got != want {
			t.Errorf("program(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIDOnThisMachine(t *testing.T) {
	// The test binary's parent is go test (or an IDE), never a shell alone.
	id := ID()
	if id == "" {
		t.Skip("no process information on this platform")
	}
	if strings.Count(id, ":") != 2 || id != ID() {
		t.Fatalf("ID = %q; want a stable program:pid:start", id)
	}
	if !Alive(id) || Alive(id+"1") {
		t.Fatalf("Alive(%q) = %v, and with another start time %v; want true and false", id, Alive(id), Alive(id+"1"))
	}
}
