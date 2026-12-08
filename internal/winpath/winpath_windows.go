//go:build windows

// Normalización de rutas en Windows (Encargo 7, I5): ToSlash + expansión de
// formas cortas 8.3 (GetLongPathNameW, SOLO-LECTURA) + plegado de mayúsculas
// (el FS de Windows es case-insensitive; dos casos son LA MISMA ruta).

package winpath

import (
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var kernel32 = syscall.NewLazyDLL("kernel32.dll")
var procGetLongPathName = kernel32.NewProc("GetLongPathNameW")

func normalize(p string) string {
	s := filepath.ToSlash(strings.TrimSpace(p))
	if s == "" {
		return ""
	}
	if long, ok := longPath(p); ok {
		s = filepath.ToSlash(long)
	}
	return strings.ToLower(s)
}

// longPath expande componentes 8.3 (`RUNNER~1`, `PROGRA~1`) al nombre largo
// REAL del FS (con su mayúscula canónica). Requiere que la ruta exista; sin
// éxito (ruta inexistente, sin ~, error) devuelve false y la entrada queda
// tal cual — la clave sigue siendo estable (el plegado de mayúsculas aplica
// igualmente en normalize).
func longPath(p string) (string, bool) {
	if !strings.Contains(p, "~") {
		return "", false
	}
	w, err := syscall.UTF16PtrFromString(filepath.FromSlash(p))
	if err != nil {
		return "", false
	}
	buf := make([]uint16, 4096)
	n, _, _ := procGetLongPathName.Call(
		uintptr(unsafe.Pointer(w)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)))
	if n == 0 || n > uintptr(len(buf)) {
		return "", false
	}
	return syscall.UTF16ToString(buf[:n]), true
}
