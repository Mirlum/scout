//go:build !windows

package parse

// fileID de la fuente (§5 cursors.inode): inodo del OS en POSIX — sobrevive a
// renombres del transcript (el cursor por archivo-inodo continúa aunque el
// harness renombre; H5/R13).
//
// El id sale del fstat del MISMO handle que ya está abierto para leer la
// fuente: antes se hacía un os.Stat EXTRA por fuente solo para el inodo, y
// bajo una tormenta de eventos (50 eventos/s) esas syscalls por fuente eran
// el coste dominante del daemon (§9.4).
import (
	"os"
	"strconv"
	"syscall"
)

// fileIDOf devuelve el file-id de una fuente YA ABIERTA (POSIX: el inodo del
// fstat). best-effort: "" si el SO no expone el inodo.
func fileIDOf(f *os.File, fi os.FileInfo) string {
	if fi == nil {
		return ""
	}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		return strconv.FormatUint(uint64(sys.Ino), 10)
	}
	return ""
}

// jsonlFileID devuelve el file-id de una ruta (best-effort: "" si no se puede
// abrir o el SO no expone el inodo).
func jsonlFileID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	return fileIDOf(f, fi)
}
