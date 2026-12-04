// Package watcher vigila DIRECTORIOS con fsnotify (nunca archivos individuales:
// D9) con hot set y límites de descriptores (§2.5: sin FSEvents; kqueue abre
// un descriptor por archivo en macOS → RLIMIT_NOFILE soft→hard al arrancar,
// hot set más agresivo si no se puede, R3), más reconciliación lenta como red
// de seguridad (D2, desactivable; R11: detección diferida hasta 60 s en dirs
// fríos y promoción inmediata al descubrir fuentes nuevas). Implementado en
// el paso 4 (§12, M1.4); corroboración de procesos con gopsutil (D3/A2) en
// prober.go. Verificación obligatoria en runner macOS con fixture de 1000
// sesiones (§9.3) — pendiente de CI mac (ver incertidumbres del paso 4).
package watcher
