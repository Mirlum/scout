// Package paniclog implements the logging policy of an unrecovered panic
// (§6.2, Task 6 requirement 3 + revision): REDUCED and redacted message +
// stack, stderr + sink log (best effort), exit 70 (BSD sysexits
// EX_SOFTWARE). Its own package (under internal) so that TWO paths can
// consume it without an import cycle (internal/cli imports internal/daemon):
//
//   - main: the recover of main (ReportPanic of internal/cli delegates here).
//   - daemon: the recover of its long-lived goroutines (the watcher event
//     handler, the tickers) — a panic in a goroutine does NOT run the
//     deferred calls of main, so that path needs the same report.
//
// LOGGING policy of the panic (§6.2, chosen and documented):
//
//   - The panic MESSAGE and the REDUCED debug.Stack() are logged: only the
//     first StackFrames frames, each reduced to 'package.function' +
//     '\tfile:line'. The argument VALUES of the stack are dropped (the
//     runtime prints them as addresses/hex: they can point at memory
//     contents). BOTH the message and the stack go through the redaction:
//     home → '~' and PatternRedact (API keys, Bearer, emails, paths with a
//     home user) — an arbitrary panic value can carry paths or credentials
//     (Task 6 revision: only the stack used to be redacted and the message
//     went out in the clear).
//   - NEVER transcript contents: the Go stack carries no message contents,
//     and the redaction drops arguments and user paths; the privacy canary
//     (§9.2) sweeps this very file and would still catch any content that
//     slipped through.
//   - The log to the sink is BEST EFFORT: if the datadir cannot be resolved
//     (rare) the panic still lands on stderr — never total silence.
package paniclog

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/redact"
)

// ExitCode is the exit code of an unrecovered panic (BSD sysexits
// EX_SOFTWARE: internal software error). It does not collide with 0/1/2/3
// (§7).
const ExitCode = 70

// StackFrames: stack frames that are kept (the rest are cut: what matters
// for diagnosis is the panic frame, not the whole stack).
const StackFrames = 12

// Report writes the panic to stderr and to the log of the datadir sink
// (best effort) and RETURNS the exit code (ExitCode). It does NOT call
// os.Exit by itself — documented: ReportPanic returns the code and it is
// the CALLER who ends the process with os.Exit (main.go inside its recover;
// the daemon goroutine wrapper does the same). stack is the debug.Stack()
// of the recover.
func Report(rec any, stack []byte) int {
	msg := Message(fmt.Sprintf("%v", rec))
	stk := Stack(stack)
	Write(os.Stderr, msg, stk)
	if ps, err := paths.Default(); err == nil {
		if sink, lerr := logging.Open(filepath.Join(ps.Datadir, "scout.log"),
			logging.Options{Stderr: false, Level: "error"}); lerr == nil {
			sink.Logger().Error("panic: unrecovered panic — the daemon died abruptly (policy §6.2: not silently)",
				"panic", msg, "stack", stk, "pid", os.Getpid())
			sink.Close()
		}
	}
	return ExitCode
}

// Write writes the panic line ("panic: <msg>\n<stack>") to w — the format
// Go prints for an unrecovered panic (stderr-only, exit 2: the format does
// NOT change, the destination and the exit code do).
func Write(w io.Writer, msg, stack string) {
	fmt.Fprintf(w, "panic: %s\n%s\n", msg, stack)
}

// Message reduces the panic MESSAGE to the §6.2 policy: home → ~ and
// PatternRedact (Task 6 revision: the parser errors already went out
// redacted, but an arbitrary panic value with paths or credentials went to
// the log in the clear — now the same treatment as the stack).
func Message(msg string) string {
	return redact.PatternRedact(redactHome(msg))
}

// redactHome replaces the home of the user with '~' (machine paths do not
// travel to the log beyond our own datadir).
func redactHome(s string) string {
	if home, _ := os.UserHomeDir(); home != "" {
		s = strings.ReplaceAll(s, home, "~")
	}
	return s
}

// Stack reduces the Go stack to the §6.2 policy (see above): frames
// 'package.function' + file:line, without argument values, home → ~.
func Stack(stack []byte) string {
	var out []string
	frames := 0
	truncated := false // the ellipsis of the cap goes out ONCE (Task 6 revision)
	for _, raw := range strings.Split(string(stack), "\n") {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		switch {
		case strings.HasPrefix(t, "goroutine "):
			out = append(out, redactHome(t))
		case strings.HasPrefix(line, "\t"):
			// File line of the current frame: "file:line +0x…" → keep
			// file:line (the hex address adds no diagnostic value).
			if i := strings.Index(t, " +0x"); i >= 0 {
				t = t[:i]
			}
			out = append(out, "\t"+redactHome(t))
		default:
			// New frame "package.func(args)" → the arguments are dropped
			// (runtime values: never contents, §6.2).
			if frames >= StackFrames {
				if !truncated {
					out = append(out, "\t…")
					truncated = true
				}
				break
			}
			frames++
			if i := strings.Index(t, "("); i >= 0 {
				t = t[:i] + "(...)"
			}
			out = append(out, redactHome(t))
		}
	}
	return strings.Join(out, "\n")
}
