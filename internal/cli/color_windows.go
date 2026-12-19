//go:build windows

package cli

// Activation of the virtual terminal mode (Windows 10+, conhost/Windows
// Terminal): WITHOUT this the console prints the codes as literal text
// (`←[90m`) — the symptom that motivated this point. It operates on the stdout
// handle via SetConsoleMode from golang.org/x/sys/windows (already a repo
// dependency, no cgo).

import (
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

// vtOnce/vtOK: ONE activation per process (the stdout handle does not change
// throughout the command's execution).
var (
	vtOnce sync.Once
	vtOK   bool
)

// enableWindowsVT enables ENABLE_VIRTUAL_TERMINAL_PROCESSING on the stdout
// handle. Returns false — and the color silently degrades — if stdout is not
// a console (redirected: GetConsoleMode fails cleanly on a
// pipe/file) or it is a legacy console that does not accept VT.
func enableWindowsVT(out *os.File) bool {
	vtOnce.Do(func() {
		h := windows.Handle(out.Fd())
		var mode uint32
		if err := windows.GetConsoleMode(h, &mode); err != nil {
			return // stdout redirected (pipe/file): not a console
		}
		if err := windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING); err != nil {
			return // legacy console without VT support
		}
		vtOK = true
	})
	return vtOK
}
