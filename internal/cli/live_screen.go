package cli

// liveScreen: the refresh mechanism of `--live` (v1.6, point 4, req 3).
//
// DOCUMENTED CHOICE — alternate screen, with a per-cycle cursor-home +
// clear-below refresh INSIDE it:
//
//   - The user's content (shell, primary buffer scrollback) stays intact
//     during the session and is handed back AS-IS on exit: the restore
//     (\x1b[?25h + \x1b[?1049l + Windows console mode) ALWAYS runs,
//     including exit via Ctrl+C/SIGTERM.
//   - A cycle NEVER clears the whole screen (forbidden): only
//     \x1b[H (cursor home) +, AFTER each frame line,
//     \x1b[K (erase to end of line — Assignment 8, req 1) + at the
//     end of the frame \x1b[0J (erase FROM the cursor down, the
//     leftovers of the previous frame). The frame NEVER exceeds the
//     terminal height (renderFrame budgets it against the measured
//     viewport: a taller frame would SCROLL and the residue would fall
//     outside clear-below — Assignment 7/8 diagnosis).
//   - On Windows the VT support is enabled by the SAME mechanism of
//     point 2 (enableWindowsVT, color_windows.go — SetConsoleMode/VT on
//     stdout); the console mode observed on ENTER is saved and RESTORED
//     on exit (live_screen_windows.go) — on all 3 platforms.
//
// Honest degradation: no terminal (pipe) or legacy Windows console without
// VT → newLiveScreen returns nil and --live runs in delta mode (one
// line per change, req 4).

import (
	"fmt"
	"io"
	"os"
)

// Refresh sequences (the rest of the ANSI lives in render.go).
const (
	seqAltEnter   = "\x1b[?1049h" // ENTER the alternate screen
	seqAltExit    = "\x1b[?1049l" // back to the primary buffer (restore)
	seqCursorHide = "\x1b[?25l"   // hide cursor (no per-refresh blink)
	seqCursorShow = "\x1b[?25h"   // cursor visible again (restore)
	seqCursorHome = "\x1b[H"      // cursor home (per-cycle refresh)
	seqClearBelow = "\x1b[0J"     // erase FROM the cursor (never \x1b[2J)
	// seqClearLine (Assignment 8, req 1): \x1b[K — erase TO THE END OF THE
	// LINE after writing each frame line. Without it, a new line shorter
	// than the one that occupied that position in the previous frame leaves
	// the old one's tail on screen (the "text leftovers between frames"
	// diagnosed by Assignment 7 — e.g. '19.8h ago· Ctrl+C to exit)').
	seqClearLine = "\x1b[K"
)

// frameNL is the frame's line terminator (Assignment 8, req 1): EXPLICIT CRLF.
// A bare \n does NOT guarantee returning to column 0 — xterm/Windows Terminal/
// iTerm2 interpret it as pure LF (column preserved) when the app paints with
// VT sequences, and the frame would come out diagonal (the "footer glued to
// other lines"). The explicit CRLF is correct in BOTH terminal families;
// with the ONLCR discipline of conhost/termios the extra \n is a no-op.
const frameNL = "\r\n"

// liveScreen is the terminal state during --live.
type liveScreen struct {
	out     io.Writer // frame destination (stdout in production)
	file    *os.File  // handle for the Windows console mode
	tty     bool      // terminal with VT support (pipe/legacy → nil screen)
	mode    uint32    // console mode saved on enter (Windows)
	hasMode bool      // false = nothing to restore via API (POSIX/pipe)
}

// newLiveScreen decides the output mode. Returns nil when NO alternate
// screen is possible: stdout is not a terminal (pipe) or —on Windows— the
// console does not accept VT (legacy); the caller falls back to delta mode
// with a warning.
func newLiveScreen(out *os.File) *liveScreen {
	if !isTTY(out) || !enableWindowsVT(out) {
		return nil
	}
	s := &liveScreen{out: out, file: out, tty: true}
	s.mode, s.hasMode = saveConsoleMode(out)
	return s
}

// enter switches to the alternate screen and hides the cursor.
func (s *liveScreen) enter() {
	if s == nil || !s.tty {
		return
	}
	fmt.Fprint(s.out, seqAltEnter+seqCursorHide)
}

// home positions the cursor at the start for the cycle's refresh (the frame
// appends \x1b[0J at the end: erase only from the cursor — NEVER \x1b[2J).
func (s *liveScreen) home() {
	if s == nil || !s.tty {
		return
	}
	fmt.Fprint(s.out, seqCursorHome)
}

// escribir dumps ONE full frame (a single Write, no flicker).
func (s *liveScreen) write(frame string) {
	if s == nil || !s.tty {
		return
	}
	fmt.Fprint(s.out, frame)
}

// restore returns the terminal EXACTLY as it was (req 3): visible cursor,
// primary buffer and —on Windows— the console mode saved in enter().
// Idempotent and safe on a nil *liveScreen (delta mode).
func (s *liveScreen) restore() {
	if s == nil || !s.tty {
		return
	}
	// Sequences first (leaving the alternate screen requires VT still active
	// on Windows), then the console mode as it was.
	fmt.Fprint(s.out, seqCursorShow+seqAltExit)
	if s.hasMode {
		restoreConsoleMode(s.file, s.mode)
	}
}
