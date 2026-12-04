package paths

// TODO(M1.2, §12 paso 2): resolución real por OS con expansión de env
// (%USERPROFILE%, ~, $HOME, %LOCALAPPDATA%, $XDG_DATA_HOME — §2.0) y con las
// reglas de cada OS [A VERIFICAR en CI, §9.3]. Cada ruta del manifiesto declara
// os con fallback explícito; una ruta no resoluble NO es error (§2.0).
//
// Esta ruta también alimenta:
//   - hash.key (clave de hash local, §6.2 — 0600 en POSIX, ACL restrictiva en Windows)
//   - daemon.lock (lock a nivel de SO del daemon, §1.4 C2)
//   - manifests.d/*.yaml (overrides de manifiestos, ADR-0007)

// PathSet agrupa las rutas del sistema local de agentwatch (stub).
type PathSet struct {
	Datadir    string // <datadir> del usuario (§1.1)
	ConfigDir  string // ~/.config/agentwatch (config.toml, D8)
	HashKey    string // <datadir>/hash.key (§6.2) — nunca commitearse ni viajar
	DaemonLock string // <datadir>/daemon.lock (§1.4, C2)
}
