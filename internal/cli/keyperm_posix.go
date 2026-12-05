//go:build !windows

// Permiso del archivo hash.key en POSIX (§6.2): 0600 — lectura/escritura
// SOLO del usuario. Doctor lo verifica con os.Stat (chmod es efectivo en
// POSIX, a diferencia de NTFS).
package cli

import "os"

// keyPermsOK verifica el modo del archivo de clave (0600, §6.2).
// Devuelve (ok, detalle).
func keyPermsOK(path string) (bool, string) {
	st, err := os.Stat(path)
	if err != nil {
		return false, "sin stat: " + err.Error()
	}
	mode := st.Mode().Perm()
	if mode != 0o600 {
		return false, "modo " + mode.String() + ", want 0600 (solo-usuario, §6.2)"
	}
	return true, "0600 (solo-usuario, §6.2)"
}
