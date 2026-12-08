// Command agentwatch es el binario único (daemon + CLI) del hito 1: observador
// local de solo lectura de agentes de IA en claude-code, opencode y hermes.
// Sin red, sin cgo, binario estático (§8.3 del diseño).
package main

import (
	"errors"
	"fmt"
	"os"
	"runtime/debug"

	"agentwatch/internal/cli"
)

// version se inyecta en build (§8.3):
//
//	go build -trimpath -ldflags "-s -w -X main.version=<v>" ./cmd/agentwatch
var version = "dev"

func main() {
	// Encargo 6 (req 3): el daemon NO muere en silencio. Un pánico no
	// recuperado se escribe al log del sink (<datadir>/agentwatch.log,
	// política §6.2: mensaje del pánico + stack REDUCIDO y redactado — jamás
	// contenido de transcript) y a stderr, y termina con exit 70 (BSD
	// sysexits EX_SOFTWARE: error interno — distinto de los exit codes
	// semánticos 0/1/2/3 del §7). Antes el pánico solo salía por stderr con
	// exit 2 (default de Go): medido empíricamente antes del cambio.
	defer func() {
		if r := recover(); r != nil {
			os.Exit(cli.ReportPanic(r, debug.Stack()))
		}
	}()
	// Gancho de TEST (Encargo 6): fuerza un pánico para verificar el camino
	// completo (log + exit 70) sin añadir un comando nuevo (no se duplica
	// nada; jamás se documenta como uso general).
	if os.Getenv("AGENTWATCH_FORCE_PANIC") != "" {
		panic("AGENTWATCH_FORCE_PANIC: pánico forzado por el gancho de test")
	}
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
