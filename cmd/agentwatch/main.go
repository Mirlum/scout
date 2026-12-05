// Command agentwatch es el binario único (daemon + CLI) del hito 1: observador
// local de solo lectura de agentes de IA en claude-code, opencode y hermes.
// Sin red, sin cgo, binario estático (§8.3 del diseño).
package main

import (
	"errors"
	"fmt"
	"os"

	"agentwatch/internal/cli"
)

// version se inyecta en build (§8.3):
//
//	go build -trimpath -ldflags "-s -w -X main.version=<v>" ./cmd/agentwatch
var version = "dev"

func main() {
	cli.Version = version
	if err := cli.Execute(); err != nil {
		// Exit codes estables (§7): 1 error, 2 uso incorrecto (cobra), y el
		// 3 = UNKNOWN persistente/pendientes críticos (sentinela ErrExit3 —
		// el comando YA imprimió su reporte; el error no se repite).
		code := 1
		if errors.Is(err, cli.ErrExit3) {
			code = 3
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
}
