package cli

import (
	"os"

	"golang.org/x/sys/windows"
)

// terminalOutput reports whether f is a console that renders ANSI escape
// codes, turning them on in older consoles (Windows Terminal already has
// them), and switches the console to UTF-8 so menus and box characters
// render. It is false for a pipe, a file or NUL, and for a console too old
// for escape codes, which then gets plain text.
func terminalOutput(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	_ = windows.SetConsoleOutputCP(65001) // UTF-8; without it menus look garbled but still work
	return mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0 ||
		windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}
