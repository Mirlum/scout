//go:build darwin || linux

package cli

// Tamaño de la terminal (Encargo 8, req 2) en POSIX: TIOCGWINSZ por ioctl
// con el paquete syscall — SIN cgo (D1: el binario es CGO_ENABLED=0 y la
// matriz de cross-compile §8.3 no se negocia). Cubre los objetivos del hito
// (darwin/linux, §1.4); el build tag limita a las plataformas del diseño.

import (
	"os"
	"syscall"
	"unsafe"
)

// winsize es el struct que TIOCGWINSZ llena (winsize de termios: filas,
// columnas y tamaño en píxeles — los píxeles no se usan).
type winsize struct {
	Row, Col, X, Y uint16
}

// terminalSize devuelve (ancho, alto) de la terminal. ok = false si el
// handle no es una terminal (stdout redirigido) o el ioctl falla — el
// caller aplica sus defaults (120×24 del encargo).
func terminalSize(f *os.File) (ancho, alto int, ok bool) {
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(),
		uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if errno != 0 || ws.Col == 0 || ws.Row == 0 {
		return 0, 0, false
	}
	return int(ws.Col), int(ws.Row), true
}
