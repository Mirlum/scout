package cli

// `scout watch` command (§7): the resident daemon (or `--once` for a
// single cycle — CI and cold path). The status/doctor/export commands (step 5)
// read the buffer in ModeReadOnly and NEVER touch the daemon (D5).
import (
	"github.com/spf13/cobra"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/paths"
)

// newWatchCmd builds `scout watch [--once]` (§7). --config is the root's
// PERSISTENT flag (D8), shared with status/doctor/export.
func newWatchCmd() *cobra.Command {
	var once bool
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Run the resident daemon (or a single cycle with --once)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, err := paths.Default()
			if err != nil {
				return err
			}
			configPath, _ := c.Flags().GetString("config")
			if configPath == "" {
				configPath, _ = config.FindFile(ps.ConfigDir)
			}
			cfg, err := config.Load(configPath)
			if err != nil {
				return err // D8: invalid config → clear error, never silent defaults
			}
			return daemon.Run(c.Context(), daemon.Options{Once: once, Config: &cfg, Paths: &ps, BinaryVersion: Version, ConfigPath: configPath})
		},
	}
	cmd.Flags().BoolVar(&once, "once", false, "run a single discovery+extraction cycle and exit (§7)")
	return cmd
}
