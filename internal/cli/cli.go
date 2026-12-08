// Package cli implementa los comandos del binario único: status, doctor,
// export y watch (contrato CLI §7 del diseño), con render tabla/json y --json
// transversal.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// Version la fija cmd/agentwatch (main.version) antes de Execute.
var Version = "dev"

// Execute corre el root command. Los exit codes son estables (§7): 0 ok,
// 1 error, 2 uso incorrecto, 3 UNKNOWN persistente/pendientes críticos —
// el 3 lo maneja cmd/agentwatch con el sentinela ErrExit3.
func Execute() error {
	return NewRootCmd().Execute()
}

// NewRootCmd construye el comando raíz.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:     "agentwatch",
		Short:   "Observador local de solo lectura de agentes de IA (claude-code, opencode, hermes)",
		Version: Version,
		// Sin red por diseño (principio 4, §1.1): ningún comando escucha en
		// ningún puerto, ni siquiera loopback — la BD del buffer es la
		// interfaz (D5).
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("agentwatch version {{.Version}}\n")
	// Flags persistentes transversales (§7): --json en todos los comandos y
	// --config para apuntar a la config TOML (D8).
	root.PersistentFlags().Bool("json", false, "salida JSON en los comandos que la soportan (§7)")
	root.PersistentFlags().String("config", "", "ruta de config.toml (D8: default ~/.config/agentwatch/agentwatch.toml)")
	root.PersistentFlags().String("color", "auto", "colores ANSI: auto|always|never (auto: solo en TTY, sin NO_COLOR ni TERM=dumb; always fuerza para capturar en CI/testing)")
	root.AddCommand(newVersionCmd(), newWatchCmd(), newStatusCmd(), newDoctorCmd(), newExportCmd(), newInstallCmd(), newUninstallCmd(), newServiceCmd())
	return root
}

// newVersionCmd implementa `agentwatch version` (§8.3: `agentwatch version`).
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Muestra la versión del binario",
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "agentwatch version %s\n", Version)
			return nil
		},
	}
}
