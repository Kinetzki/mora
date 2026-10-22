//go:build !windows

package cli

import (
	"os"

	"golang.org/x/term"
)

// terminalOutput reports whether f is a terminal; they all render ANSI
// escape codes.
func terminalOutput(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
