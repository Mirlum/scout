//go:build !windows

// POSIX normalization (Assignment 7, I5): only ToSlash. On Linux/macOS the FS
// IS case-sensitive — folding case would change the identity of genuinely
// different paths — and there are no short 8.3 forms.

package winpath

import (
	"strings"
)

func normalize(p string) string {
	// Always convert backslash to forward slash, regardless of the OS:
	// filepath.ToSlash on POSIX only replaces os.PathSeparator ('/'), leaving
	// '\' intact, which would break Windows paths used as keys.
	return strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
}
