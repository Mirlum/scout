//go:build windows

package cli

// Console size (Task 8, req 2): GetConsoleScreenBufferInfo from
// x/sys/windows — a dependency ALREADY transitive to the project (color_windows.go,
// live_screen_windows.go); the width/height that counts is that of the VISIBLE
// WINDOW (srWindow), not the full screen buffer's (the frame is
// painted against what the user sees).

import (
	"os"

	"golang.org/x/sys/windows"
)

// terminalSize returns (width, height) of the visible window of the console.
// ok = false if the handle is not a console (stdout redirected) or the call
// fails — the caller applies its defaults (120×24 from the task).
func terminalSize(f *os.File) (width, height int, ok bool) {
	var csbi windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &csbi); err != nil {
		return 0, 0, false
	}
	w := int(csbi.Window.Right-csbi.Window.Left) + 1
	h := int(csbi.Window.Bottom-csbi.Window.Top) + 1
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}
