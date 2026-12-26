// Package agentproc names the running coding agent a mora process works for:
// its nearest ancestor process that isn't a shell. Each Claude Code window is
// its own process; it starts mora mcp directly and runs hooks through a
// shell, so both find the same agent, and the hub can tell one developer's
// parallel agents apart.
package agentproc

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// proc is one process as the OS reports it. start is the process's start
// time in an OS-specific unit, used to spot a reused pid; 0 when unknown.
type proc struct {
	pid, ppid int
	name      string
	start     int64
}

// shells run commands on an agent's behalf, and so does git when it runs its
// hooks (hook <- sh <- sh <- git <- git <- bash <- claude on Windows); the
// agent is above them.
var shells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "mksh": true, "fish": true,
	"csh": true, "tcsh": true, "cmd": true, "powershell": true, "pwsh": true, "env": true, "git": true,
}

const maxDepth = 12

// ID returns "<program>:<pid>:<start time>" for the agent this process works
// for, or "" when it can't tell.
func ID() string { return find(newLookup(), os.Getpid()) }

func find(lookup func(pid int) (proc, bool), self int) string {
	child, ok := lookup(self)
	if !ok {
		return ""
	}
	for range maxDepth {
		p, ok := lookup(child.ppid)
		if !ok || child.ppid == child.pid || (p.start != 0 && child.start != 0 && p.start > child.start) {
			return "" // gone, or its pid now belongs to a process younger than its child
		}
		if name := program(p.name); !shells[name] {
			return fmt.Sprintf("%s:%d:%d", name, p.pid, p.start)
		}
		child = p
	}
	return ""
}

// Alive reports whether the agent an ID names still runs. When it can't tell,
// it says that it does.
func Alive(id string) bool { return alive(newLookup(), os.Getpid(), id) }

func alive(lookup func(pid int) (proc, bool), self int, id string) bool {
	parts := strings.Split(id, ":")
	if _, ok := lookup(self); !ok || len(parts) != 3 {
		return true
	}
	pid, err := strconv.Atoi(parts[1])
	if err != nil {
		return true
	}
	p, ok := lookup(pid)
	start := strconv.FormatInt(p.start, 10)
	return ok && (start == parts[2] || p.start == 0 || parts[2] == "0") // another start time: the pid was reused
}

// program turns an executable name into a short id-safe word: "claude" for
// "C:\...\claude.exe".
func program(name string) string {
	name = strings.ToLower(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
	name = strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, name)
	if strings.Trim(name, ".") == "" { // filepath.Base("") is "."
		return "agent"
	}
	return name[:min(len(name), 24)]
}
