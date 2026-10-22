package agentproc

import "golang.org/x/sys/unix"

func newLookup() func(pid int) (proc, bool) {
	return func(pid int) (proc, bool) {
		k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil || int(k.Proc.P_pid) != pid {
			return proc{}, false
		}
		start := k.Proc.P_starttime.Sec*1000 + int64(k.Proc.P_starttime.Usec)/1000
		return proc{pid: pid, ppid: int(k.Eproc.Ppid), name: unix.ByteSliceToString(k.Proc.P_comm[:]), start: start}, true
	}
}
