//go:build !windows

package cli

import "os"

// POSIX (Linux/macOS): there is no API console mode to save — the
// terminals process VT natively and restoration is by sequences
// (liveScreen.restore: visible cursor + primary buffer). The mac/linux CI
// covers the --live behavior on those platforms (§9.3).

func saveConsoleMode(*os.File) (uint32, bool) { return 0, false }

func restoreConsoleMode(*os.File, uint32) bool { return true }
