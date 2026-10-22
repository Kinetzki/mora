package gitx

import "syscall"

// longPath expands 8.3 short names (C:\Users\KINETZ~1) so the same file always
// produces the same repo-relative path.
func longPath(p string) string {
	short, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return p
	}
	buf := make([]uint16, 260)
	for {
		n, err := syscall.GetLongPathName(short, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 {
			return p
		}
		if int(n) <= len(buf) {
			return syscall.UTF16ToString(buf[:n])
		}
		buf = make([]uint16, n)
	}
}
