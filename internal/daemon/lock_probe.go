// ProbeLock: el estado del lock del daemon VISTO DESDE LA CLI (§1.4, C2,
// C1): `status`/`doctor` NO toman el lock — lo SONDEAN (intentar
// LOCK_EX|LOCK_NB y soltar inmediatamente). Si el lock está tomado, un
// proceso vivo lo posee (el kernel lo libera al morir: crash-safe). El PID
// dentro del archivo distingue "lock vivo pero muestra vieja" (stale) de
// "PID muerto o lock huérfano" (daemon_not_running).
//
// meta.daemon_pid es la fila de respaldo consultable SIN lock (§1.4): la
// CLI la lee del buffer cuando el lock no informa.
package daemon

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// gopsPidExists: wrapper mínimo (ProbeLock aislado del sampler del daemon).
func gopsPidExists(pid int) (bool, error) {
	return gopsprocess.PidExists(int32(pid))
}

// LockProbe es el resultado del sondeo del lock (§1.4, C2).
type LockProbe struct {
	Path       string // ruta del daemon.lock
	Exists     bool   // el archivo existe (aunque nadie lo posea)
	Held       bool   // un proceso VIVO lo posee (lock del kernel)
	HolderPID  int    // PID dentro del archivo (0 = ilegible/ausente)
	PIDAlive   bool   // el PID del archivo está vivo (corroboración; el lock del kernel es la verdad)
	HolderLine string // contenido del archivo (PID + fecha, §1.4)
}

// Running informa si el daemon está vivo según el sondeo (C1).
func (p LockProbe) Running() bool { return p.Held }

// Reason humano del estado (para status/doctor, C1).
func (p LockProbe) ReasonText() string {
	switch {
	case p.Held:
		return fmt.Sprintf("daemon vivo (PID %d posee el lock, C2)", p.HolderPID)
	case !p.Exists:
		return "sin archivo de lock: el daemon no está corriendo (nunca arrancó o limpiado)"
	case p.HolderPID > 0 && !p.PIDAlive:
		return fmt.Sprintf("lock huérfano: el PID %d del lock está muerto → daemon_not_running (C1)", p.HolderPID)
	default:
		return "lock libre: ningún proceso vivo lo posee → daemon_not_running (C1)"
	}
}

// ProbeLock sondea el lock (LOCK_EX|LOCK_NB sobre UN byte lejos del contenido
// — el texto del PID en el offset 0 sigue legible en Windows, LockFileEx es
// por rango). Si el lock se logra, NADIE lo posee y se suelta de inmediato.
func ProbeLock(path string) (LockProbe, error) {
	p := LockProbe{Path: path}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		p.Exists = true
		p.HolderLine = strings.TrimSpace(string(b))
		p.HolderPID = parseHolderPID(p.HolderLine)
	case os.IsNotExist(err):
		// Sin archivo: el daemon no corre (o el datadir nunca se creó).
		return p, nil
	default:
		return p, fmt.Errorf("daemon: leyendo lock %s: %w", path, err)
	}
	if p.HolderPID > 0 {
		p.PIDAlive = pidAlive(p.HolderPID)
	}

	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		// Sin permiso para abrir el lock no se puede sondear; el estado del
		// archivo es lo que hay (reporte honesto, ADR-0008).
		return p, fmt.Errorf("daemon: abriendo lock %s para sondear: %w", path, err)
	}
	defer f.Close()
	if err := lockExclusive(f); err != nil {
		// Tomado: un proceso vivo lo posee (el kernel lo habría liberado al
		// morir, C2). NO se suelta porque no se tomó.
		p.Held = true
		return p, nil
	}
	// Logrado: nadie lo poseía. Soltar de inmediato (la CLI jamás conserva
	// el lock del daemon, C2/D5).
	_ = unlockExclusive(f)
	return p, nil
}

// parseHolderPID extrae el PID de "PID <pid> <fecha>" (writeHolder, §1.4).
func parseHolderPID(line string) int {
	fields := strings.Fields(line)
	if len(fields) == 0 || fields[0] != "PID" || len(fields) < 2 {
		return 0
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0
	}
	return pid
}

// pidAlive informa si un PID está vivo (gopsutil v4, D3 — puro-Go, ya en el
// árbol de dependencias por la corroboración de procesos A2).
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	alive, err := gopsPidExists(pid)
	return err == nil && alive
}
