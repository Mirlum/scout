// Package watcher watches DIRECTORIES with fsnotify (never individual files:
// D9) with a hot set and descriptor limits (§2.5: no FSEvents; kqueue opens
// one descriptor per file on macOS → RLIMIT_NOFILE soft→hard at startup,
// a more aggressive hot set if that is not possible, R3), plus slow
// reconciliation as a safety net (D2, can be disabled; R11: delayed detection
// up to 60 s in cold dirs and immediate promotion upon discovering new
// sources). Implemented in step 4 (§12, M1.4); process corroboration with
// gopsutil (D3/A2) in prober.go. Mandatory verification on a macOS runner with
// a 1000-session fixture (§9.3) — pending mac CI (see step 4 uncertainties).
package watcher
