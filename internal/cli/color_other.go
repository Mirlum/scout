//go:build !windows

package cli

import "os"

// enableWindowsVT es no-op fuera de Windows: los terminales POSIX interpretan
// los escapes de forma nativa (y en auto el color ya exige TTY).
func enableWindowsVT(*os.File) bool { return true }
