package agentproc

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// newLookup reads the process table once: Windows lists parents only in a
// snapshot of every process.
func newLookup() func(pid int) (proc, bool) {
	procs := map[int]proc{}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err == nil {
		defer windows.CloseHandle(snap)
		e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
		for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
			procs[int(e.ProcessID)] = proc{pid: int(e.ProcessID), ppid: int(e.ParentProcessID), name: windows.UTF16ToString(e.ExeFile[:])}
		}
	}
	return func(pid int) (proc, bool) {
		p, ok := procs[pid]
		if ok {
			p.start = startTime(pid)
		}
		return p, ok
	}
}

// startTime is when pid started, in milliseconds since 1601; 0 when unknown.
func startTime(pid int) int64 {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0
	}
	return created.Nanoseconds() / 1e6
}
