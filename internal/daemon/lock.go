// Lock del daemon a nivel de SO (§1.4, C2): flock en POSIX / LockFileEx en
// Windows sobre <datadir>/daemon.lock, con PID + fecha DENTRO del archivo.
// PROHIBIDO bloquear el SQLite (C2): en WAL un lock exclusivo impediría las
// lecturas concurrentes de la CLI (viola D5). El kernel libera el lock al
// morir el proceso (crash-safe, sin huérfanos); el PID del archivo permite a
// `status` (paso 5) distinguir daemon_not_running (PID muerto o lock
// huérfano) de stale (lock vivo pero muestra vieja).
package daemon

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// ErrDaemonEnUso es el error claro cuando el lock ya está tomado (§1.4
// "coexistencia": un solo daemon por usuario; un segundo `watch` falla con
// mensaje claro y sugiere `status`).
var ErrDaemonEnUso = errors.New("daemon: otro daemon ya posee el lock")

// timeNowUTC: la fecha dentro del lock (§1.4: PID + fecha).
func timeNowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// daemonLock es el lock tomado: cerrar el archivo libera el lock (y el
// kernel lo libera aunque el proceso muera sin cerrar).
type daemonLock struct {
	f    *os.File
	path string
}

// acquireLock toma el lock exclusivo sin bloquear (LOCK_NB / FAIL_IMMEDIATELY).
// Al lograrlo escribe el PID + fecha dentro del archivo (§1.4).
func acquireLock(path string) (*daemonLock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("daemon: abriendo lock %s: %w", path, err)
	}
	if err := lockExclusive(f); err != nil {
		holder := readHolder(path)
		f.Close()
		return nil, fmt.Errorf("%w: %s está tomado por el PID %s — consulta `agentwatch status` o detén ese proceso (C2: el lock es del archivo, JAMÁS del SQLite)",
			ErrDaemonEnUso, path, holder)
	}
	if err := writeHolder(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("daemon: escribiendo PID en %s: %w", path, err)
	}
	return &daemonLock{f: f, path: path}, nil
}

// HolderPID lee el PID del poseedor del lock del archivo (best-effort; para
// el mensaje de error y para `status`, C2).
func readHolder(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "desconocido"
	}
	line := strings.TrimSpace(string(b))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" {
		return "desconocido"
	}
	return line
}

// writeHolder escribe "PID <pid> <fecha>" en el archivo del lock (§1.4).
func writeHolder(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	_, err := fmt.Fprintf(f, "PID %d %s\n", os.Getpid(), timeNowUTC())
	return err
}

// release libera el lock (el archivo NO se borra: el PID dentro queda como
// registro para status; el lock del kernel ya está liberado al cerrar).
func (l *daemonLock) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	return l.f.Close()
}
