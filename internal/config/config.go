// Package config implements the user configuration (D8, §7): TOML in
// <configdir> (~/.config/scout), with the thresholds and defaults of the
// design.
//
// Rules of the design:
//   - defaults = the values of the design (§1.5/§2.1/§5/§7/§2.5); a MISSING
//     config file means "no customization" and uses those defaults;
//   - a PRESENT but INVALID value (unparseable durations, negatives, unknown
//     keys) is a CLEAR ERROR: never silent defaults for critical values;
//   - privacy.allowlist_extra can only RESTRICT more, never widen
//     (§7; the enforcement lives in the wiring of step 5, here the shape is
//     validated).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration is a time.Duration decodable from TOML as a string
// ("90s", "15m", "24h") with a clear error when it does not parse (D8).
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler (BurntSushi/toml uses it
// for strings).
func (d *Duration) UnmarshalText(b []byte) error {
	x, err := time.ParseDuration(strings.TrimSpace(string(b)))
	if err != nil {
		return fmt.Errorf("config: invalid duration %q: %w", string(b), err)
	}
	if x < 0 {
		return fmt.Errorf("config: negative duration %q", string(b))
	}
	*d = Duration(x)
	return nil
}

// MarshalText encodes a Duration as a Go duration string ("90s", "15m") so a
// config written by SaveFile round-trips through Load.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// D returns the time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// DurationMs returns the duration in milliseconds (the design epoch-ms, O7).
func (d Duration) DurationMs() int64 { return time.Duration(d).Milliseconds() }

// FileNames are the config file names that are looked up in the configdir,
// in order of precedence: scout.toml (primary) and config.toml (D8, §7: the
// original name of the design is still accepted).
var FileNames = []string{"scout.toml", "config.toml"}

// Config is the user configuration with the defaults of the design.
type Config struct {
	// Thresholds of the state contract (§1.5/§7).
	Thresholds Thresholds `toml:"thresholds"`
	// Status (A3, step 5): the "active agents" window in status.
	Status StatusConfig `toml:"status"`
	// Watcher: hot set and slow reconciliation (§2.5, C3, D2, R11).
	Watcher WatcherConfig `toml:"watcher"`
	// Process: slow process sampling with gopsutil (D3, corroboration A2).
	Process ProcessConfig `toml:"process"`
	// Retention and compaction of the buffer (§5, C5, §6.1).
	Retention RetentionConfig `toml:"retention"`
	// Aggregate: the budget of the aggregator (the cap of the dedup state H1).
	Aggregate AggregateConfig `toml:"aggregate"`
	// Resbudget: the hard caps and margins of the budget test (§9.4, R9) —
	// the step 6 consumes them; the owner defaults live here.
	Resbudget ResbudgetConfig `toml:"resbudget"`
	// Privacy (§7): allowlist_extra can only restrict (step 5).
	Privacy PrivacyConfig `toml:"privacy"`
	// Paths (v1.6, point 3): the path policy for the SHARED output (the
	// export today, the future push). It NEVER applies to the local status
	// nor to agent_locations (LOCAL-ONLY by design).
	Paths PathsConfig `toml:"paths"`
	// Log: the logging sink (§7).
	Log LogConfig `toml:"log"`
	// Central: central-task allowlist (phase 3). Empty by default: no remote
	// task type is enabled until the operator opts in explicitly.
	Central CentralConfig `toml:"central"`
	// Managed: written by Scout when applying config.patch (revision and
	// last applied task_id committed atomically with the config). Do not edit
	// by hand.
	Managed ManagedState `toml:"managed"`
}

// PathsConfig (v1.6, point 3): `path_policy` governs how the project paths
// travel in the SHARED output (the export today, the future push later):
//
//	hash     (default): as today — the export carries no paths nor folder
//	                 names (project_hash, never paths in clear, §6.2).
//	basename: only the folder name of the project (and display_name).
//	clear:    the full path in the export (and display_name).
//
// PRIVACY WARNING with "clear": the dump starts carrying user, client and
// repo names in clear — any file/destination the export is copied to
// receives them as they are. The policy NEVER affects the local `status`
// table (the user of the host already sees their own disk) nor
// agent_locations (a LOCAL-ONLY table, outside the sync pipeline: if the
// central wanted it, that would be a later decision with path_policy).
type PathsConfig struct {
	PathPolicy string `toml:"path_policy"`
}

// PathPolicies in canonical order (v1.6).
var PathPolicies = []string{"hash", "basename", "clear"}

// Thresholds of the state contract.
type Thresholds struct {
	// ActiveAfter: recent activity of the source (§2.1: default 90 s).
	ActiveAfter Duration `toml:"active_after"`
	// StaleAfter: the "recent turn" window (E1, §1.5/C1) and the base of the
	// stale evaluation on READ of step 5 (default 15 m).
	StaleAfter Duration `toml:"stale_after"`
	// TokensWarn / TokensCritical: the token budget thresholds per agent
	// inside status.active_window (§1.5 WARNING/CRITICAL by consumption).
	// 0 = disabled (the consumption does not raise the state).
	TokensWarn     int64 `toml:"tokens_warn"`
	TokensCritical int64 `toml:"tokens_critical"`
	// CostWarnUSD / CostCriticalUSD: the same in USD (the cost if the source
	// provides it; D4: opencode exposes it). 0 = disabled.
	CostWarnUSD     float64 `toml:"cost_warn_usd"`
	CostCriticalUSD float64 `toml:"cost_critical_usd"`
}

// StatusConfig (A3/A4): the presentation of step 5; declared here because
// it shares the window with the budget thresholds.
type StatusConfig struct {
	// ActiveWindow: the "active agents" window in status (A3, default 24 h).
	ActiveWindow Duration `toml:"active_window"`
	// ColdScanTimeout (A4, §13): the cap of the cold path scan (status
	// without a buffer): the target is < 30 s with up to 1000 sessions → the
	// default 25 s leaves room for the rendering.
	ColdScanTimeout Duration `toml:"cold_scan_timeout"`
	// Colors: the colors per state in the status/doctor output:
	// "auto" (default: colors ONLY in a TTY, without NO_COLOR nor TERM=dumb,
	// and with the VT mode of the console enabled on Windows), "on", "off".
	// The persistent --color flag of the root (auto|always|never) overrides
	// it (color.go).
	Colors string `toml:"colors"`
	// ShowAll (X2): show the child sessions outside the nesting and the
	// agents outside the active window too (`--all` of the CLI overrides it).
	ShowAll bool `toml:"show_all"`
}

// WatcherConfig: hot set and reconciliation (§2.5, D2).
type WatcherConfig struct {
	// HotWindow: a directory is in the hot set if its most recent source
	// had activity within this window (default 15 min, C3).
	HotWindow Duration `toml:"hot_window"`
	// ReconcileInterval: the slow reconciliation (default 60 s, R11: deferred
	// detection up to this interval in the cold dirs).
	ReconcileInterval Duration `toml:"reconcile_interval"`
	// ReconcileEnabled: it can be disabled in the config (D2: "it can be
	// disabled").
	ReconcileEnabled bool `toml:"reconcile_enabled"`
	// Debounce: the QUIET WINDOW of the watcher events (P4, default
	// 500 ms): the events are accumulated per target and produce ONE scan
	// when the activity PAUSES (500 ms without events) — a burst of the
	// opencode -wal does not trigger a full scan per event (<2% CPU
	// budget, §9.4). Under a sustained storm the same source is read ONCE
	// per burst instead of once per report: on Windows, opening a file
	// that was just written costs ~8 ms (the antivirus scan of the fresh
	// write: measured on windows/amd64), so the repeated re-reads were
	// the dominant CPU item of the storm.
	// 0 = no debounce (one scan per event).
	Debounce Duration `toml:"debounce"`
}

// ProcessConfig: the process corroboration (D3, A2).
type ProcessConfig struct {
	Interval Duration `toml:"interval"`
}

// RetentionConfig (§5 "Retention and compaction", C5, §6.1).
type RetentionConfig struct {
	// RawDays: the raw samples are kept N days (default 7, C5). The
	// RawDays: the raw samples are kept N days (default 7, C5). The
	// raw data is aggregated into samples_rollup BEFORE being deleted.
	RawDays int `toml:"raw_days"`
	// RollupDays: long retention of the hourly rollup (default 365, C5).
	RollupDays int `toml:"rollup_days"`
	// OutboxDays: sync_outbox is trimmed to the last N unsent days
	// (§5; in milestone 1 there is no push, sent_at stays NULL).
	OutboxDays int `toml:"outbox_days"`
	// AgentIdleDays: agent rows without samples for more than N days are pruned
	// (§5: default 90).
	AgentIdleDays int `toml:"agent_idle_days"`
	// MaxRawRows: compaction also when the raw row count is exceeded
	// (§5: default 200k).
	MaxRawRows int `toml:"max_raw_rows"`
	// DiskCapMB: the total disk cap of the buffer (§5: default 200 MB); when
	// it is exceeded the compaction is aggressive and doctor (step 5) reports
	// it.
	DiskCapMB int `toml:"disk_cap_mb"`
	// CompactInterval: the frequency of the compaction/retention pass
	// (§5: "nightly compaction"; default 24 h, checked by tick).
	CompactInterval Duration `toml:"compact_interval"`
}

// AggregateConfig: the budget of the aggregator.
type AggregateConfig struct {
	// DedupStateCap: the cap of usage entries per source in the dedup state
	// H1 (see the doc of CapState in internal/aggregate: the oldest ones are
	// consolidated — the accumulated totals live in the samples).
	DedupStateCap int `toml:"dedup_state_cap"`
	// DedupStateTotalCap: the GLOBAL cap of usage entries of the dedup state
	// (all the sources added up; Store scale, v1.5 §9.4). The per-source cap
	// leaves the total growing linearly with the number of sources
	// (1000 sources × 257 entries ≈ tens of MB): with the default the state
	// stays bounded (~5 MB) however much the host grows — under pressure the
	// sources that are LEAST recently active are consolidated first (see
	// enforceTotalCap in internal/aggregate). 0 = no global cap (only the
	// single-source tests: at scale the RSS budget of §9.4 does not hold).
	DedupStateTotalCap int `toml:"dedup_state_total_cap"`
}

// ResbudgetConfig: the hard caps of the budget test (§9.4, R9) — the step 6
// consumes them; declared with the owner defaults.
type ResbudgetConfig struct {
	// RSSMaxMB is the RESIDENT cap (§9.4/§1.1.5): the live daemon —one-shot,
	// idle, storm and cycles— NEVER exceeds it. It is the cap of the design
	// and it is not relaxed.
	RSSMaxMB float64 `toml:"rss_max_mb"`
	// RSSOnceMaxMB is the OWN cap of the cold one-shot start (§9.4/T4): a
	// process that scans the whole tree once and dies. It is set with the
	// peak MEASURED at the full scale of the §9.4 generator + ~7 % of margin
	// for the GC/runner noise; it is a SEPARATE cap from the resident one
	// (50 MB untouched) so that the start does not dilute the safety net of
	// the live daemon.
	RSSOnceMaxMB    float64 `toml:"rss_once_max_mb"`
	CPUIdlePercent  float64 `toml:"cpu_idle_percent"`
	CPUStormPercent float64 `toml:"cpu_storm_percent"`
	RSSMargin       float64 `toml:"rss_margin"`
	// CPUMarginPoints: the ADDITIVE CPU margin (§9.4: "average CPU ≤ base +
	// margin") in percentage points over the baseline of the same runner; it
	// only applies when the base is significant (the relative check is
	// skipped with a nearly null base and the absolute cap covers it, R9).
	CPUMarginPoints float64 `toml:"cpu_margin_points"`
}

// PrivacyConfig (§7): the extra fields that can ONLY restrict the allowlist.
type PrivacyConfig struct {
	AllowlistExtra []string `toml:"allowlist_extra"`
}

// LogConfig (§7).
type LogConfig struct {
	Level  string `toml:"level"`
	Stderr bool   `toml:"stderr"`
}

// Defaults returns the configuration with the defaults of the design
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
			Debounce:          Duration(500 * time.Millisecond), // 500 ms: the quiet window of the event path (P4)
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
			CPUStormPercent: 3.0,
			RSSMargin:       1.25,
			CPUMarginPoints: 0.5,
		},
		Log:   LogConfig{Level: "info"},
		Paths: PathsConfig{PathPolicy: "hash"}, // v1.6: no paths in the export (as today)
	}
}

// FindFile looks up the config file in configDir with the precedence of
// FileNames. It returns (path, found). Without a config: (primary, false) —
// the defaults of the design apply without error.
func FindFile(configDir string) (string, bool) {
	for _, name := range FileNames {
		p := filepath.Join(configDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return filepath.Join(configDir, FileNames[0]), false
}

// Load loads and validates the config of path. A MISSING file returns the
// defaults of the design (without error); a PRESENT file with unknown keys
// or invalid values returns a CLEAR ERROR (D8: never silent defaults for
// critical values).
func Load(path string) (Config, error) {
	cfg := Defaults()
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil // no customization: the defaults of the design
		}
		return Config{}, fmt.Errorf("config: reading %s: %w", path, err)
	}
	md, err := toml.Decode(string(b), &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("config: invalid %s: %w", path, err)
	}
	// Strict: undeclared keys → error (the config is edited by hand; a
	// misspelled key MUST NOT silently degrade to the default).
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		names := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			names = append(names, k.String())
		}
		return Config{}, fmt.Errorf("config: %s has unknown keys %v (typo? defaults are not applied silently, D8)", path, names)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("config: %s: %w", path, err)
	}
	// Normalization of paths.path_policy (v1.6): empty = hash (default).
	cfg.Paths.PathPolicy = strings.ToLower(strings.TrimSpace(cfg.Paths.PathPolicy))
	if cfg.Paths.PathPolicy == "" {
		cfg.Paths.PathPolicy = "hash"
	}
	return cfg, nil
}

// Validate applies the invariants of the design to the loaded values.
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
			return fmt.Errorf("%s must be > 0 (D8: critical values do not silently degrade to defaults)", bad.name)
		}
	}
	if c.Watcher.ReconcileEnabled && c.Watcher.ReconcileInterval.D() <= 0 {
		return fmt.Errorf("watcher.reconcile_interval must be > 0 when reconcile_enabled (D8)")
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
			return fmt.Errorf("%s must be > 0 (D8)", bad.name)
		}
	}
	if c.Retention.RollupDays < c.Retention.RawDays {
		return fmt.Errorf("retention.rollup_days (%d) < raw_days (%d): the rollup must outlive the raw data (C5, §5)", c.Retention.RollupDays, c.Retention.RawDays)
	}
	switch strings.ToLower(strings.TrimSpace(c.Status.Colors)) {
	case "", "auto", "on", "off":
	default:
		return fmt.Errorf("status.colors %q invalid: auto|on|off (step 5: per-state colors, no color when piped)", c.Status.Colors)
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
			return fmt.Errorf("%s must be > 0 (D8)", bad.name)
		}
	}
	for _, extra := range c.Privacy.AllowlistExtra {
		if strings.TrimSpace(extra) == "" {
			return fmt.Errorf("privacy.allowlist_extra: empty field")
		}
	}
	// paths.path_policy (v1.6): hash (default) | basename | clear — it only
	// governs the export/the future push; never the local status nor
	// agent_locations.
	switch strings.ToLower(strings.TrimSpace(c.Paths.PathPolicy)) {
	case "", "hash", "basename", "clear":
	default:
		return fmt.Errorf("paths.path_policy %q invalid: hash|basename|clear (v1.6: the policy governs export/push, NEVER local status)", c.Paths.PathPolicy)
	}
	switch strings.ToLower(strings.TrimSpace(c.Log.Level)) {
	case "", "debug", "info", "warn", "warning", "error":
	default:
		return fmt.Errorf("log.level %q invalid: debug|info|warn|error", c.Log.Level)
	}
	if err := validateTaskAllowlist(c.Central.Tasks); err != nil {
		return err
	}
	return nil
}
