//go:build windows

package cli

// Guardado/restauración del MODO de consola de Windows para el --live (req 3
// del punto 4): el soporte VT lo activó el mecanismo del punto 2
// (enableWindowsVT, color_windows.go); aquí el modo OBSERVADO al entrar en
// la pantalla alterna se guarda y al salir (Ctrl+C incluido) se devuelve con
// SetConsoleMode — la terminal queda como estaba (test:
// TestLiveRestauraModoConsolaWindows, live_test_windows.go).

import (
	"os"

	"golang.org/x/sys/windows"
)

// saveConsoleMode observa el modo actual del handle (false si no es consola:
// stdout redirigido → no hay modo que restaurar).
func saveConsoleMode(out *os.File) (uint32, bool) {
	var m uint32
	if err := windows.GetConsoleMode(windows.Handle(out.Fd()), &m); err != nil {
		return 0, false
	}
	return m, true
}

// restoreConsoleMode repone el modo guardado (la MISMA llamada que el camino
// de Ctrl+C ejecuta vía liveScreen.restore).
func restoreConsoleMode(out *os.File, m uint32) bool {
	return windows.SetConsoleMode(windows.Handle(out.Fd()), m) == nil
}
