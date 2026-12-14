package cli

// Mecanismo ÚNICO de decisión de color (§7): los comandos lo resuelven UNA
// vez al arrancar (setupColorMode) y TODO el render consulta colorEnabled()
// — no hay segundas puertas (el isTTY directo que tenía renderSteps y los
// opts.Colors por-comando se retiraron). En Windows la puerta incluye la
// activación del modo VT de la consola (color_windows.go): sin ella el
// terminal imprime los escapes como texto literal (`←[90m`).

import (
	"os"
	"strings"

	"github.com/duvango/mirlum/internal/config"
	"github.com/spf13/cobra"
)

// colorOn es la decisión resuelta; colorEnabled() es la ÚNICA puerta de
// consulta del render (status, doctor, install/uninstall).
var colorOn bool

// colorEnabled informa si el render debe emitir secuencias ANSI.
func colorEnabled() bool { return colorOn }

// setupColorMode resuelve el modo de color UNA vez por ejecución (un comando
// por proceso). Orden: flag --color (root persistente: auto|always|never;
// on/off quedan como alias de config) > config status.colors > auto. En auto
// el color exige: stdout TTY, sin NO_COLOR (estándar https://no-color.org —
// definida con CUALQUIER valor), TERM != dumb y —en Windows— consola con el
// modo VT activado (enableWindowsVT: degradación silenciosa a sin color si
// falla: consola legacy o stdout redirigido).
func setupColorMode(cmd *cobra.Command, cfg config.Config, out *os.File) {
	mode := cfg.Status.Colors
	if f := cmd.Flags().Lookup("color"); f != nil && f.Changed {
		mode = f.Value.String()
	}
	noColor, termDumb := colorEnv()
	colorOn = resolverColor(mode, isTTY(out), noColor, termDumb, enableWindowsVT(out))
}

// resolverColor es la decisión pura (testeable con entradas sintéticas):
// never/off gana SIEMPRE; always/on fuerza SIEMPRE (captura en CI/testing
// aunque la salida vaya a un pipe); auto exige terminal + sin NO_COLOR +
// TERM != dumb + VT disponible (siempre true fuera de Windows).
func resolverColor(mode string, tty, noColor, termDumb, vt bool) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "never", "off":
		return false
	case "always", "on":
		return true
	default:
		return tty && !noColor && !termDumb && vt
	}
}

// colorEnv lee las señales estándar del entorno en TODAS las plataformas:
// NO_COLOR definida (cualquier valor, https://no-color.org) y TERM=dumb.
func colorEnv() (noColor, termDumb bool) {
	_, noColor = os.LookupEnv("NO_COLOR")
	termDumb = strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")
	return noColor, termDumb
}
