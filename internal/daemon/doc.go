// Package daemon orchestrates the resident cycle `scout watch` (§1.4, §7):
// one headless daemon per user, an OS-level lock over <datadir>/daemon.lock
// with the PID and the date (flock/LockFileEx — it NEVER blocks the SQLite,
// C2; the kernel releases it when the process dies), the fallback row
// meta.daemon_pid queryable without the lock, signal handling (SIGINT/SIGTERM,
// CTRL+C on Windows) and the coordination of the watcher → parse (the step 3
// boundary, untouched) → redact → aggregate → store pipeline (single WAL
// writer). One-shot mode `watch --once` (§7). stale/daemon_not_running are
// NOT emitted here (C1): they are an evaluation on the read of status/doctor
// (step 5). Implemented in step 4 (§12, M1.4).
package daemon
