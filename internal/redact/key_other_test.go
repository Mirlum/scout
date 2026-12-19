//go:build !windows

// Stub so the package compiles outside Windows: the only call to
// verificarDACLHashKey is guarded by runtime.GOOS (redact_test.go), so it
// never runs on POSIX — the functional verification there is 0600.
package redact

import "testing"

func verificarDACLHashKey(t *testing.T, _ string) {
	t.Helper()
	t.Fatal("verificarDACLHashKey only has a windows implementation")
}
