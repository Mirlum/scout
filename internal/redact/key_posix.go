//go:build !windows

// Protection of hash.key on POSIX (§6.2): 0600 (owner user only).
// Creation with OpenFile 0600 plus a redundant chmod covers permissive umasks.
package redact

import "os"

func protectKeyFile(path string) error {
	return os.Chmod(path, 0o600)
}
