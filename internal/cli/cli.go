// Package cli implementa los comandos del binario único: status, doctor,
// export y watch (contrato CLI §7 del diseño), con render tabla/json y --json
// transversal. En este scaffold solo existen el root y el comando version.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// Version la fija cmd/agentwatch (main.version) antes de Execute.
var Version = "dev"

// Execute corre el root command.
func Execute() error {
	return NewRootCmd().Execute()
}

// NewRootCmd construye el comando raíz.
// TODO(M1.4, §12 paso 5): comandos reales status / doctor / export / watch (§7),
// flags persistentes --json y --config, exit code 3 para UNKNOWN persistente.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:     "agentwatch",
		Short:   "Observador local de solo lectura de agentes de IA (claude-code, opencode, hermes)",
		Version: Version,
		// Sin red por diseño (principio 4, §1.1): ningún comando escucha en
		// ningún puerto, ni siquiera loopback.
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("agentwatch version {{.Version}}\n")
	root.AddCommand(newVersionCmd(), newWatchCmd())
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
