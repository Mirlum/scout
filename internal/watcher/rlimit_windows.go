//go:build windows

package watcher

// Windows does not have RLIMIT_NOFILE: RDCW (ReadDirectoryChangesW) does not
// open one descriptor per file within the watched directory (it is natively
// recursive, §2.0), so the kqueue descriptor limit (R3) does not apply.
// The N_A status is reported by doctor as "not applicable on this platform".
func raiseNOFILE() NOFILEStatus {
	return NOFILEStatus{N_A: true}
}

// NOFILENow READS (or on Windows: reports N/A) the limits — doctor §2.5.
func NOFILENow() NOFILEStatus {
	return NOFILEStatus{N_A: true}
}
