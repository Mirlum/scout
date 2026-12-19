//go:build !windows

package watcher

// RLIMIT_NOFILE at startup (§2.5, C3/R3): on macOS the fsnotify backend is
// kqueue and opens one descriptor PER FILE within each watched directory —
// with the macOS default (soft 256) and ~1000 sessions the watcher would fail
// with EMFILE. The daemon raises the soft limit to the hard limit; if it
// cannot (or the hard limit is insufficient), a more aggressive hot set +
// warning in doctor — NEVER a silent failure. Mandatory verification on the
// macOS runner (§9.3): the actual value is recorded by the caller.

import "syscall"

// raiseNOFILE raises the soft limit to the hard limit. It returns the status
// for the log/doctor; on error the watcher degrades explicitly.
func raiseNOFILE() NOFILEStatus {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		return NOFILEStatus{Err: err}
	}
	status := NOFILEStatus{Soft: rl.Cur, Hard: rl.Max}
	if rl.Cur < rl.Max {
		rl.Cur = rl.Max
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
			status.Err = err
			return status
		}
		// Re-read to record the actual value achieved (some kernels
		// limit it lower than the declared hard limit).
		var after syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &after); err == nil {
			status.Soft, status.Hard = after.Cur, after.Max
		}
		status.Raised = true
	}
	return status
}

// NOFILENow READS the limits WITHOUT raising them (doctor reports them,
// §2.5 — raising the limit belongs to watcher startup, not a CLI read).
func NOFILENow() NOFILEStatus {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		return NOFILEStatus{Err: err}
	}
	return NOFILEStatus{Soft: rl.Cur, Hard: rl.Max}
}
