//go:build !windows

package cli

// Helper de tests: TOMAR el lock del daemon (flock LOCK_EX|LOCK_NB, igual
// que lock_posix.go) para simular un daemon vivo en los tests de
// status/doctor (C1/C2).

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
		t.Fatalf("abriendo lock para el holder: %v", err)
	}
	// Encargo 6: el holder escribe su PID PROPIO (lo que hace el writeHolder
	// real — la validación de identidad compara PID + create_time).
	if _, err := f.WriteString(fmt.Sprintf("PID %d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))); err != nil {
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
