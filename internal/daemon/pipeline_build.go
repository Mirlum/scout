// Construcción del pipeline por harness (§3.1): manifiestos embebidos +
// overrides en <configdir>/manifests.d (ADR-0007), resolución de rutas por
// OS (§2.0), "instalado" = existencia de DATOS (D3), redactor por manifiesto
// (§6.2), estrategia del parser (frontera del paso 3: se INSTANCIA, no se
// toca).
package daemon

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/duvango/mirlum/internal/harness/manifest"
	"github.com/duvango/mirlum/internal/harness/parse"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/redact"
)

// harnessPipeline es un harness listo para escanear: manifiesto + estrategia
// + redactor. Un manifiesto inválido deshabilita SOLO ese harness (§3.1).
type harnessPipeline struct {
	man       *manifest.Manifest
	redactor  *redact.Redactor
	jsonl     *parse.JSONLScan
	sqlite    *parse.SQLiteScan
	roots     []string // rutas resueltas y existentes para este OS (§2.0)
	installed bool     // D3: instalado = existencia de DATOS
}

// buildPipelines carga manifiestos, resuelve rutas y construye un pipeline
// por harness con datos. Los errores de CARGA de un manifiesto van al mapa
// (deshabilitan solo ese harness, §3.1); los errores de rutas no son error:
// el harness queda not_installed (§2.0).
func buildPipelines(ps paths.PathSet, key *redact.Key, th parse.Thresholds) ([]*harnessPipeline, map[string]error, error) {
	embedded, errs, err := manifest.LoadEmbedded()
	if err != nil {
		return nil, errs, fmt.Errorf("daemon: manifiestos embebidos: %w", err)
	}
	// Overrides (ADR-0007): un manifiesto en manifests.d REEMPLAZA al
	// embebido del mismo harness.
	if ps.ManifestsD != "" {
		if diskFS := os.DirFS(ps.ManifestsD); diskFS != nil {
			if over, oerrs, oerr := manifest.LoadAll(diskFS, "."); oerr == nil {
				for h, m := range over {
					embedded[h] = m
				}
				for f, e := range oerrs {
					errs[f] = e
				}
			} else if !os.IsNotExist(oerr) {
				errs["manifests.d"] = oerr
			}
		}
	}

	var out []*harnessPipeline
	for _, m := range embedded {
		hp, err := buildPipeline(m, key, th)
		if err != nil {
			errs[m.Harness] = err
			continue
		}
		if hp != nil {
			out = append(out, hp)
		}
	}
	return out, errs, nil
}

// buildPipeline instancia la estrategia del manifiesto (§3.1). Devuelve nil
// (sin error) si el harness no tiene datos en este OS (not_installed, §2.0).
func buildPipeline(m *manifest.Manifest, key *redact.Key, th parse.Thresholds) (*harnessPipeline, error) {
	// D3: "instalado" = existencia de DATOS. installed_check.primary del
	// manifiesto (opencode) — o, sin installed_check, las propias paths.
	var dataDirs []string
	if m.InstalledCheck != nil {
		dataDirs = resolveAll(m.InstalledCheck.Primary)
		if len(dataDirs) == 0 {
			// secondary SOLO detecta "instalado sin datos" (D1): sin datos
			// primarios el harness no está instalado para este OS.
			return nil, nil
		}
	} else {
		dataDirs = resolveAll(m.Paths[runtime.GOOS])
		if len(dataDirs) == 0 {
			return nil, nil
		}
	}
	// roots vigilables: solo los que EXISTEN como directorios (§2.0).
	var roots []string
	for _, dir := range dataDirs {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			roots = append(roots, dir)
		}
	}
	if len(roots) == 0 {
		return nil, nil
	}

	// th: los umbrales llegan de config (§7), ya convertidos por el caller.
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		return nil, fmt.Errorf("daemon: redactor de %s: %w", m.Harness, err)
	}
	hp := &harnessPipeline{man: m, redactor: redactor, roots: roots, installed: true}
	switch m.Strategy {
	case parse.StrategyJSONLLineSchema:
		scan, err := parse.NewJSONLScan(*m, th)
		if err != nil {
			return nil, fmt.Errorf("daemon: estrategia jsonl_line_schema de %s: %w", m.Harness, err)
		}
		hp.jsonl = scan
	case parse.StrategySQLiteTableScan:
		scan, err := parse.NewSQLiteScan(*m, th)
		if err != nil {
			return nil, fmt.Errorf("daemon: estrategia sqlite_table_scan de %s: %w", m.Harness, err)
		}
		hp.sqlite = scan
	default:
		// json_dir_scan: estrategia de COMPATIBILIDAD (D2, legacy pre-1.2 de
		// opencode) — desactivada sin dirs JSON de sesiones; no se instancia.
		return nil, nil
	}
	return hp, nil
}

// resolveAll expande y filtra: las rutas no resolubles NO son error (§2.0).
func resolveAll(list []string) []string {
	var out []string
	for _, p := range list {
		if resolved, err := paths.Expand(p); err == nil && strings.TrimSpace(resolved) != "" {
			out = append(out, resolved)
		}
	}
	return out
}
