//go:build !windows

// hash.key file permissions on POSIX (§6.2): 0600 — read/write
// for the USER ONLY. Doctor checks it with os.Stat (chmod is effective on
// POSIX, unlike NTFS).
package cli

import "os"

// keyPermsOK checks the key file's mode (0600, §6.2).
// Returns (ok, detail).
func keyPermsOK(path string) (bool, string) {
	st, err := os.Stat(path)
	if err != nil {
		return false, "no stat: " + err.Error()
	}
	mode := st.Mode().Perm()
	if mode != 0o600 {
		return false, "mode " + mode.String() + ", want 0600 (user-only, §6.2)"
	}
	return true, "0600 (user-only, §6.2)"
}
