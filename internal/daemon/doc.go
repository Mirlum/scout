// Package daemon orquesta el ciclo residente `agentwatch watch`: daemon por
// usuario headless, lock a nivel de SO sobre <datadir>/daemon.lock con PID y
// fecha (flock/LockFileEx — JAMÁS bloquea el SQLite, C2), manejo de señales y
// coordinación del pipeline discovery → watcher → parse → redact → aggregate
// → store.
package daemon
