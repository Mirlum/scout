package cli

// Comando `agentwatch watch` (§7): el daemon residente (o `--once` para un
// único ciclo — CI y camino frío). Los comandos status/doctor/export son el
// paso 5 (§12): NO se implementan aquí (prohibido en el paso 4).
import (
	"github.com/spf13/cobra"

	"agentwatch/internal/config"
	"agentwatch/internal/daemon"
	"agentwatch/internal/paths"
)

// newWatchCmd construye `agentwatch watch [--once] [--config PATH]` (§7).
func newWatchCmd() *cobra.Command {
	var once bool
	var configPath string
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Corre el daemon residente (o un único ciclo con --once)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, err := paths.Default()
			if err != nil {
				return err
			}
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
	cmd.Flags().StringVar(&configPath, "config", "", "ruta de config.toml (D8: default ~/.config/agentwatch/agentwatch.toml)")
	return cmd
}
