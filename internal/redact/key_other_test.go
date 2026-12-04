//go:build !windows

// Stub para que el paquete compile fuera de Windows: la única llamada a
// verificarDACLHashKey está guardada por runtime.GOOS (redact_test.go), así
// que en POSIX nunca se ejecuta — la verificación funcional allí es 0600.
package redact

import "testing"

func verificarDACLHashKey(t *testing.T, _ string) {
	t.Helper()
	t.Fatal("verificarDACLHashKey solo tiene implementación en windows")
}
