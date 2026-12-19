//go:build windows

package cli

// Test helper: TAKE the daemon lock (LockFileEx on the SAME byte
// far from lock_windows.go's content, offset 1<<20) to simulate a live
// daemon in the status/doctor tests (C1/C2). Task 6: it writes the
// holder's OWN PID (what the real writeHolder does): the holder's identity
// validation (lock_probe.go) compares PID + create_time — a
// fixture with a dead PID in the file and a live kernel lock would be a
// state that the real daemon cannot produce.

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const holdLockOffset = 1 << 20

func holdLockFile(t *testing.T, path string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("opening lock for the holder: %v", err)
	}
	if _, err := f.WriteString(fmt.Sprintf("PID %d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))); err != nil {
		t.Fatalf("writing holder PID: %v", err)
	}
	var ol windows.Overlapped
	ol.Offset = holdLockOffset
	if err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		f.Close()
		t.Fatalf("taking the holder lock: %v", err)
	}
	return func() {
		var ol windows.Overlapped
		ol.Offset = holdLockOffset
		_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
		f.Close()
	}
}
