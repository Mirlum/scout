// `scout install` (Option A: the binary IS the installer). Installs
// scout PER USER (§1.4 — design rule, not an option): running
// binary → the user's folder, the user's PATH, and the user's autostart
// (scheduled task / systemd --user unit / LaunchAgent).
// Idempotent: running it again updates the binary if it is newer and
// duplicates nothing. The shared mechanics and the per-OS code live in
// lifecycle.go, install_templates.go and the install_* files per platform.
package cli

import (
	"fmt"
	"os"

	"github.com/mirlum/scout/internal/config"
	"github.com/spf13/cobra"
)

// InstallOptions parameterizes `scout install`.
type InstallOptions struct {
	NoTask   bool   // binary+PATH only (no autostart)
	RunNow   bool   // launch the first `watch` in the background after installing
	TaskName string // the scheduled task's name (Windows; hidden: tests use a different name)
	JSON     bool
}

func newInstallCmd() *cobra.Command {
	var opts InstallOptions
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install scout PER USER: binary + PATH + autostart (no elevation, §1.4)",
		Long: `Installs scout per user (§1.4: the USER's service, NEVER the system's — it never requests elevation):

  1. Copies the running binary to the user's folder
     (Windows: %LOCALAPPDATA%\scout-bin · Linux/macOS: ~/.local/bin).
  2. Adds that folder to the user's PATH (does not duplicate if already there).
  3. Creates the user's autostart WITH SUPERVISION (Task 6:
     if the daemon dies abruptly, it relaunches itself):
     - Windows: ONLOGON /RL LIMITED scheduled task (no /RU SYSTEM)
       with automatic restart (3 retries every 1 min on failure)
     - Linux:   systemd --user unit (~/.config/systemd/user/scout.service)
       with Restart=on-failure + RestartSec
     - macOS:   LaunchAgent (~/Library/LaunchAgents/com.scout.plist)
       with KeepAlive (restart on failure, SuccessfulExit=false)
  4. Prints a summary and suggests ` + "`scout doctor`" + ` (and
     ` + "`scout service status`" + ` queries the supervision).

Idempotent: running it again updates the binary if it is newer.`,
		RunE: func(c *cobra.Command, args []string) error {
			opts.JSON, _ = c.Flags().GetBool("json")
			// install does not load config (D8): auto mode with the root's
			// --color flag (the UNIQUE color mechanism, color.go — renderSteps
			// queries colorEnabled()).
			setupColorMode(c, config.Config{}, os.Stdout)
			steps, err := runInstall(opts)
			renderSteps(os.Stdout, "install", steps, opts.JSON, err != nil)
			return err
		},
	}
	cmd.Flags().BoolVar(&opts.NoTask, "no-task", false, "install binary+PATH only, no autostart")
	cmd.Flags().BoolVar(&opts.RunNow, "run-now", false, "launch the first 'watch' in the background after installing")
	cmd.Flags().StringVar(&opts.TaskName, "task-name", "scout", "the scheduled task's name (hidden; for tests)")
	_ = cmd.Flags().MarkHidden("task-name")
	return cmd
}

// runInstall runs the installation (the steps stay as Checks for the
// render). Hard errors (exit 1) are returned; the report already printed.
func runInstall(opts InstallOptions) ([]Check, error) {
	b := &checkBuilder{}
	g := "install"

	self, err := selfExePath()
	if err != nil {
		return nil, fmt.Errorf("install: locating the running binary: %w", err)
	}
	dir, dest, err := installDest()
	if err != nil {
		return nil, err
	}

	// Cross-cutting rule §1.4: never elevation (honest warning if the process
	// runs elevated/root: the install is the USER's).
	warnElevation(b)

	// Residue of a previous uninstall run from the binary itself
	// (Windows moves it aside as <dest>.old): it is no longer locked, delete it.
	if cleaned := cleanStaleBinary(dest); cleaned != "" {
		b.add(g, "binary (residue)", CheckOK, cleaned)
	}

	// 1) binary (idempotent: replaces if the source is newer).
	detail, err := copyBinaryTo(self, dest)
	if err != nil {
		b.add(g, "binary", CheckFAIL, err.Error())
		return nil, err
	}
	b.add(g, "binary", CheckOK, detail)

	// 2) the user's PATH.
	changed, detail, err := userPathInstall(dir)
	if err != nil {
		b.add(g, "user PATH", CheckFAIL, err.Error())
		return nil, err
	}
	b.add(g, "user PATH", CheckOK, detail)
	_ = changed // the step's detail already reports whether it changed (the reopen-terminal note goes in the render)

	// 3) the user's autostart (§1.4).
	switch {
	case opts.NoTask:
		b.add(g, "autostart", CheckINFO, "skipped by --no-task (binary+PATH only)")
	default:
		autostartInstall(b, dest, opts.TaskName)
	}

	// 4) --run-now: first watch in the background.
	if opts.RunNow {
		if err := startWatchDetached(dest); err != nil {
			b.add(g, "run-now", CheckWARN, fmt.Sprintf("could not launch the first watch: %v — run `scout watch` by hand", err))
		} else {
			b.add(g, "run-now", CheckOK, fmt.Sprintf("first `watch` launched in the background (%s watch); the first sample will take a few seconds — run `scout status`", dest))
		}
	}
	return b.checks, nil
}
