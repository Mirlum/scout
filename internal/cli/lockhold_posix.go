//go:build !windows

package cli

// Test helper: TAKE the daemon lock (flock LOCK_EX|LOCK_NB, same as
// lock_posix.go) to simulate a live daemon in the status/doctor
// tests (C1/C2).

import (
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"
)

func holdLockFile(t *testing.T, path string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("opening lock for the holder: %v", err)
	}
	// Task 6: the holder writes its OWN PID (what the real
	// writeHolder does — identity validation compares PID + create_time).
	if _, err := f.WriteString(fmt.Sprintf("PID %d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))); err != nil {
		t.Fatalf("writing holder PID: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		t.Fatalf("taking the holder lock: %v", err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}
