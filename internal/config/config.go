package config

import "github.com/BurntSushi/toml"

// TODO(M1.4, §12 pasos 4-5 / D8 / §7): Config con defaults (active_threshold 90 s,
// reconciliación 60 s, muestreo de procesos 15 s, stale_after, status.active_window 24 h,
// watcher.hot_window 15 min, topes de recursos y retención §5, privacy.allowlist_extra
// que solo puede RESTRINGIR) + carga TOML + validación. Hasta entonces no hay config.

// Config es el stub de la configuración del usuario.
type Config struct{}

// tomlWiring mantiene la dependencia del diseño (§8.2, D8) fija en go.mod
// mientras llega la implementación; no es lógica de negocio.
var _ = toml.Unmarshal
