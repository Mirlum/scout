//go:build windows

package parse

// fileID de la fuente (§5 cursors.inode) en Windows: [A VERIFICAR] el file-id
// nativo (GetFileInformationByHandle vía x/sys/windows) llega con el wiring
// del watcher (paso 4). Mientras tanto "" — el cursor por offset sigue siendo
// válido dentro del mismo archivo y el paso 4 lo re-ancla por nombre-uuid.
func jsonlFileID(path string) string { return "" }
