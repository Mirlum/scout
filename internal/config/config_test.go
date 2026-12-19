package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeCfg(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "scout.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDesignDefaults(t *testing.T) {
	c := Defaults()
	checks := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"thresholds.active_after", c.Thresholds.ActiveAfter.D(), 90 * time.Second},
		{"thresholds.stale_after", c.Thresholds.StaleAfter.D(), 15 * time.Minute},
		{"status.active_window", c.Status.ActiveWindow.D(), 24 * time.Hour},
		{"watcher.hot_window", c.Watcher.HotWindow.D(), 15 * time.Minute},
		{"watcher.reconcile_interval", c.Watcher.ReconcileInterval.D(), 60 * time.Second},
		{"process.interval", c.Process.Interval.D(), 15 * time.Second},
		{"retention.compact_interval", c.Retention.CompactInterval.D(), 24 * time.Hour},
	}
	for _, ch := range checks {
		if ch.got != ch.want {
			t.Errorf("%s = %v, want %v (design default)", ch.name, ch.got, ch.want)
		}
	}
	if !c.Watcher.ReconcileEnabled {
		t.Error("watcher.reconcile_enabled default must be true (D2)")
	}
	if c.Retention.RawDays != 7 || c.Retention.RollupDays != 365 {
		t.Errorf("default retention = %d/%d, want 7/365 (C5, §5)", c.Retention.RawDays, c.Retention.RollupDays)
	}
	if c.Retention.OutboxDays != 30 || c.Retention.AgentIdleDays != 90 || c.Retention.MaxRawRows != 200_000 || c.Retention.DiskCapMB != 200 {
		t.Errorf("remaining default retention incorrect: %+v (§5)", c.Retention)
	}
	if c.Aggregate.DedupStateCap != 512 {
		t.Errorf("aggregate.dedup_state_cap = %d, want 512", c.Aggregate.DedupStateCap)
	}
	if c.Aggregate.DedupStateTotalCap != 32768 {
		t.Errorf("aggregate.dedup_state_total_cap = %d, want 32768 (global cap §9.4)", c.Aggregate.DedupStateTotalCap)
	}
	if c.Resbudget.RSSMaxMB != 50 || c.Resbudget.CPUIdlePercent != 1 || c.Resbudget.CPUStormPercent != 2.0 || c.Resbudget.RSSMargin != 1.25 {
		t.Errorf("resbudget defaults = %+v, want 50/1/2/1.25 (§9.4)", c.Resbudget)
	}
	// T4: the cold one-shot cap is its OWN ceiling, set with the peak
	// measured at full scale (§9.4); the resident one (50) is untouched.
	if c.Resbudget.RSSOnceMaxMB != 46 {
		t.Errorf("resbudget.rss_once_max_mb = %v, want 46 (T4: measured one-shot peak + ~7 %%)", c.Resbudget.RSSOnceMaxMB)
	}
	if c.Paths.PathPolicy != "hash" {
		t.Errorf("paths.path_policy default = %q, want hash (v1.6: no paths in the export, as today)", c.Paths.PathPolicy)
	}
}

// TestThresholdsNewKeys (RF-0.10): the 4 [thresholds] keys parse with their
// ratified names and, absent or at 0, the budget is DISABLED (default 0).
func TestThresholdsNewKeys(t *testing.T) {
	p := writeCfg(t, `
[thresholds]
tokens_warn = 100
tokens_critical = 1000
cost_warn_usd = 1.5
cost_critical_usd = 15.0
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("new [thresholds] keys rejected: %v", err)
	}
	if c.Thresholds.TokensWarn != 100 {
		t.Errorf("tokens_warn = %d, want 100", c.Thresholds.TokensWarn)
	}
	if c.Thresholds.TokensCritical != 1000 {
		t.Errorf("tokens_critical = %d, want 1000", c.Thresholds.TokensCritical)
	}
	if c.Thresholds.CostWarnUSD != 1.5 {
		t.Errorf("cost_warn_usd = %v, want 1.5", c.Thresholds.CostWarnUSD)
	}
	if c.Thresholds.CostCriticalUSD != 15.0 {
		t.Errorf("cost_critical_usd = %v, want 15.0", c.Thresholds.CostCriticalUSD)
	}

	// Absent → default 0 (disabled).
	c2, err := Load(writeCfg(t, `[thresholds]
# no budget keys
`))
	if err != nil {
		t.Fatalf("file without budget keys: %v", err)
	}
	if c2.Thresholds.TokensWarn != 0 || c2.Thresholds.TokensCritical != 0 ||
		c2.Thresholds.CostWarnUSD != 0 || c2.Thresholds.CostCriticalUSD != 0 {
		t.Errorf("threshold default is not 0/disabled: %+v", c2.Thresholds)
	}
}

// TestPathPolicyValidation (v1.6, point 3): hash|basename|clear; any other
// value → clear error (D8). The policy governs ONLY the future export/push.
func TestPathPolicyValidation(t *testing.T) {
	for _, ok := range []string{"hash", "basename", "clear", "HASH", ""} {
		p := writeCfg(t, "[paths]\npath_policy = \""+ok+"\"\n")
		if _, err := Load(p); err != nil {
			t.Errorf("path_policy %q rejected: %v", ok, err)
		}
	}
	c, err := Load(writeCfg(t, "[paths]\npath_policy = \"CLEAR\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Paths.PathPolicy != "clear" {
		t.Errorf("path_policy not normalized: %q, want clear", c.Paths.PathPolicy)
	}
	if _, err := Load(writeCfg(t, "[paths]\npath_policy = \"full\"\n")); err == nil {
		t.Error("invalid path_policy accepted (D8: clear error)")
	}
}

func TestLoadMissingFileGivesDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "no-existe.toml"))
	if err != nil {
		t.Fatalf("missing file is not an error: %v", err)
	}
	if d := Defaults(); c.Thresholds != d.Thresholds || c.Watcher != d.Watcher || c.Retention != d.Retention ||
		c.Aggregate != d.Aggregate || c.Process != d.Process || c.Status != d.Status {
		t.Fatalf("missing file must give the design defaults: %+v", c)
	}
}

func TestLoadValid(t *testing.T) {
	p := writeCfg(t, `
[thresholds]
active_after = "2m"
stale_after = "30m"
[watcher]
hot_window = "5m"
[retention]
raw_days = 3
rollup_days = 30
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if c.Thresholds.ActiveAfter.D() != 2*time.Minute {
		t.Errorf("active_after = %v", c.Thresholds.ActiveAfter)
	}
	if c.Retention.RawDays != 3 || c.Retention.RollupDays != 30 {
		t.Errorf("retention = %d/%d", c.Retention.RawDays, c.Retention.RollupDays)
	}
	// The rest keeps the design defaults (not zeros).
	if c.Watcher.ReconcileInterval.D() != 60*time.Second {
		t.Errorf("reconcile_interval must keep the default: %v", c.Watcher.ReconcileInterval)
	}
	if c.Aggregate.DedupStateCap != 512 {
		t.Errorf("dedup_state_cap default lost: %d", c.Aggregate.DedupStateCap)
	}
	if c.Aggregate.DedupStateTotalCap != 32768 {
		t.Errorf("dedup_state_total_cap default lost: %d", c.Aggregate.DedupStateTotalCap)
	}
}

func TestLoadClearErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "unknown key",
			body: `[watcher]
hot_window = "5m"
hot_widnow = "6m" # typo
`,
			want: []string{"hot_widnow", "unknown keys"},
		},
		{
			name: "invalid duration",
			body: `[thresholds]
active_after = "no-es-duration"
`,
			want: []string{"active_after", "invalid"},
		},
		{
			name: "negative duration",
			body: `[thresholds]
stale_after = "-5m"
`,
			want: []string{"stale_after", "negative"},
		},
		{
			name: "critical value at zero",
			body: `[watcher]
hot_window = "0s"
`,
			want: []string{"hot_window", "> 0"},
		},
		{
			name: "rollup smaller than raw",
			body: `[retention]
rollup_days = 3
raw_days = 7
`,
			want: []string{"rollup_days", "C5"},
		},
		{
			name: "invalid log level",
			body: `[log]
level = "loud"
`,
			want: []string{"log.level"},
		},
		{
			name: "entire unknown section",
			body: `[watchr]
hot_window = "5m"
`,
			want: []string{"watchr"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeCfg(t, tc.body))
			if err == nil {
				t.Fatalf("invalid config accepted: %s", tc.body)
			}
			for _, frag := range tc.want {
				if !strings.Contains(err.Error(), frag) {
					t.Fatalf("error without %q: %v", frag, err)
				}
			}
		})
	}
}

func TestFindFilePrecedence(t *testing.T) {
	dir := t.TempDir()
	// No files → (primary, false).
	p, ok := FindFile(dir)
	if ok {
		t.Fatalf("FindFile found a nonexistent config: %s", p)
	}
	if !strings.HasSuffix(p, "scout.toml") {
		t.Fatalf("primary path = %s, want scout.toml", p)
	}
	// Only config.toml (D8) → found.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[log]\nlevel = \"warn\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, ok = FindFile(dir)
	if !ok || !strings.HasSuffix(p, "config.toml") {
		t.Fatalf("config.toml (D8) not found: %s ok=%v", p, ok)
	}
	// scout.toml has precedence.
	if err := os.WriteFile(filepath.Join(dir, "scout.toml"), []byte("[log]\nlevel = \"info\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, ok = FindFile(dir)
	if !ok || !strings.HasSuffix(p, "scout.toml") {
		t.Fatalf("precedence broken: %s ok=%v", p, ok)
	}
}

func TestReconcileDisableable(t *testing.T) {
	p := writeCfg(t, `
[watcher]
reconcile_enabled = false
`)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Watcher.ReconcileEnabled {
		t.Fatal("reconcile_enabled = false must be accepted (D2: disableable)")
	}
	// With reconcile disabled the interval can be meaningless.
	if c.Watcher.ReconcileInterval.D() != 60*time.Second {
		t.Fatalf("default interval lost: %v", c.Watcher.ReconcileInterval)
	}
}

// TestResbudgetRoundTrip (T4): rss_once_max_mb is LOADED from the TOML (not
// degraded to a default) and the resident one keeps its own; the one-shot
// default only applies when the key is missing. A non-positive value is a
// clear error (D8), like the rest of the caps.
func TestResbudgetRoundTrip(t *testing.T) {
	c, err := Load(writeCfg(t, "[resbudget]\nrss_once_max_mb = 55.5\n"))
	if err != nil {
		t.Fatalf("valid rss_once_max_mb rejected: %v", err)
	}
	if c.Resbudget.RSSOnceMaxMB != 55.5 {
		t.Errorf("rss_once_max_mb = %v, want 55.5 (TOML→struct round-trip)", c.Resbudget.RSSOnceMaxMB)
	}
	if c.Resbudget.RSSMaxMB != 50 {
		t.Errorf("rss_max_mb (resident) changed to %v when loading the one-shot, want 50 intact", c.Resbudget.RSSMaxMB)
	}
	if _, err := Load(writeCfg(t, "[resbudget]\nrss_once_max_mb = 0\n")); err == nil {
		t.Error("rss_once_max_mb = 0 accepted (D8: caps do not degrade silently)")
	}
}
