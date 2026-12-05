//go:build !windows

package watcher

// RLIMIT_NOFILE al arrancar (§2.5, C3/R3): en macOS el backend de fsnotify
// es kqueue y abre un descriptor POR ARCHIVO dentro de cada directorio
// vigilado — con el default de macOS (soft 256) y ~1000 sesiones el watcher
// fallaría por EMFILE. El daemon sube el soft limit hasta el hard limit; si
// no puede (o el hard limit no alcanza), hot set más agresivo + warning en
// doctor — NUNCA un fallo silencioso. Verificación obligatoria en el runner
// de macOS (§9.3): el valor real queda registrado por el caller.

import "syscall"

// raiseNOFILE sube el soft limit hasta el hard limit. Devuelve el estado
// para el log/doctor; en error el watcher degrada explícitamente.
func raiseNOFILE() NOFILEStatus {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		return NOFILEStatus{Err: err}
	}
	status := NOFILEStatus{Soft: rl.Cur, Hard: rl.Max}
	if rl.Cur < rl.Max {
		rl.Cur = rl.Max
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
			status.Err = err
			return status
		}
		// Re-leer para registrar el valor real logrado (algunos kernels
		// limitan más abajo del hard declarado).
		var after syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &after); err == nil {
			status.Soft, status.Hard = after.Cur, after.Max
		}
		status.Raised = true
	}
	return status
}

// NOFILENow LEE los límites SIN subirlos (doctor lo reporta, §2.5 — subir el
// límite es cosa del arranque del watcher, no de una lectura de la CLI).
func NOFILENow() NOFILEStatus {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		return NOFILEStatus{Err: err}
	}
	return NOFILEStatus{Soft: rl.Cur, Hard: rl.Max}
}
