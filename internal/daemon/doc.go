// Package daemon orquesta el ciclo residente `agentwatch watch` (§1.4, §7):
// daemon por usuario headless, lock a nivel de SO sobre <datadir>/daemon.lock
// con PID y fecha (flock/LockFileEx — JAMÁS bloquea el SQLite, C2; el kernel
// libera al morir), fila de respaldo meta.daemon_pid consultable sin lock,
// manejo de señales (SIGINT/SIGTERM, CTRL+C en Windows) y coordinación del
// pipeline watcher → parse (frontera del paso 3, sin tocar) → redact →
// aggregate → store (escritor único WAL). Modo one-shot `watch --once`
// (§7). stale/daemon_not_running NO se emiten aquí (C1): son evaluación en
// lectura de status/doctor (paso 5). Implementado en el paso 4 (§12, M1.4).
package daemon
