//go:build windows

package cli

// Saving/restoring the Windows console MODE for --live (req 3 of point 4):
// VT support was enabled by point 2's mechanism (enableWindowsVT,
// color_windows.go); here the mode OBSERVED when entering the alternate
// screen is saved and on exit (Ctrl+C included) it is restored with
// SetConsoleMode — the terminal ends up as it was (test:
// TestLiveRestauraModoConsolaWindows, live_test_windows.go).

import (
	"os"

	"golang.org/x/sys/windows"
)

// saveConsoleMode observes the handle's current mode (false if it is not a
// console: stdout redirected → no mode to restore).
func saveConsoleMode(out *os.File) (uint32, bool) {
	var m uint32
	if err := windows.GetConsoleMode(windows.Handle(out.Fd()), &m); err != nil {
		return 0, false
	}
	return m, true
}

// restoreConsoleMode puts back the saved mode (the SAME call the Ctrl+C
// path executes via liveScreen.restore).
func restoreConsoleMode(out *os.File, m uint32) bool {
	return windows.SetConsoleMode(windows.Handle(out.Fd()), m) == nil
}
