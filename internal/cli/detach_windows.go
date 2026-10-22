package cli

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// detachedProcess gives the background hub a hidden console of its own: it
// outlives this terminal, Ctrl+C here doesn't reach it, and the git and
// claude commands it runs don't flash windows.
func detachedProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}
