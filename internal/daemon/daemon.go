package daemon

// TODO(M1.4, §12 paso 4): ciclo residente (§1.4, §7) —
//   - lock a nivel de SO sobre <datadir>/daemon.lock con PID + fecha dentro
//     (flock POSIX / LockFileEx Windows); un segundo `watch` del mismo usuario
//     falla con mensaje claro y sugiere `status`; el kernel libera el lock al
//     morir el proceso (crash-safe). PROHIBIDO bloquear el SQLite (C2).
//   - señal limpia: SIGINT/SIGTERM (POSIX), CTRL+C/CTRL_CLOSE (Windows).
//   - integración como servicio del usuario: systemd --user / LaunchAgent /
//     tarea programada por usuario; nunca servicio del sistema con elevación
//     (ADR-0011). Linux y macOS objetivos principales (§1.4).
//   - modo one-shot `watch --once` (mismo pipeline, un ciclo y sale).

// Daemon es el stub del ciclo residente.
type Daemon struct{}
