//go:build windows

package cli

// Helper de tests: TOMAR el lock del daemon (LockFileEx en el MISMO byte
// lejos del contenido que lock_windows.go, offset 1<<20) para simular un
// daemon vivo en los tests de status/doctor (C1/C2). Encargo 6: escribe el
// PID PROPIO del holder (lo que el writeHolder real hace): la validación de
// identidad del poseedor (lock_probe.go) compara PID + create_time — un
// fixture con PID muerto en el archivo y lock del kernel vivo sería un
// estado que el daemon real no puede producir.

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
		t.Fatalf("abriendo lock para el holder: %v", err)
	}
	if _, err := f.WriteString(fmt.Sprintf("PID %d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))); err != nil {
		t.Fatalf("escribiendo PID del holder: %v", err)
	}
	var ol windows.Overlapped
	ol.Offset = holdLockOffset
	if err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		f.Close()
		t.Fatalf("tomando el lock del holder: %v", err)
	}
	return func() {
		var ol windows.Overlapped
		ol.Offset = holdLockOffset
		_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
		f.Close()
	}
}
