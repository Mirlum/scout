//go:build darwin || linux

package cli

// Terminal size (Task 8, req 2) on POSIX: TIOCGWINSZ via ioctl
// with the syscall package — NO cgo (D1: the binary is CGO_ENABLED=0 and the
// §8.3 cross-compile matrix is not negotiable). Covers the milestone targets
// (darwin/linux, §1.4); the build tag limits to the design's platforms.

import (
	"os"
	"syscall"
	"unsafe"
)

// winsize is the struct that TIOCGWINSZ fills (winsize from termios: rows,
// columns and size in pixels — the pixels are not used).
type winsize struct {
	Row, Col, X, Y uint16
}

// terminalSize returns (width, height) of the terminal. ok = false if the
// handle is not a terminal (stdout redirected) or the ioctl fails — the
// caller applies its defaults (120×24 from the task).
func terminalSize(f *os.File) (width, height int, ok bool) {
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(),
		uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if errno != 0 || ws.Col == 0 || ws.Row == 0 {
		return 0, 0, false
	}
	return int(ws.Col), int(ws.Row), true
}
