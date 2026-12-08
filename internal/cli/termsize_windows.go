//go:build windows

package cli

// Tamaño de la consola (Encargo 8, req 2): GetConsoleScreenBufferInfo de
// x/sys/windows — dependencia YA transitiva del proyecto (color_windows.go,
// live_screen_windows.go); el ancho/alto que cuenta es el de la VENTANA
// visible (srWindow), no el del búfer de pantalla completo (el frame se
// pinta contra lo que el usuario ve).

import (
	"os"

	"golang.org/x/sys/windows"
)

// terminalSize devuelve (ancho, alto) de la ventana visible de la consola.
// ok = false si el handle no es consola (stdout redirigido) o la llamada
// falla — el caller aplica sus defaults (120×24 del encargo).
func terminalSize(f *os.File) (ancho, alto int, ok bool) {
	var csbi windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &csbi); err != nil {
		return 0, 0, false
	}
	w := int(csbi.Window.Right-csbi.Window.Left) + 1
	h := int(csbi.Window.Bottom-csbi.Window.Top) + 1
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}
