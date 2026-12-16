//go:build !windows

// Normalización en POSIX (Encargo 7, I5): solo ToSlash. En Linux/macOS el FS
// SÍ distingue mayúsculas — plegarlas cambiaría la identidad de rutas
// realmente distintas — y no hay formas cortas 8.3.

package winpath

import (
	"strings"
)

func normalize(p string) string {
	// Siempre convertir backslash a forward slash, independientemente del SO:
	// filepath.ToSlash en POSIX solo reemplaza os.PathSeparator ('/'), dejando
	// los '\' intactos, lo que rompería rutas de Windows usadas como claves.
	return strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
}
