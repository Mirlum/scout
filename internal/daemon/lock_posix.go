//go:build !windows

package daemon

// flock POSIX (§1.4, C2): LOCK_EX|LOCK_NB — sin bloqueo; el kernel libera el
// lock al morir el proceso (crash-safe).

import (
	"os"
	"syscall"
)

func lockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
