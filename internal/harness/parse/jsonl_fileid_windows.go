//go:build windows

package parse

// fileID of the source (§5 cursors.inode) on Windows: native NTFS file-id via
// GetFileInformationByHandle (golang.org/x/sys/windows). It identifies the file
// independently of its name (it survives transcript renames, H5/R13) and is
// what step 4 persists in cursors.inode. Best-effort: if the handle cannot
// be opened (permissions/AV/EDR, R2), return "" — the offset cursor remains
// valid within the same file, and reconciliation re-anchors by uuid name.
//
// The id comes from the SAME handle that is already open for reading the
// source: previously an EXTRA open+close was performed per source just to
// obtain the file-id, and under an event storm (50 events/s) those syscalls
// per source were the daemon's dominant cost (§9.4).
import (
	"encoding/binary"
	"encoding/hex"
	"os"

	"golang.org/x/sys/windows"
)

// fileIDOf returns the file-id of an ALREADY OPEN source (Windows: the
// handle's native NTFS file-id). Best-effort: "" if the query fails.
func fileIDOf(f *os.File, fi os.FileInfo) string {
	if f == nil {
		return ""
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return ""
	}
	return fileIDFromInfo(&info)
}

// statAndFileID returns the SIZE and file-id of an ALREADY OPEN source
// with a SINGLE syscall (GetFileInformationByHandle): the size (needed for
// the cursor fast path) and the NTFS file-id come from the same answer.
//
// BEFORE: f.Stat() (GetFileInformationByHandle) + fileIDOf (ANOTHER
// GetFileInformationByHandle) — two syscalls per source. Under an event
// storm (50 events/s) the second one was pure overhead on the hot path
// (§9.4 budget).
func statAndFileID(f *os.File) (int64, string, error) {
	if f == nil {
		return 0, "", os.ErrInvalid
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return 0, "", err
	}
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	return size, fileIDFromInfo(&info), nil
}

// fileIDFromInfo encodes the NTFS file-id from the handle's info: the FULL
// TRIPLE (volume, high index, low index) as 12-byte hex (P7: no collisions
// from reducing the XOR to 8 bytes — two distinct triples can share the XOR
// of their parts). cursors.inode is a new field from step 4: there are no
// prior data to migrate, so the representation change is safe.
func fileIDFromInfo(info *windows.ByHandleFileInformation) string {
	var b [12]byte
	binary.LittleEndian.PutUint32(b[0:4], info.VolumeSerialNumber)
	binary.LittleEndian.PutUint32(b[4:8], info.FileIndexHigh)
	binary.LittleEndian.PutUint32(b[8:12], info.FileIndexLow)
	return hex.EncodeToString(b[:])
}

// jsonlFileID returns the file-id of a path (best-effort: "" if it cannot be
// opened).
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
