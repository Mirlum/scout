// Package config implementa la configuración del usuario (D8, §7): TOML en
// <configdir> (~/.config/agentwatch), con los umbrales y defaults del diseño.
//
// Reglas del diseño:
//   - defaults = los valores del diseño (§1.5/§2.1/§5/§7/§2.5); un archivo
//     de config AUSENTE significa "sin personalización" y usa esos defaults;
//   - un valor PRESENTE pero INVÁLIDO (durations no parseables, negativos,
//     claves desconocidas) es un ERROR CLARO: nunca defaults silenciosos
//     para valores críticos;
//   - privacy.allowlist_extra SOLO puede RESTRINGIR más, nunca ampliar
//     (§7; el enforcement vive en el wiring del paso 5, aquí se valida forma).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration es un time.Duration decodificable desde TOML como string
// ("90s", "15m", "24h") con error claro si no parsea (D8).
type Duration time.Duration

// UnmarshalText implementa encoding.TextUnmarshaler (BurntSushi/toml lo usa
// para strings).
func (d *Duration) UnmarshalText(b []byte) error {
	x, err := time.ParseDuration(strings.TrimSpace(string(b)))
	if err != nil {
		return fmt.Errorf("config: duration %q inválida: %w", string(b), err)
	}
	if x < 0 {
		return fmt.Errorf("config: duration %q negativa", string(b))
	}
	*d = Duration(x)
	return nil
}

// D devuelve el time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// DurationMs devuelve la duración en milisegundos (epoch-ms del diseño, O7).
func (d Duration) DurationMs() int64 { return time.Duration(d).Milliseconds() }

// FileNames son los nombres de archivo de config que se buscan en el
// configdir, en orden de precedencia: agentwatch.toml (primario) y
// config.toml (D8, §7: el nombre original del diseño se sigue aceptando).
var FileNames = []string{"agentwatch.toml", "config.toml"}

// Config es la configuración del usuario con los defaults del diseño.
type Config struct {
	// Thresholds del contrato de estados (§1.5/§7).
	Thresholds Thresholds `toml:"thresholds"`
	// Status (A3, paso 5): ventana de "agentes activos" en status.
	Status StatusConfig `toml:"status"`
	// Watcher: hot set y reconciliación lenta (§2.5, C3, D2, R11).
	Watcher WatcherConfig `toml:"watcher"`
	// Process: muestreo lento de procesos con gopsutil (D3, corroboración A2).
	Process ProcessConfig `toml:"process"`
	// Retención y compactación del buffer (§5, C5, §6.1).
	Retention RetentionConfig `toml:"retention"`
	// Aggregate: presupuesto del agregador (cap del estado de dedup H1).
	Aggregate AggregateConfig `toml:"aggregate"`
	// Resbudget: topes duros y márgenes del test de presupuesto (§9.4, R9) —
	// los consume el paso 6; aquí viven los defaults del propietario.
	Resbudget ResbudgetConfig `toml:"resbudget"`
	// Privacy (§7): allowlist_extra SOLO puede restringir (paso 5).
	Privacy PrivacyConfig `toml:"privacy"`
	// Paths (v1.6, punto 3): política de rutas para la SALIDA compartida
	// (export y el push futuro). NUNCA aplica a status local ni a
	// agent_locations (LOCAL-ONLY por diseño).
	Paths PathsConfig `toml:"paths"`
	// Log: sink de logging (§7).
	Log LogConfig `toml:"log"`
}

// PathsConfig (v1.6, punto 3): `path_policy` gobierna cómo viajan las rutas
// del proyecto en la SALIDA COMPARTIDA (export hoy, push futuro después):
//
//	hash     (default): como hoy — el export no lleva rutas ni nombres de
//	                 carpeta (project_hash, jamás rutas en claro, §6.2).
//	basename: solo el nombre de la carpeta del proyecto (y display_name).
//	clear:    ruta completa en el export (y display_name).
//
// ADVERTENCIA DE PRIVACIDAD con "clear": el volcado pasa a llevar nombres de
// usuario, clientes y repos en claro — cualquier archivo/destino al que se
// copie ese export los recibe tal cual. La política NUNCA afecta a la tabla
// local de `status` (el usuario del host ya ve su propio disco) ni a
// agent_locations (tabla LOCAL-ONLY, fuera de la tubería de sincronización:
// si la central la quisiera sería una decisión posterior con path_policy).
type PathsConfig struct {
	PathPolicy string `toml:"path_policy"`
}

// PathPolicies en orden canónico (v1.6).
var PathPolicies = []string{"hash", "basename", "clear"}

// Thresholds del contrato de estados.
type Thresholds struct {
	// ActiveAfter: actividad reciente de la fuente (§2.1: default 90 s).
	ActiveAfter Duration `toml:"active_after"`
	// StaleAfter: ventana de "turno reciente" (E1, §1.5/C1) y base de la
	// evaluación stale EN LECTURA del paso 5 (default 15 m).
	StaleAfter Duration `toml:"stale_after"`
	// WarningTokensWindow / CriticalTokensWindow: umbrales de presupuesto de
	// tokens por agente dentro de status.active_window (§1.5 WARNING/CRITICAL
	// por consumo). 0 = desactivado (el consumo no eleva el estado).
	WarningTokensWindow  int64 `toml:"warning_tokens_window"`
	CriticalTokensWindow int64 `toml:"critical_tokens_window"`
	// WarningCostWindow / CriticalCostWindow: ídem en USD (cost si la fuente
	// lo da; D4: opencode lo expone). 0 = desactivado.
	WarningCostWindow  float64 `toml:"warning_cost_window"`
	CriticalCostWindow float64 `toml:"critical_cost_window"`
}

// StatusConfig (A3/A4): presentación del paso 5; declarada aquí porque
// comparte ventana con los umbrales de presupuesto.
type StatusConfig struct {
	// ActiveWindow: ventana de "agentes activos" en status (A3, default 24 h).
	ActiveWindow Duration `toml:"active_window"`
	// ColdScanTimeout (A4, §13): tope del barrido del camino frío (status sin
	// buffer): objetivo < 30 s con hasta 1000 sesiones → default 25 s deja
	// margen de render.
	ColdScanTimeout Duration `toml:"cold_scan_timeout"`
	// Colors: colores por estado en la salida de status/doctor:
	// "auto" (default: colores SOLO en TTY, sin NO_COLOR ni TERM=dumb, y con
	// el modo VT de la consola activado en Windows), "on", "off". El flag
	// persistente --color del root (auto|always|never) lo pisa (color.go).
	Colors string `toml:"colors"`
	// ShowAll (X2): mostrar también las sesiones hijas fuera del anidamiento
	// y agentes fuera de la ventana activa (`--all` de la CLI lo pisa).
	ShowAll bool `toml:"show_all"`
}

// WatcherConfig: hot set y reconciliación (§2.5, D2).
type WatcherConfig struct {
	// HotWindow: un directorio está en el hot set si su fuente más reciente
	// tuvo actividad dentro de esta ventana (default 15 min, C3).
	HotWindow Duration `toml:"hot_window"`
	// ReconcileInterval: reconciliación lenta (default 60 s, R11: detección
	// diferida hasta este intervalo en dirs fríos).
	ReconcileInterval Duration `toml:"reconcile_interval"`
	// ReconcileEnabled: desactivable en config (D2: "puede desactivarse").
	ReconcileEnabled bool `toml:"reconcile_enabled"`
	// Debounce: ventana de coalescido de eventos del watcher (P4, default
	// 500 ms): los eventos que llegan dentro de la ventana se acumulan por
	// target y producen UN escaneo — una ráfaga del -wal de opencode no
	// dispara un escaneo completo por evento (presupuesto <2% CPU, §9.4).
	// 0 = sin debounce (un escaneo por evento).
	Debounce Duration `toml:"debounce"`
}

// ProcessConfig: corroboración de procesos (D3, A2).
type ProcessConfig struct {
	Interval Duration `toml:"interval"`
}

// RetentionConfig (§5 "Retención y compactación", C5, §6.1).
type RetentionConfig struct {
	// RawDays: el crudo de samples se retiene N días (default 7, C5). El
	// crudo se agrega a samples_rollup ANTES de borrarse.
	RawDays int `toml:"raw_days"`
	// RollupDays: retención larga del rollup horario (default 365, C5).
	RollupDays int `toml:"rollup_days"`
	// OutboxDays: sync_outbox se recorta a los últimos N días no enviados
	// (§5; en hito 1 no hay push, sent_at queda NULL).
	OutboxDays int `toml:"outbox_days"`
	// AgentIdleDays: filas de agents sin muestras por más de N días se podan
	// (§5: default 90).
	AgentIdleDays int `toml:"agent_idle_days"`
	// MaxRawRows: compactación también al superar N filas crudas
	// (§5: default 200k).
	MaxRawRows int `toml:"max_raw_rows"`
	// DiskCapMB: tope de disco total del buffer (§5: default 200 MB); al
	// superarlo la compactación es agresiva y doctor (paso 5) lo reporta.
	DiskCapMB int `toml:"disk_cap_mb"`
	// CompactInterval: frecuencia del pase de compactación/retención
	// (§5: "compactación nocturna"; default 24 h, comprobado por tick).
	CompactInterval Duration `toml:"compact_interval"`
}

// AggregateConfig: presupuesto del agregador.
type AggregateConfig struct {
	// DedupStateCap: cap de entradas de usage por fuente en el estado de
	// dedup H1 (ver doc de CapState en internal/aggregate: consolidación de
	// las más viejas — los totales acumulados viven en las samples).
	DedupStateCap int `toml:"dedup_state_cap"`
	// DedupStateTotalCap: cap GLOBAL de entradas de usage del estado de
	// dedup (todas las fuentes sumadas; escala Store, v1.5 §9.4). El cap
	// por fuente deja el total creciendo linealmente con el nº de fuentes
	// (1000 fuentes × 257 entradas ≈ decenas de MB): con el default el
	// estado queda acotado (~5 MB) por más que crezca el host — bajo
	// presión se consolidan primero las fuentes MENOS recientemente
	// activas (ver enforceTotalCap en internal/aggregate). 0 = sin cap
	// global (solo tests de una fuente: a escala el presupuesto RSS del
	// §9.4 no se sostiene).
	DedupStateTotalCap int `toml:"dedup_state_total_cap"`
}

// ResbudgetConfig: topes duros del test de presupuesto (§9.4, R9) — el paso 6
// los consume; declarados con los defaults del propietario.
type ResbudgetConfig struct {
	// RSSMaxMB es el cap RESIDENTE (§9.4/§1.1.5): el daemon vivo —one-shot,
	// reposo, tormenta y ciclos— NUNCA lo supera. Es el tope del diseño y no
	// se relaja.
	RSSMaxMB float64 `toml:"rss_max_mb"`
	// RSSOnceMaxMB es el cap PROPIO del arranque one-shot en FRÍO (§9.4/T4):
	// un proceso que escanea el árbol completo una sola vez y muere. Se fija
	// con el pico MEDIDO a escala completa del generador §9.4 + ~7 % de
	// margen para el ruido del GC/runner; es un tope SEPARADO del residente
	// (50 MB intacto) para que el arranque no diluya la red de seguridad del
	// daemon vivo.
	RSSOnceMaxMB    float64 `toml:"rss_once_max_mb"`
	CPUIdlePercent  float64 `toml:"cpu_idle_percent"`
	CPUStormPercent float64 `toml:"cpu_storm_percent"`
	RSSMargin       float64 `toml:"rss_margin"`
	// CPUMarginPoints: margen ADITIVO de CPU (§9.4: "CPU promedio ≤ base +
	// margen") en puntos porcentuales sobre la línea base del mismo runner;
	// solo aplica si la base es significativa (el chequeo relativo se salta
	// con base casi nula y cubre el cap absoluto, R9).
	CPUMarginPoints float64 `toml:"cpu_margin_points"`
}

// PrivacyConfig (§7): campos extra que SOLO pueden restringir la allowlist.
type PrivacyConfig struct {
	AllowlistExtra []string `toml:"allowlist_extra"`
}

// LogConfig (§7).
type LogConfig struct {
	Level  string `toml:"level"`
	Stderr bool   `toml:"stderr"`
}

// Defaults devuelve la configuración con los defaults del diseño
// (§1.5/§2.1/§2.5/§5/§7/§9.4).
func Defaults() Config {
	return Config{
		Thresholds: Thresholds{
			ActiveAfter: Duration(90 * time.Second),
			StaleAfter:  Duration(15 * time.Minute),
		},
		Status: StatusConfig{
			ActiveWindow:    Duration(24 * time.Hour),
			ColdScanTimeout: Duration(25 * time.Second),
			Colors:          "auto",
		},
		Watcher: WatcherConfig{
			HotWindow:         Duration(15 * time.Minute),
			ReconcileInterval: Duration(60 * time.Second),
			ReconcileEnabled:  true,
			Debounce:          Duration(500 * time.Millisecond),
		},
		Process: ProcessConfig{Interval: Duration(15 * time.Second)},
		Retention: RetentionConfig{
			RawDays:         7,
			RollupDays:      365,
			OutboxDays:      30,
			AgentIdleDays:   90,
			MaxRawRows:      200_000,
			DiskCapMB:       200,
			CompactInterval: Duration(24 * time.Hour),
		},
		Aggregate: AggregateConfig{DedupStateCap: 512, DedupStateTotalCap: 32768},
		Resbudget: ResbudgetConfig{
			RSSMaxMB:        50,
			RSSOnceMaxMB:    46,
			CPUIdlePercent:  1.0,
			CPUStormPercent: 2.0,
			RSSMargin:       1.25,
			CPUMarginPoints: 0.5,
		},
		Log:   LogConfig{Level: "info"},
		Paths: PathsConfig{PathPolicy: "hash"}, // v1.6: sin rutas en el export (como hoy)
	}
}

// FindFile busca el archivo de config en configdir con la precedencia de
// FileNames. Devuelve (ruta, encontrado). Sin config: (primaria, false) —
// los defaults del diseño aplican sin error.
func FindFile(configDir string) (string, bool) {
	for _, name := range FileNames {
		p := filepath.Join(configDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return filepath.Join(configDir, FileNames[0]), false
}

// Load carga y valida la config de path. Un archivo AUSENTE devuelve los
// defaults del diseño (sin error); un archivo PRESENTE con claves
// desconocidas o valores inválidos devuelve un ERROR CLARO (D8: nunca
// defaults silenciosos para valores críticos).
func Load(path string) (Config, error) {
	cfg := Defaults()
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil // sin personalización: defaults del diseño
		}
		return Config{}, fmt.Errorf("config: leyendo %s: %w", path, err)
	}
	md, err := toml.Decode(string(b), &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("config: %s inválida: %w", path, err)
	}
	// Estricto: claves no declaradas → error (config editable a mano; una
	// key mal escrita NO debe degradarse a default en silencio).
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		names := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			names = append(names, k.String())
		}
		return Config{}, fmt.Errorf("config: %s tiene claves desconocidas %v (¿typo? los defaults no se aplican en silencio, D8)", path, names)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("config: %s: %w", path, err)
	}
	// Normalización de paths.path_policy (v1.6): vacío = hash (default).
	cfg.Paths.PathPolicy = strings.ToLower(strings.TrimSpace(cfg.Paths.PathPolicy))
	if cfg.Paths.PathPolicy == "" {
		cfg.Paths.PathPolicy = "hash"
	}
	return cfg, nil
}

// Validate aplica las invariantes del diseño sobre los valores cargados.
func (c Config) Validate() error {
	for _, bad := range []struct {
		name string
		d    Duration
	}{
		{"thresholds.active_after", c.Thresholds.ActiveAfter},
		{"thresholds.stale_after", c.Thresholds.StaleAfter},
		{"status.active_window", c.Status.ActiveWindow},
		{"watcher.hot_window", c.Watcher.HotWindow},
		{"process.interval", c.Process.Interval},
		{"retention.compact_interval", c.Retention.CompactInterval},
	} {
		if bad.d.D() <= 0 {
			return fmt.Errorf("%s debe ser > 0 (D8: los valores críticos no se degradan a defaults en silencio)", bad.name)
		}
	}
	if c.Watcher.ReconcileEnabled && c.Watcher.ReconcileInterval.D() <= 0 {
		return fmt.Errorf("watcher.reconcile_interval debe ser > 0 si reconcile_enabled (D8)")
	}
	for _, bad := range []struct {
		name string
		v    int
	}{
		{"retention.raw_days", c.Retention.RawDays},
		{"retention.rollup_days", c.Retention.RollupDays},
		{"retention.outbox_days", c.Retention.OutboxDays},
		{"retention.agent_idle_days", c.Retention.AgentIdleDays},
		{"retention.max_raw_rows", c.Retention.MaxRawRows},
		{"retention.disk_cap_mb", c.Retention.DiskCapMB},
		{"aggregate.dedup_state_cap", c.Aggregate.DedupStateCap},
	} {
		if bad.v <= 0 {
			return fmt.Errorf("%s debe ser > 0 (D8)", bad.name)
		}
	}
	if c.Retention.RollupDays < c.Retention.RawDays {
		return fmt.Errorf("retention.rollup_days (%d) < raw_days (%d): el rollup debe sobrevivir MÁS que el crudo (C5, §5)", c.Retention.RollupDays, c.Retention.RawDays)
	}
	switch strings.ToLower(strings.TrimSpace(c.Status.Colors)) {
	case "", "auto", "on", "off":
	default:
		return fmt.Errorf("status.colors %q inválido: auto|on|off (paso 5: colores por estado sin color si pipe)", c.Status.Colors)
	}
	for _, bad := range []struct {
		name string
		v    float64
	}{
		{"resbudget.rss_max_mb", c.Resbudget.RSSMaxMB},
		{"resbudget.rss_once_max_mb", c.Resbudget.RSSOnceMaxMB},
		{"resbudget.cpu_idle_percent", c.Resbudget.CPUIdlePercent},
		{"resbudget.cpu_storm_percent", c.Resbudget.CPUStormPercent},
		{"resbudget.rss_margin", c.Resbudget.RSSMargin},
		{"resbudget.cpu_margin_points", c.Resbudget.CPUMarginPoints},
	} {
		if bad.v <= 0 {
			return fmt.Errorf("%s debe ser > 0 (D8)", bad.name)
		}
	}
	for _, extra := range c.Privacy.AllowlistExtra {
		if strings.TrimSpace(extra) == "" {
			return fmt.Errorf("privacy.allowlist_extra: campo vacío")
		}
	}
	// paths.path_policy (v1.6): hash (default) | basename | clear — SOLO
	// export/push futuro; nunca status local ni agent_locations.
	switch strings.ToLower(strings.TrimSpace(c.Paths.PathPolicy)) {
	case "", "hash", "basename", "clear":
	default:
		return fmt.Errorf("paths.path_policy %q inválido: hash|basename|clear (v1.6: la política rige el export/push, JAMÁS status local)", c.Paths.PathPolicy)
	}
	switch strings.ToLower(strings.TrimSpace(c.Log.Level)) {
	case "", "debug", "info", "warn", "warning", "error":
	default:
		return fmt.Errorf("log.level %q inválido: debug|info|warn|error", c.Log.Level)
	}
	return nil
}
