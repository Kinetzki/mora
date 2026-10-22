package agentproc

import (
	"os"
	"strconv"
	"strings"
)

// newLookup reads /proc/<pid>/stat: "pid (comm) state ppid ... starttime ...".
func newLookup() func(pid int) (proc, bool) {
	return func(pid int) (proc, bool) {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return proc{}, false
		}
		s := string(data)
		open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')') // comm may itself contain parentheses
		if open < 0 || end < open {
			return proc{}, false
		}
		fields := strings.Fields(s[end+1:]) // from field 3 (state) on
		if len(fields) < 20 {
			return proc{}, false
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			return proc{}, false
		}
		start, _ := strconv.ParseInt(fields[19], 10, 64) // field 22: clock ticks after boot
		return proc{pid: pid, ppid: ppid, name: s[open+1 : end], start: start}, true
	}
}
