//go:build windows

package cli

// Activación del modo de terminal virtual (Windows 10+, conhost/Windows
// Terminal): SIN esto la consola imprime los códigos como texto literal
// (`←[90m`) — el síntoma que motivó este punto. Va sobre el handle de stdout
// vía SetConsoleMode de golang.org/x/sys/windows (ya dependencia del repo,
// sin cgo).

import (
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

// vtOnce/vtOK: UNA activación por proceso (el handle de stdout no cambia a
// lo largo de la ejecución del comando).
var (
	vtOnce sync.Once
	vtOK   bool
)

// enableWindowsVT activa ENABLE_VIRTUAL_TERMINAL_PROCESSING sobre el handle
// de stdout. Devuelve false — y el color se degrada silenciosamente — si
// stdout no es consola (redirigido: GetConsoleMode falla limpio sobre un
// pipe/archivo) o es una consola legacy que no acepta VT.
func enableWindowsVT(out *os.File) bool {
	vtOnce.Do(func() {
		h := windows.Handle(out.Fd())
		var mode uint32
		if err := windows.GetConsoleMode(h, &mode); err != nil {
			return // stdout redirigido (pipe/archivo): no es consola
		}
		if err := windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING); err != nil {
			return // consola legacy sin soporte VT
		}
		vtOK = true
	})
	return vtOK
}
