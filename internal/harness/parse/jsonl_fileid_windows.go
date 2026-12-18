//go:build windows

package parse

// fileID de la fuente (§5 cursors.inode) en Windows: file-id NTFS nativo vía
// GetFileInformationByHandle (golang.org/x/sys/windows). Identifica el archivo
// independientemente del nombre (sobrevive a renombres del transcript, H5/R13)
// y es lo que el paso 4 persiste en cursors.inode. Best-effort: si el handle
// no se puede abrir (permisos/AV/EDR, R2), "" — el cursor por offset sigue
// siendo válido dentro del mismo archivo y la reconciliación re-ancla por
// nombre-uuid.
//
// El id sale del MISMO handle que ya está abierto para leer la fuente: antes
// se hacía un open+close EXTRA por fuente solo para el file-id, y bajo una
// tormenta de eventos (50 eventos/s) esas syscalls por fuente eran el coste
// dominante del daemon (§9.4).
import (
	"encoding/binary"
	"encoding/hex"
	"os"

	"golang.org/x/sys/windows"
)

// fileIDOf devuelve el file-id de una fuente YA ABIERTA (Windows: file-id
// NTFS nativo del handle). Best-effort: "" si la consulta falla.
func fileIDOf(f *os.File, fi os.FileInfo) string {
	if f == nil {
		return ""
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return ""
	}
	// File-id NTFS = (volumen, índice alto, índice bajo): identifica el
	// archivo dentro del volumen con independencia del nombre. Se codifica
	// el TRIPLE completo en hex de 12 bytes (P7: sin colisiones del XOR a 8
	// bytes — dos triples distintos pueden compartir el XOR de sus partes).
	// cursors.inode es campo nuevo del paso 4: no hay datos previos que
	// migrar, el cambio de representación es seguro.
	var b [12]byte
	binary.LittleEndian.PutUint32(b[0:4], info.VolumeSerialNumber)
	binary.LittleEndian.PutUint32(b[4:8], info.FileIndexHigh)
	binary.LittleEndian.PutUint32(b[8:12], info.FileIndexLow)
	return hex.EncodeToString(b[:])
}

// jsonlFileID devuelve el file-id de una ruta (best-effort: "" si no se puede
// abrir).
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
