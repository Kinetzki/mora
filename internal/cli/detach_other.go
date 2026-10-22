//go:build !unix && !windows

package cli

import "syscall"

func detachedProcess() *syscall.SysProcAttr { return nil }
