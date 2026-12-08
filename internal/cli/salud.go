package cli

// SaludDaemon: EL diagnóstico del daemon (C1/C2) compartido por `status` y
// `doctor` — UNA sola lógica (sondeo del lock + frescura de la última muestra
// contra stale_after), TRES presentaciones:
//
//   - status, cabecera: TextoCabecera() — "daemon: vivo/no corriendo (…) ·
//     última muestra hace X" (req 3 del hito C1/C2).
//   - doctor, check "lock/liveness (C2)": livenessDetalle().
//   - doctor, check "frescura (C1)": Stale() + frescuraDetalle().
//
// Antes había DOS lógicas (la del probe en status y la de checkDaemon en
// doctor); ahora ambas consumen ESTE tipo: doctor y status coinciden por
// construcción (test que compara ambos contra el mismo fixture de lock).

import (
	"fmt"
	"time"

	"agentwatch/internal/config"
	"agentwatch/internal/daemon"
	"agentwatch/internal/paths"
)

// SaludDaemon es el diagnóstico compartido del daemon (C1/C2).
type SaludDaemon struct {
	Probe        daemon.LockProbe // sondeo del lock (C2; jamás se toma)
	Running      bool             // probe.Running(): un proceso vivo posee el lock
	LastSampleMS int64            // epoch ms de la ÚLTIMA muestra del buffer (0 = sin muestras)
	NowMS        int64            // epoch ms del instante de la evaluación (reloj inyectable en status)
	StaleAfter   time.Duration    // config thresholds.stale_after (C1)
	ProbeErr     error            // el sondeo del lock NO fue concluyente (permisos/IO en el lockfile); nil = sondeo OK
}

// sondearSaludDaemon construye el diagnóstico compartido: ProbeLock (C2, sin
// tomar el lock) + los umbrales de frescura (C1).
//
// Si ProbeLock falla (permisos/IO en el lockfile) el struct se devuelve
// PARCIAL junto al error: el error del probe afecta al diagnóstico del LOCK
// (C2 — lo reportan lockResumen/livenessDetalle como "sondeo no
// disponible"), NO a la frescura (C1) — son diagnósticos INDEPENDIENTES y
// la frescura es computable con el struct parcial. Devolverlo vacío
// descartaría el newest ya computado y la frescura caería en "última
// muestra nunca" (Stale()=false → OK en doctor), ocultando el WARN real de
// stale (regresión del camino de error de 5cf681c).
func sondearSaludDaemon(ps paths.PathSet, cfg config.Config, now time.Time, newestSampleMS int64) (SaludDaemon, error) {
	probe, err := daemon.ProbeLock(ps.DaemonLock)
	sal := SaludDaemon{
		Probe:        probe,
		Running:      probe.Running(),
		LastSampleMS: newestSampleMS,
		NowMS:        now.UnixMilli(),
		StaleAfter:   cfg.Thresholds.StaleAfter.D(),
		ProbeErr:     err,
	}
	return sal, err
}

// Stale informa si la última muestra venció stale_after (C1): el MISMO
// umbral que aplica evalEstadoInRead por agente y que doctor reporta.
func (s SaludDaemon) Stale() bool {
	return s.LastSampleMS > 0 && s.NowMS-s.LastSampleMS > s.StaleAfter.Milliseconds()
}

// lockResumen es el diagnóstico compacto del lock para la cabecera de status
// (mismo lock, misma verdad que doctor; presentación más corta):
//
//	daemon vivo (PID X) / no corriendo (PID X muerto / lock huérfano) /
//	no corriendo (sin archivo de lock) / no corriendo (lock libre).
func (s SaludDaemon) lockResumen() string {
	// Sondeo no concluyente (permisos/IO en el lockfile): NO se afirma ni
	// "vivo" ni "no corriendo" (reporte honesto, ADR-0008) — lo único
	// verificable es el error del sondeo mismo.
	if s.ProbeErr != nil {
		return "sondeo no disponible (" + s.ProbeErr.Error() + ")"
	}
	switch {
	case s.Running:
		return fmt.Sprintf("vivo (PID %d)", s.Probe.HolderPID)
	case !s.Probe.Exists:
		return "no corriendo (sin archivo de lock)"
	case s.Probe.HolderPID > 0 && !s.Probe.PIDAlive:
		return fmt.Sprintf("no corriendo (PID %d muerto / lock huérfano)", s.Probe.HolderPID)
	default:
		return "no corriendo (lock libre, sin poseedor vivo)"
	}
}

// TextoCabecera es la línea de salud del daemon para la cabecera de status
// (req 3): daemon vivo/no + la hora de la última muestra. Encargo 9: si la
// última muestra ya venció stale_after (buffer congelado — la señal Stale()
// ya existe, misma lógica que doctor) el aviso es ACCIONABLE: dice qué hacer.
// Compartido por `status` one-shot y el frame de cada ciclo del --live.
func (s SaludDaemon) TextoCabecera() string {
	txt := "daemon: " + s.lockResumen()
	if s.LastSampleMS > 0 {
		txt += " · última muestra " + humanAgo(s.LastSampleMS, s.NowMS)
	}
	if s.Stale() {
		txt += " — buffer sin refrescar (más vieja que stale_after): corre `agentwatch watch` para refrescar"
	}
	return txt
}

// livenessDetalle es el check "lock/liveness (C2)" de doctor (mismo sondeo
// que status consume para su cabecera y su campo daemon del JSON).
func (s SaludDaemon) livenessDetalle() string {
	txt := s.Probe.ReasonText()
	if !s.Running {
		txt += " — los estados en lectura serán UNKNOWN daemon_not_running (C1)"
	}
	return txt
}

// frescuraDetalle es la parte de DATO del check "frescura (C1)" de doctor
// (el estado OK/WARN/INFO lo decide el caller con Stale() y la existencia
// de muestras; el texto sale de aquí para que no diverjan las redacciones).
func (s SaludDaemon) frescuraDetalle() string {
	return fmt.Sprintf("última muestra %s (dentro de stale_after %s)",
		humanAgo(s.LastSampleMS, s.NowMS), humanDur(s.StaleAfter))
}
