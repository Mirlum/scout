//go:build !windows

package parse

// fileID de la fuente (§5 cursors.inode): inodo del OS en POSIX — sobrevive a
// renombres del transcript (el cursor por archivo-inodo continúa aunque el
// harness renombre; H5/R13).
import (
	"os"
	"strconv"
	"syscall"
)

func jsonlFileID(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return strconv.FormatUint(uint64(sys.Ino), 10)
	}
	return ""
}
