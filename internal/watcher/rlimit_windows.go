//go:build windows

package watcher

// Windows no tiene RLIMIT_NOFILE: RDCW (ReadDirectoryChangesW) no abre un
// descriptor por archivo dentro del directorio vigilado (es recursivo
// nativo, §2.0), así que el límite de descriptores de kqueue (R3) no aplica.
// El estado N_A lo reporta doctor como "no aplica en esta plataforma".
func raiseNOFILE() NOFILEStatus {
	return NOFILEStatus{N_A: true}
}

// NOFILENow LEE (o en Windows: reporta N/A) los límites — doctor §2.5.
func NOFILENow() NOFILEStatus {
	return NOFILEStatus{N_A: true}
}
