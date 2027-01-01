// Package cli implements the commands of the single binary: status, doctor,
// export and watch (CLI contract §7 of the design), with table/json render and
// cross-cutting --json.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// Version is set by cmd/scout (main.version) before Execute.
var Version = "dev"

// Execute runs the root command. The exit codes are stable (§7): 0 ok,
// 1 error, 2 incorrect usage, 3 persistent UNKNOWN/critical pending items —
// 3 is handled by cmd/scout with the ErrExit3 sentinel.
func Execute() error {
	return NewRootCmd().Execute()
}

// NewRootCmd builds the root command.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:     "scout",
		Short:   "Read-only local observer for AI agents (claude-code, opencode, hermes, antigravity, codex)",
		Version: Version,
		// No network by design (principle 4, §1.1): no command listens on
		// any port, not even loopback — the buffer database is the
		// interface (D5).
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("scout version {{.Version}}\n")
	// Cross-cutting persistent flags (§7): --json on every command and
	// --config to point at the TOML config (D8).
	root.PersistentFlags().Bool("json", false, "JSON output on the commands that support it (§7)")
	root.PersistentFlags().String("config", "", "path to config.toml (D8: default ~/.config/scout/scout.toml)")
	root.PersistentFlags().String("color", "auto", "ANSI colors: auto|always|never (auto: only on TTY, no NO_COLOR nor TERM=dumb; always forces capture in CI/testing)")
	root.AddCommand(newVersionCmd(), newWatchCmd(), newStatusCmd(), newDoctorCmd(), newExportCmd(), newInstallCmd(), newUninstallCmd(), newServiceCmd(), newDefinitionsCmd(), newSourcesCmd(), newCentralCmd())
	return root
}

// newVersionCmd implements `scout version` (§8.3: `scout version`).
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the version of the binary",
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "scout version %s\n", Version)
			return nil
		},
	}
}
