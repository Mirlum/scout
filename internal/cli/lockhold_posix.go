//go:build !windows

package cli

// Helper de tests: TOMAR el lock del daemon (flock LOCK_EX|LOCK_NB, igual
// que lock_posix.go) para simular un daemon vivo en los tests de
// status/doctor (C1/C2).

import (
	"os"
	"syscall"
	"testing"
)

func holdLockFile(t *testing.T, path string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("abriendo lock para el holder: %v", err)
	}
	if _, err := f.WriteString("PID 999999 2026-01-01T00:00:00Z\n"); err != nil {
		t.Fatalf("escribiendo PID del holder: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		t.Fatalf("tomando el lock del holder: %v", err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}
