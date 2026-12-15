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
	p := filepath.Join(t.TempDir(), "mirlum.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultsDelDiseño(t *testing.T) {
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
			t.Errorf("%s = %v, want %v (default del diseño)", ch.name, ch.got, ch.want)
		}
	}
	if !c.Watcher.ReconcileEnabled {
		t.Error("watcher.reconcile_enabled default debe ser true (D2)")
	}
	if c.Retention.RawDays != 7 || c.Retention.RollupDays != 365 {
		t.Errorf("retención default = %d/%d, want 7/365 (C5, §5)", c.Retention.RawDays, c.Retention.RollupDays)
	}
	if c.Retention.OutboxDays != 30 || c.Retention.AgentIdleDays != 90 || c.Retention.MaxRawRows != 200_000 || c.Retention.DiskCapMB != 200 {
		t.Errorf("retención default restante incorrecta: %+v (§5)", c.Retention)
	}
	if c.Aggregate.DedupStateCap != 512 {
		t.Errorf("aggregate.dedup_state_cap = %d, want 512", c.Aggregate.DedupStateCap)
	}
	if c.Aggregate.DedupStateTotalCap != 32768 {
		t.Errorf("aggregate.dedup_state_total_cap = %d, want 32768 (cap global §9.4)", c.Aggregate.DedupStateTotalCap)
	}
	if c.Resbudget.RSSMaxMB != 50 || c.Resbudget.CPUIdlePercent != 1 || c.Resbudget.CPUStormPercent != 2 || c.Resbudget.RSSMargin != 1.25 {
		t.Errorf("resbudget defaults = %+v, want 50/1/2/1.25 (§9.4)", c.Resbudget)
	}
	// T4: el cap del one-shot en frío es un tope PROPIO, fijado con el pico
	// medido a escala completa (§9.4); el residente (50) no se toca.
	if c.Resbudget.RSSOnceMaxMB != 46 {
		t.Errorf("resbudget.rss_once_max_mb = %v, want 46 (T4: pico one-shot medido + ~7 %%)", c.Resbudget.RSSOnceMaxMB)
	}
	if c.Paths.PathPolicy != "hash" {
		t.Errorf("paths.path_policy default = %q, want hash (v1.6: sin rutas en el export, como hoy)", c.Paths.PathPolicy)
	}
}

// TestThresholdsClavesNuevas (RF-0.10): las 4 claves de [thresholds] parsean
// con sus nombres ratificados y, ausentes o en 0, el presupuesto queda
// DESACTIVADO (default 0).
func TestThresholdsClavesNuevas(t *testing.T) {
	p := writeCfg(t, `
[thresholds]
tokens_warn = 100
tokens_critical = 1000
cost_warn_usd = 1.5
cost_critical_usd = 15.0
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("claves nuevas de [thresholds] rechazadas: %v", err)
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

	// Ausentes → default 0 (desactivado).
	c2, err := Load(writeCfg(t, `[thresholds]
# sin claves de presupuesto
`))
	if err != nil {
		t.Fatalf("archivo sin claves de presupuesto: %v", err)
	}
	if c2.Thresholds.TokensWarn != 0 || c2.Thresholds.TokensCritical != 0 ||
		c2.Thresholds.CostWarnUSD != 0 || c2.Thresholds.CostCriticalUSD != 0 {
		t.Errorf("default de umbrales no es 0/desactivado: %+v", c2.Thresholds)
	}
}

// TestPathPolicyValidación (v1.6, punto 3): hash|basename|clear; cualquier
// otro valor → error claro (D8). La política rige SOLO export/push futuro.
func TestPathPolicyValidación(t *testing.T) {
	for _, ok := range []string{"hash", "basename", "clear", "HASH", ""} {
		p := writeCfg(t, "[paths]\npath_policy = \""+ok+"\"\n")
		if _, err := Load(p); err != nil {
			t.Errorf("path_policy %q rechazado: %v", ok, err)
		}
	}
	c, err := Load(writeCfg(t, "[paths]\npath_policy = \"CLEAR\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Paths.PathPolicy != "clear" {
		t.Errorf("path_policy no normalizado: %q, want clear", c.Paths.PathPolicy)
	}
	if _, err := Load(writeCfg(t, "[paths]\npath_policy = \"full\"\n")); err == nil {
		t.Error("path_policy inválido aceptado (D8: error claro)")
	}
}

func TestLoadArchivoAusenteDaDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "no-existe.toml"))
	if err != nil {
		t.Fatalf("archivo ausente no es error: %v", err)
	}
	if d := Defaults(); c.Thresholds != d.Thresholds || c.Watcher != d.Watcher || c.Retention != d.Retention ||
		c.Aggregate != d.Aggregate || c.Process != d.Process || c.Status != d.Status {
		t.Fatalf("archivo ausente debe dar los defaults del diseño: %+v", c)
	}
}

func TestLoadValida(t *testing.T) {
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
		t.Fatalf("config válida rechazada: %v", err)
	}
	if c.Thresholds.ActiveAfter.D() != 2*time.Minute {
		t.Errorf("active_after = %v", c.Thresholds.ActiveAfter)
	}
	if c.Retention.RawDays != 3 || c.Retention.RollupDays != 30 {
		t.Errorf("retención = %d/%d", c.Retention.RawDays, c.Retention.RollupDays)
	}
	// El resto conserva los defaults del diseño (no ceros).
	if c.Watcher.ReconcileInterval.D() != 60*time.Second {
		t.Errorf("reconcile_interval debe conservar el default: %v", c.Watcher.ReconcileInterval)
	}
	if c.Aggregate.DedupStateCap != 512 {
		t.Errorf("dedup_state_cap default perdido: %d", c.Aggregate.DedupStateCap)
	}
	if c.Aggregate.DedupStateTotalCap != 32768 {
		t.Errorf("dedup_state_total_cap default perdido: %d", c.Aggregate.DedupStateTotalCap)
	}
}

func TestLoadErroresClaros(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "clave desconocida",
			body: `[watcher]
hot_window = "5m"
hot_widnow = "6m" # typo
`,
			want: []string{"hot_widnow", "desconocidas"},
		},
		{
			name: "duration inválida",
			body: `[thresholds]
active_after = "no-es-duration"
`,
			want: []string{"active_after", "inválida"},
		},
		{
			name: "duration negativa",
			body: `[thresholds]
stale_after = "-5m"
`,
			want: []string{"stale_after", "negativa"},
		},
		{
			name: "valor crítico en cero",
			body: `[watcher]
hot_window = "0s"
`,
			want: []string{"hot_window", "> 0"},
		},
		{
			name: "rollup menor que raw",
			body: `[retention]
rollup_days = 3
raw_days = 7
`,
			want: []string{"rollup_days", "C5"},
		},
		{
			name: "log level inválido",
			body: `[log]
level = "loud"
`,
			want: []string{"log.level"},
		},
		{
			name: "sección entera desconocida",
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
				t.Fatalf("config inválida aceptada: %s", tc.body)
			}
			for _, frag := range tc.want {
				if !strings.Contains(err.Error(), frag) {
					t.Fatalf("error sin %q: %v", frag, err)
				}
			}
		})
	}
}

func TestFindFilePrecedencia(t *testing.T) {
	dir := t.TempDir()
	// Sin archivos → (primaria, false).
	p, ok := FindFile(dir)
	if ok {
		t.Fatalf("FindFile encontró config inexistente: %s", p)
	}
	if !strings.HasSuffix(p, "mirlum.toml") {
		t.Fatalf("ruta primaria = %s, want mirlum.toml", p)
	}
	// Solo config.toml (D8) → encontrado.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[log]\nlevel = \"warn\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, ok = FindFile(dir)
	if !ok || !strings.HasSuffix(p, "config.toml") {
		t.Fatalf("config.toml (D8) no encontrado: %s ok=%v", p, ok)
	}
	// mirlum.toml tiene precedencia.
	if err := os.WriteFile(filepath.Join(dir, "mirlum.toml"), []byte("[log]\nlevel = \"info\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, ok = FindFile(dir)
	if !ok || !strings.HasSuffix(p, "mirlum.toml") {
		t.Fatalf("precedencia rota: %s ok=%v", p, ok)
	}
}

func TestReconcileDesactivable(t *testing.T) {
	p := writeCfg(t, `
[watcher]
reconcile_enabled = false
`)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Watcher.ReconcileEnabled {
		t.Fatal("reconcile_enabled = false debe aceptarse (D2: desactivable)")
	}
	// Con reconcile desactivado el intervalo puede quedar sin sentido.
	if c.Watcher.ReconcileInterval.D() != 60*time.Second {
		t.Fatalf("interval default perdido: %v", c.Watcher.ReconcileInterval)
	}
}

// TestResbudgetRoundTrip (T4): rss_once_max_mb se CARGA del TOML (no se
// degrada a default) y el residente conserva el suyo; el default del
// one-shot solo aplica si la clave falta. Un valor no positivo es error
// claro (D8), como el resto de caps.
func TestResbudgetRoundTrip(t *testing.T) {
	c, err := Load(writeCfg(t, "[resbudget]\nrss_once_max_mb = 55.5\n"))
	if err != nil {
		t.Fatalf("rss_once_max_mb válido rechazado: %v", err)
	}
	if c.Resbudget.RSSOnceMaxMB != 55.5 {
		t.Errorf("rss_once_max_mb = %v, want 55.5 (round-trip TOML→struct)", c.Resbudget.RSSOnceMaxMB)
	}
	if c.Resbudget.RSSMaxMB != 50 {
		t.Errorf("rss_max_mb (residente) cambió a %v al cargar el one-shot, want 50 intacto", c.Resbudget.RSSMaxMB)
	}
	if _, err := Load(writeCfg(t, "[resbudget]\nrss_once_max_mb = 0\n")); err == nil {
		t.Error("rss_once_max_mb = 0 aceptado (D8: los caps no se degradan en silencio)")
	}
}
