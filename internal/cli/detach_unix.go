//go:build unix

package cli

import "syscall"

// detachedProcess starts the background hub in a session of its own, so
// closing this terminal (SIGHUP) or Ctrl+C here doesn't stop it.
func detachedProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
