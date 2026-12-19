// Recover of a panic in the daemon GOROUTINES (Task 6, revision of revision
// requirement 3): the watcher event handler and the tickers run in their OWN
// stack — the `defer recover` of main (cmd/scout) does NOT run for them (a
// panic in goroutine B does not run the deferred calls of main) → the
// process used to die with exit 2 stderr-only and the requirement "the
// daemon does not die silently" was only half met, exactly in the goroutine
// where the historical panics happen (the ticker regression that motivated
// the stopMu of conStop).
//
// The policy is THE SAME as §6.2 (internal/paniclog, shared with the
// ReportPanic of main): redacted message + stack to the sink log and to
// stderr, and the process ends with exit 70. The recover cannot resume the
// goroutine: the report goes to the ALREADY OPEN sink of the daemon (the one
// of <datadir>/scout.log — d.log, also in tests with an injected datadir;
// the report of main opens its own, but here the right sink already exists).
package daemon

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/mirlum/scout/internal/paniclog"
)

// conRecover runs fn in the CURRENT goroutine with a panic recover: the
// caller launches it with `go d.conRecover(name, fn)`. A panic in fn is
// reported with the §6.2 policy (panicDeGoroutine) and the process ends with
// exit 70 — the goroutine is NOT resumed (there is no safe way: the panic
// leaves the state of the daemon indeterminate; "it does not die silently"
// means a DOCUMENTED death, not a zombie).
//
// name is the name of the component (the watcher event handler, the
// reconciliation ticker, …) so the log says WHERE it died.
func (d *Daemon) conRecover(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			d.panicDeGoroutine(name, r, debug.Stack())
		}
	}()
	fn()
}

// panicDeGoroutine reports the panic and ENDS the process with exit 70
// (paniclog.ExitCode; as ReportPanic does not exit by itself, here it does
// os.Exit — the recover cannot return the control). The log to the daemon
// sink is best effort (a sink already closed by the cleanup does not block
// the exit: stderr and exit 70 go out anyway — never total silence, §6.2).
func (d *Daemon) panicDeGoroutine(name string, r any, stk []byte) {
	msg := paniclog.Message(fmt.Sprintf("%v", r))
	st := paniclog.Stack(stk)
	paniclog.Write(os.Stderr, msg, st)
	if d.log != nil {
		d.log.Logger().Error(
			"panic: unrecovered panic in goroutine "+name+" — the daemon died abruptly (policy §6.2: not silently)",
			"panic", msg, "stack", st, "pid", os.Getpid())
	}
	os.Exit(paniclog.ExitCode)
}
