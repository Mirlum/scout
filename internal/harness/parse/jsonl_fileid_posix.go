//go:build !windows

package parse

// fileID of the source (§5 cursors.inode): the OS inode on POSIX — it survives
// transcript renames (the cursor keyed by file inode continues even if the
// harness renames the file; H5/R13).
//
// The id comes from the fstat of the SAME handle that is already open for
// reading the source: previously an EXTRA os.Stat was performed per source
// just to obtain the inode, and under an event storm (50 events/s) those
// syscalls per source were the daemon's dominant cost (§9.4).
import (
	"os"
	"strconv"
	"syscall"
)

// fileIDOf returns the file-id of an ALREADY OPEN source (POSIX: the inode
// from fstat). Best-effort: "" if the OS does not expose the inode.
func fileIDOf(f *os.File, fi os.FileInfo) string {
	if fi == nil {
		return ""
	}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		return strconv.FormatUint(uint64(sys.Ino), 10)
	}
	return ""
}

// jsonlFileID returns the file-id of a path (best-effort: "" if it cannot be
// opened or the OS does not expose the inode).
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

// statAndFileID returns the SIZE and file-id of an ALREADY OPEN source
// (POSIX: fstat provides the size and inode from the SAME handle — one
// syscall for both pieces of data; the §9.4 budget path opens the source
// once and does not repeat the query).
func statAndFileID(f *os.File) (int64, string, error) {
	if f == nil {
		return 0, "", os.ErrInvalid
	}
	fi, err := f.Stat()
	if err != nil {
		return 0, "", err
	}
	return fi.Size(), fileIDOf(f, fi), nil
}
