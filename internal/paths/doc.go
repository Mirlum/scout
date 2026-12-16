// Package paths resuelve rutas por OS: datadir del usuario
// (%LOCALAPPDATA%\scout en Windows, ~/.local/share/scout en Linux
// respetando XDG_DATA_HOME, ~/Library/Application Support/scout en macOS
// — §1.1 [A VERIFICAR]), configdir (~/.config/scout, D8) y las rutas
// derivadas: buffer.db (§5), hash.key (§6.2), daemon.lock (C2) y
// manifests.d (ADR-0007). Sin efectos colaterales al importar: la creación de
// directorios es explícita vía Ensure().
package paths
