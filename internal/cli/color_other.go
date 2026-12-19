//go:build !windows

package cli

import "os"

// enableWindowsVT is a no-op outside Windows: POSIX terminals interpret
// the escapes natively (and in auto mode color already requires a TTY).
func enableWindowsVT(*os.File) bool { return true }
