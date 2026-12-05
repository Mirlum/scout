//go:build windows

package daemon

// LockFileEx (§1.4, C2): LOCKFILE_EXCLUSIVE_LOCK|LOCKFILE_FAIL_IMMEDIATELY.
// El byte de lock va en un offset LEJANO del contenido: el PID + fecha del
// archivo debe seguir LEGIBLE por otros procesos (status distingue
// daemon_not_running de stale con él, C2/§1.4) — LockFileEx bloquea por
// rango de bytes, así que el rango no debe cubrir el texto del PID. El
// kernel libera el lock al morir el proceso (crash-safe, sin huérfanos).
import (
	"os"

	"golang.org/x/sys/windows"
)

// lockOffset: byte de lock lejos del contenido (el PID vive en el offset 0).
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

// unlockExclusive libera el byte de lock (ProbeLock lo usa para SOLTAR el
// sondeo: la CLI jamás conserva el lock del daemon, C2).
func unlockExclusive(f *os.File) error {
	var ol windows.Overlapped
	ol.Offset = lockOffset
	return windows.UnlockFileEx(
		windows.Handle(f.Fd()),
		0, 1, 0, &ol,
	)
}
