package cli

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableTerminalOutput turns on ANSI escape handling and UTF-8 in older
// Windows consoles, so colours, menus and box characters render.
func enableTerminalOutput() {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		h := windows.Handle(f.Fd())
		var mode uint32
		if windows.GetConsoleMode(h, &mode) == nil { // fails for a pipe or file, which needs nothing
			_ = windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) // Windows Terminal already has it
		}
	}
	_ = windows.SetConsoleOutputCP(65001) // UTF-8; without it menus look garbled but still work
}
