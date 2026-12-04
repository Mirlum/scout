// Command agentwatch es el binario único (daemon + CLI) del hito 1: observador
// local de solo lectura de agentes de IA en claude-code, opencode y hermes.
// Sin red, sin cgo, binario estático (§8.3 del diseño).
package main

import (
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
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1) // exit codes estables: 1 error, 2 uso incorrecto, 3 UNKNOWN persistente (§7)
	}
}
