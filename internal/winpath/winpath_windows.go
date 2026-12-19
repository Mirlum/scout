//go:build windows

// Windows path normalization (Assignment 7, I5): ToSlash + expansion of
// short 8.3 forms (GetLongPathNameW, READ-ONLY) + case folding
// (the Windows FS is case-insensitive; two cases are THE SAME path).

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

// longPath expands 8.3 components (`RUNNER~1`, `PROGRA~1`) to the actual
// long name from the FS (with its canonical case). It requires the path to
// exist; on failure (nonexistent path, no ~, error) it returns false and the
// input remains unchanged — the key is still stable (case folding applies
// in normalize too).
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
