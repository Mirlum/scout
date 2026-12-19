package cli

// UNIQUE color decision mechanism (§7): the commands resolve it ONCE at
// startup (setupColorMode) and ALL render code consults colorEnabled()
// — there are no second gates (the direct isTTY that renderSteps had and the
// per-command opts.Colors were removed). On Windows the gate includes the
// console VT mode activation (color_windows.go): without it the terminal
// prints the escapes as literal text (`←[90m`).

import (
	"os"
	"strings"

	"github.com/mirlum/scout/internal/config"
	"github.com/spf13/cobra"
)

// colorOn is the resolved decision; colorEnabled() is the UNIQUE query gate
// of the render (status, doctor, install/uninstall).
var colorOn bool

// colorEnabled reports whether the render must emit ANSI sequences.
func colorEnabled() bool { return colorOn }

// setupColorMode resolves the color mode ONCE per execution (one command
// per process). Order: --color flag (root persistent: auto|always|never;
// on/off remain as config aliases) > config status.colors > auto. In auto
// the color requires: stdout TTY, no NO_COLOR (standard https://no-color.org —
// defined with ANY value), TERM != dumb and —on Windows— a console with
// VT mode enabled (enableWindowsVT: silent fallback to no color if it
// fails: legacy console or redirected stdout).
func setupColorMode(cmd *cobra.Command, cfg config.Config, out *os.File) {
	mode := cfg.Status.Colors
	if f := cmd.Flags().Lookup("color"); f != nil && f.Changed {
		mode = f.Value.String()
	}
	noColor, termDumb := colorEnv()
	colorOn = resolverColor(mode, isTTY(out), noColor, termDumb, enableWindowsVT(out))
}

// resolverColor is the pure decision (testable with synthetic inputs):
// never/off ALWAYS wins; always/on ALWAYS forces (capture in CI/testing
// even when output goes to a pipe); auto requires terminal + no NO_COLOR +
// TERM != dumb + VT available (always true outside Windows).
func resolverColor(mode string, tty, noColor, termDumb, vt bool) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "never", "off":
		return false
	case "always", "on":
		return true
	default:
		return tty && !noColor && !termDumb && vt
	}
}

// colorEnv reads the standard environment signals on ALL platforms:
// NO_COLOR defined (any value, https://no-color.org) and TERM=dumb.
func colorEnv() (noColor, termDumb bool) {
	_, noColor = os.LookupEnv("NO_COLOR")
	termDumb = strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")
	return noColor, termDumb
}
