package cli

// Comando `scout watch` (§7): el daemon residente (o `--once` para un
// único ciclo — CI y camino frío). Los comandos status/doctor/export (paso 5)
// leen el buffer en ModeReadOnly y JAMÁS tocan al daemon (D5).
import (
	"github.com/spf13/cobra"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/paths"
)

// newWatchCmd construye `scout watch [--once]` (§7). El --config es el
// flag PERSISTENTE del root (D8), compartido con status/doctor/export.
func newWatchCmd() *cobra.Command {
	var once bool
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Corre el daemon residente (o un único ciclo con --once)",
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
				return err // D8: config inválida → error claro, nunca defaults silenciosos
			}
			return daemon.Run(c.Context(), daemon.Options{Once: once, Config: &cfg, Paths: &ps})
		},
	}
	cmd.Flags().BoolVar(&once, "once", false, "ejecuta un único ciclo de descubrimiento+extracción y sale (§7)")
	return cmd
}
