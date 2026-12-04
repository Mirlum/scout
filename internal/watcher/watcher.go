package watcher

import "github.com/fsnotify/fsnotify"

// TODO(M1.4, §12 paso 4): watcher por DIRECTORIOS (D9) + hot set (§2.5: solo
// proyectos con actividad reciente dentro de watcher.hot_window, default 15
// min; reconciliación promueve/demueve) + reconciliación lenta (default 60 s,
// desactivable). En macOS el backend es kqueue (FSEvents descartado: requiere
// cgo) y abre un descriptor por archivo: al arrancar subir RLIMIT_NOFILE
// soft→hard y, si no alcanza, hot set más agresivo + warning en doctor —
// NUNCA EMFILE silencioso (R3, verificación obligatoria en runner macOS §9.3).

// Watcher es el stub del vigilante del FS por directorios.
type Watcher struct{}

// fsnotifyWiring mantiene la dependencia del diseño (§8.2, D2) fija en go.mod
// mientras llega la implementación; no es lógica de negocio.
var _ = fsnotify.NewWatcher
