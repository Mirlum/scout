//go:build windows

package parse

// fileID de la fuente (§5 cursors.inode) en Windows: file-id NTFS nativo vía
// GetFileInformationByHandle (golang.org/x/sys/windows). Identifica el archivo
// independientemente del nombre (sobrevive a renombres del transcript, H5/R13)
// y es lo que el paso 4 persiste en cursors.inode. Best-effort: si el handle
// no se puede abrir (permisos/AV/EDR, R2), "" — el cursor por offset sigue
// siendo válido dentro del mismo archivo y la reconciliación re-ancla por
// nombre-uuid.
import (
	"os"
	"encoding/binary"

	"golang.org/x/sys/windows"
)

func jsonlFileID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return ""
	}
	// File-id NTFS = (volumen, índice alto, índice bajo): identifica el
	// archivo dentro del volumen con independencia del nombre.
	var b [12]byte
	binary.LittleEndian.PutUint32(b[0:4], info.VolumeSerialNumber)
	binary.LittleEndian.PutUint32(b[4:8], info.FileIndexHigh)
	binary.LittleEndian.PutUint32(b[8:12], info.FileIndexLow)
	return uint64Hex(binary.LittleEndian.Uint64(b[0:8]) ^ binary.LittleEndian.Uint64(b[4:12]))
}

func uint64Hex(v uint64) string {
	const digits = "0123456789abcdef"
	if v == 0 {
		return "0"
	}
	var buf [16]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v&0xf]
		v >>= 4
	}
	return string(buf[i:])
}
