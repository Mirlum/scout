//go:build !windows

// Protección de hash.key en POSIX (§6.2): 0600 (solo el usuario dueño).
// La creación con OpenFile 0600 + chmod redundante cubre umasks laxas.
package redact

import "os"

func protectKeyFile(path string) error {
	return os.Chmod(path, 0o600)
}
