// Package paths resolves paths by OS: the user's datadir
// (%LOCALAPPDATA%\scout on Windows, ~/.local/share/scout on Linux
// while respecting XDG_DATA_HOME, ~/Library/Application Support/scout on macOS
// — §1.1 [TO VERIFY]), configdir (~/.config/scout, D8), and the derived
// paths: buffer.db (§5), hash.key (§6.2), daemon.lock (C2), and
// manifests.d (ADR-0007). No side effects on import: directory creation
// is explicit through Ensure().
package paths
