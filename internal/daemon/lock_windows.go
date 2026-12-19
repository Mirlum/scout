//go:build windows

package daemon

// LockFileEx (§1.4, C2): LOCKFILE_EXCLUSIVE_LOCK|LOCKFILE_FAIL_IMMEDIATELY.
// The lock byte is at a FAR offset from the content: the PID + date of the
// file must stay READABLE by other processes (status tells daemon_not_running
// from stale with it, C2/§1.4) — LockFileEx locks by byte range, so the range
// must not cover the PID text. The kernel releases the lock when the process
// dies (crash-safe, no orphans).
import (
	"os"

	"golang.org/x/sys/windows"
)

// lockOffset: the lock byte far from the content (the PID lives at offset 0).
const lockOffset = 1 << 20

func lockExclusive(f *os.File) error {
	var ol windows.Overlapped
	ol.Offset = lockOffset
	return windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &ol,
	)
}

// unlockExclusive releases the lock byte (ProbeLock uses it to RELEASE the
// probe: the CLI NEVER keeps the daemon's lock, C2).
func unlockExclusive(f *os.File) error {
	var ol windows.Overlapped
	ol.Offset = lockOffset
	return windows.UnlockFileEx(
		windows.Handle(f.Fd()),
		0, 1, 0, &ol,
	)
}
