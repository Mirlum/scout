//go:build !windows

package daemon

// flock POSIX (§1.4, C2): LOCK_EX|LOCK_NB — no blocking; the kernel releases
// the lock when the process dies (crash-safe).

import (
	"os"
	"syscall"
)

func lockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// unlockExclusive releases the flock (ProbeLock uses it to RELEASE the probe:
// the CLI NEVER keeps the daemon's lock, C2).
func unlockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
