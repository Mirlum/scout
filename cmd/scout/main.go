// Command scout is the single binary (daemon + CLI) of milestone 1: a
// local read-only observer of AI agents in claude-code, opencode, hermes and
// antigravity.
// No network, no cgo, static binary (§8.3 of the design).
package main

import (
	"errors"
	"fmt"
	"os"
	"runtime/debug"

	"github.com/mirlum/scout/internal/cli"
)

// version is injected at build time (§8.3):
//
//	go build -trimpath -ldflags "-s -w -X main.version=<v>" ./cmd/scout
var version = "dev"

func main() {
	// Task 6 (req 3): the daemon does NOT die silently. An unrecovered
	// panic is written to the sink log (<datadir>/scout.log, policy §6.2:
	// panic message + REDUCED and redacted stack — never transcript
	// content) and to stderr, and exits with 70 (BSD sysexits EX_SOFTWARE:
	// internal error — distinct from the semantic exit codes 0/1/2/3 of
	// §7). Before, the panic only went to stderr with exit 2 (Go's
	// default): measured empirically before the change.
	defer func() {
		if r := recover(); r != nil {
			os.Exit(cli.ReportPanic(r, debug.Stack()))
		}
	}()
	// TEST hook (Task 6): forces a panic to verify the full path
	// (log + exit 70) without adding a new command (nothing is
	// duplicated; never documented as general usage).
	if os.Getenv("SCOUT_FORCE_PANIC") != "" {
		panic("SCOUT_FORCE_PANIC: panic forced by the test hook")
	}
	cli.Version = version
	if err := cli.Execute(); err != nil {
		// Stable exit codes (§7): 1 error, 2 wrong usage (cobra), and
		// 3 = persistent UNKNOWN/critical pending (sentinel ErrExit3 —
		// the command ALREADY printed its report; the error is not
		// repeated).
		code := 1
		if errors.Is(err, cli.ErrExit3) {
			code = 3
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
}
