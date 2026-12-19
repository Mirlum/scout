// ReportPanic (Task 6, req 3): main's recover — the daemon does not die in
// silence. An unrecovered panic is written TO THE SINK LOG
// (<datadir>/scout.log) and to stderr, and the process ends with exit 70
// (BSD sysexits EX_SOFTWARE), distinct from the semantic exit codes 0/1/2/3
// of §7.
//
// The panic logging POLICY (§6.2: message + REDUCED and
// redacted stack, best-effort sink) lives in internal/paniclog — shared with
// the daemon GOROUTINES' recover (Task 6 review: a panic
// in a goroutine does not invoke main's deferred calls and needs the same
// report; internal/cli imports internal/daemon, so the core cannot
// live here without an import cycle).
package cli

import "github.com/mirlum/scout/internal/paniclog"

// ReportPanic writes the panic to the datadir sink (best effort) and to
// stderr, and returns the exit code (paniclog.ExitCode = 70). DELEGATES to
// internal/paniclog (shared §6.2 policy). stack is debug.Stack() from
// main's recover.
//
// It does NOT call os.Exit by itself — documented (Task 6 review):
// it returns the code and it is the CALLER who finishes with os.Exit (main.go
// does it inside its recover; the daemon goroutines' wrapper likewise).
func ReportPanic(rec any, stack []byte) int {
	return paniclog.Report(rec, stack)
}
