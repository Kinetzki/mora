package cli

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableTerminalOutput turns on ANSI escape handling and UTF-8 in older
// Windows consoles, so menus and box characters render.
func enableTerminalOutput() {
	h := windows.Handle(os.Stdout.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) == nil {
		_ = windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) // Windows Terminal already has it
	}
	_ = windows.SetConsoleOutputCP(65001) // UTF-8; without it menus look garbled but still work
}
