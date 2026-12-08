//go:build !windows

// Normalización en POSIX (Encargo 7, I5): solo ToSlash. En Linux/macOS el FS
// SÍ distingue mayúsculas — plegarlas cambiaría la identidad de rutas
// realmente distintas — y no hay formas cortas 8.3.

package winpath

import (
	"path/filepath"
	"strings"
)

func normalize(p string) string {
	return filepath.ToSlash(strings.TrimSpace(p))
}
