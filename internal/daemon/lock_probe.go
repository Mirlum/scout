// ProbeLock: el estado del lock del daemon VISTO DESDE LA CLI (§1.4, C2,
// C1): `status`/`doctor` NO toman el lock — lo SONDEAN (intentar
// LOCK_EX|LOCK_NB y soltar inmediatamente). Si el lock está tomado, un
// proceso vivo lo posee (el kernel lo libera al morir: crash-safe). El PID
// dentro del archivo distingue "lock vivo pero muestra vieja" (stale) de
// "PID muerto o lock huérfano" (daemon_not_running).
//
// Encargo 6 (req 1/2): la validación del poseedor compara PID + create_time
// + identidad (nombre/exe de agentwatch):
//   - PID muerto → lock huérfano; el kernel YA liberó el lock, así que el
//     arranque del daemon lo RECLAMA sin intervención (acquireLock solo
//     falla si un proceso VIVO lo posee — lock_windows.go/lock_posix.go).
//   - PID vivo que NO es agentwatch (reutilizado por otro programa, con la
//     hora de creación del lock como árbitro) → NO se trata como daemon
//     activo: daemon_not_running honesto (C1). Jamás se reclama un lock con
//     poseedor vivo: acquireLock fallaría con ErrDaemonEnUso.
//
// meta.daemon_pid es la fila de respaldo consultable SIN lock (§1.4): la
// CLI la lee del buffer cuando el lock no informa.
package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// gopsPidExists: wrapper mínimo (ProbeLock aislado del sampler del daemon).
func gopsPidExists(pid int) (bool, error) {
	return gopsprocess.PidExists(int32(pid))
}

// LockProbe es el resultado del sondeo del lock (§1.4, C2 + Encargo 6).
type LockProbe struct {
	Path       string // ruta del daemon.lock
	Exists     bool   // el archivo existe (aunque nadie lo posea)
	Held       bool   // un proceso VIVO lo posee (lock del kernel)
	HolderPID  int    // PID dentro del archivo (0 = ilegible/ausente)
	PIDAlive   bool   // el PID del archivo está vivo (corroboración; el lock del kernel es la verdad)
	HolderLine string // contenido del archivo (PID + fecha + create_time, §1.4)

	// Encargo 6 (req 2): create_time del poseedor DENTRO del archivo
	// (0 = formato antiguo PID+fecha) y la validación de identidad del
	// poseedor vivo (agentwatch + hora de creación coincidente).
	HolderCreateMS int64
	// HolderIdentity: el poseedor vivo corresponde a agentwatch Y su hora de
	// creación coincide con la del lock. holderIndeterminado cubre el caso
	// "vivo pero ni nombre ni exe legibles": el lock del kernel sigue siendo
	// la verdad (C2) y Running() NO niega al daemon por un sondeo a ciegas.
	HolderIdentity      bool
	HolderIndeterminado bool
	IdentityNote        string // motivo de la validación fallida/inconclusa (para ReasonText)
}

// Running informa si el daemon está vivo según el sondeo (C1): el lock del
// kernel lo posee un proceso vivo Y ese proceso corresponde al daemon
// (identidad validada, Encargo 6 req 2 — un PID reutilizado por otro
// programa no pasa por daemon activo).
func (p LockProbe) Running() bool {
	return p.Held && p.holderConsistente()
}

func (p LockProbe) holderConsistente() bool {
	if !p.PIDAlive {
		return false // el poseedor real del lock no es el PID del archivo
	}
	return p.HolderIdentity || p.HolderIndeterminado
}

// ReasonText humano del estado (para status/doctor, C1).
func (p LockProbe) ReasonText() string {
	switch {
	case p.Running():
		return fmt.Sprintf("daemon vivo (PID %d posee el lock, C2)", p.HolderPID)
	case p.Held && !p.PIDAlive:
		return fmt.Sprintf("lock tomado por un proceso vivo pero el PID %d del archivo está muerto: el poseedor no corresponde al lock → daemon_not_running (C1)", p.HolderPID)
	case p.Held && p.PIDAlive:
		return fmt.Sprintf("lock tomado pero el PID %d del archivo NO es un daemon de agentwatch (%s) → daemon_not_running (C1)", p.HolderPID, p.IdentityNote)
	case !p.Exists:
		return "sin archivo de lock: el daemon no está corriendo (nunca arrancó o limpiado)"
	case p.HolderPID > 0 && !p.PIDAlive:
		return fmt.Sprintf("lock huérfano: el PID %d del lock está muerto → daemon_not_running (C1)", p.HolderPID)
	case p.HolderPID > 0 && p.PIDAlive:
		return fmt.Sprintf("el PID %d del lock está vivo pero NO posee el lock (%s) → daemon_not_running (C1)", p.HolderPID, p.IdentityNote)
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
		p.HolderPID, p.HolderCreateMS = parseHolder(p.HolderLine)
	case os.IsNotExist(err):
		// Sin archivo: el daemon no corre (o el datadir nunca se creó).
		return p, nil
	default:
		return p, fmt.Errorf("daemon: leyendo lock %s: %w", path, err)
	}
	if p.HolderPID > 0 {
		p.PIDAlive = pidAlive(p.HolderPID)
		if p.PIDAlive {
			p.validaIdentidad()
		}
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

// validaIdentidad corrobora que el proceso vivo del PID del archivo ES un
// daemon de agentwatch y que su hora de creación coincide con la registrada
// en el lock (Encargo 6 req 2). Mutuamente excluyentes: HolderIdentity,
// HolderIndeterminado o nota de rechazo.
func (p *LockProbe) validaIdentidad() {
	p.HolderIdentity, p.HolderIndeterminado, p.IdentityNote = validaHolder(p.HolderPID, p.HolderCreateMS, "")
}

// HolderMatches valida (EXPORTADO para cli/uninstall: la señalización exige
// la MISMA validación que el sondeo, Encargo 6 req 2) que el proceso del PID
// corresponde a agentwatch y que su create_time coincide con la del lock.
// Devuelve false con nota para el caso indeterminado: sin verificación
// positiva JAMÁS se señaliza un PID (uninstall, jamás matar un PID arbitrario).
func HolderMatches(pid int, createMS int64, self string) (bool, string) {
	ok, indet, nota := validaHolder(pid, createMS, self)
	if indet {
		return false, nota
	}
	return ok, nota
}

// validaHolder valida que el proceso del PID corresponde a un agentwatch
// (nombre de proceso o exe) y, si el lock lleva create_time, que la hora de
// creación del proceso coincide (un PID reutilizado por otro programa NO
// pasa). self es el exe contra el que se compara además del nombre ("" = solo
// nombre + el exe del proceso actual). Devuelve el veredicto tri-estado:
// identityOK, indeterminado (no se pudo leer nombre/exe: el lock del kernel
// manda) y una nota humana del rechazo o de la indeterminación.
func validaHolder(pid int, createMS int64, self string) (identityOK, indeterminado bool, nota string) {
	proc, err := gopsprocess.NewProcess(int32(pid))
	if err != nil {
		return false, false, "proceso muerto al validar"
	}
	if createMS > 0 {
		ct, cerr := proc.CreateTime()
		switch {
		case cerr != nil:
			return false, true, "create_time del poseedor ilegible (" + cerr.Error() + ")"
		case ct != createMS:
			return false, false, fmt.Sprintf("PID reutilizado: create_time del proceso %d ≠ la del lock %d (Encargo 6)", ct, createMS)
		}
	}
	selfExe := self
	if selfExe == "" {
		selfExe, _ = os.Executable()
	}
	if name, nerr := proc.Name(); nerr == nil && strings.TrimSpace(name) != "" {
		n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), ".exe"))
		if n == "agentwatch" || n == filepath.Base(strings.TrimSuffix(selfExe, ".exe")) {
			return true, false, ""
		}
	}
	if exe, eerr := proc.Exe(); eerr == nil && strings.TrimSpace(exe) != "" {
		if sameExe(exe, selfExe) {
			return true, false, ""
		}
		return false, false, "PID vivo de otro programa (exe " + exe + ")"
	}
	return false, true, "ni nombre ni exe del poseedor legibles"
}

// sameExe compara dos rutas de exe (case-insensitive en Windows, sensible en
// POSIX — el nombre ya cubre el caso del binario renombrado, la RUTA evita
// aceptar el exe de otro programa que solo comparta basename con self).
func sameExe(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// parseHolderPID extrae SOLO el PID de la línea del lock (compatibilidad con
// los mensajes de error de acquireLock y los tests del formato).
func parseHolderPID(line string) int {
	pid, _ := parseHolder(line)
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
