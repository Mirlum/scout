// The pipeline construction per harness (§3.1): embedded manifests +
// overrides in <configdir>/manifests.d (ADR-0007), path resolution per OS
// (§2.0), "installed" = the existence of DATA (D3), one redactor per manifest
// (§6.2), the parser strategy (the step 3 boundary: it is INSTANTIATED, not
// touched).
package daemon

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/redact"
)

// harnessPipeline is a harness ready to be scanned: manifest + strategy +
// redactor. An invalid manifest disables ONLY that harness (§3.1).
type harnessPipeline struct {
	man       *manifest.Manifest
	redactor  *redact.Redactor
	jsonl     *parse.JSONLScan
	sqlite    *parse.SQLiteScan
	brain     *parse.JSONLBrainScan
	rollout   *parse.JSONLRolloutScan
	roots     []string // resolved paths that exist on this OS (§2.0)
	installed bool     // D3: installed = the existence of DATA
}

// buildPipelines loads the manifests, resolves the paths and builds one
// pipeline per harness with data. The LOAD errors of a manifest go to the map
// (they disable only that harness, §3.1); the path errors are not an error:
// the harness stays not_installed (§2.0).
func buildPipelines(ps paths.PathSet, key *redact.Key, th parse.Thresholds) ([]*harnessPipeline, map[string]error, error) {
	embedded, errs, err := manifest.LoadEmbedded()
	if err != nil {
		return nil, errs, fmt.Errorf("daemon: embedded manifests: %w", err)
	}
	// Overrides (ADR-0007): a manifest in manifests.d REPLACES the embedded
	// one of the same harness. An ABSENT manifests.d is the normal case (no
	// overrides, no warning): only load it when the directory EXISTS. Checking
	// with os.Stat first avoids treating a missing optional dir as an error —
	// os.IsNotExist does not reliably catch the os.DirFS read error for a
	// missing directory on Windows (ERROR_PATH_NOT_FOUND != ENOENT there).
	if ps.ManifestsD != "" {
		if st, serr := os.Stat(ps.ManifestsD); serr == nil && st.IsDir() {
			if diskFS := os.DirFS(ps.ManifestsD); diskFS != nil {
				if over, oerrs, oerr := manifest.LoadAll(diskFS, "."); oerr == nil {
					for h, m := range over {
						embedded[h] = m
					}
					for f, e := range oerrs {
						errs[f] = e
					}
				} else {
					// The directory exists but could not be read: a real error.
					errs["manifests.d"] = oerr
				}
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

// buildPipeline instantiates the strategy of the manifest (§3.1). It returns
// nil (without an error) if the harness has no data on this OS
// (not_installed, §2.0).
func buildPipeline(m *manifest.Manifest, key *redact.Key, th parse.Thresholds) (*harnessPipeline, error) {
	// D3: "installed" = the existence of DATA. installed_check.primary of the
	// manifest (opencode) — or, without installed_check, the paths themselves.
	var dataDirs []string
	if m.InstalledCheck != nil {
		dataDirs = resolveAll(m.InstalledCheck.Primary)
		if len(dataDirs) == 0 {
			// secondary ONLY detects "installed without data" (D1): without
			// primary data the harness is not installed for this OS.
			return nil, nil
		}
	} else {
		dataDirs = resolveAll(m.Paths[runtime.GOOS])
		if len(dataDirs) == 0 {
			return nil, nil
		}
	}
	// The watchable roots: only the ones that EXIST as directories (§2.0).
	var roots []string
	for _, dir := range dataDirs {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			roots = append(roots, dir)
		}
	}
	if len(roots) == 0 {
		return nil, nil
	}

	// th: the thresholds come from the config (§7), already converted by the
	// caller.
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		return nil, fmt.Errorf("daemon: redactor of %s: %w", m.Harness, err)
	}
	hp := &harnessPipeline{man: m, redactor: redactor, roots: roots, installed: true}
	switch m.Strategy {
	case parse.StrategyJSONLLineSchema:
		scan, err := parse.NewJSONLScan(*m, th)
		if err != nil {
			return nil, fmt.Errorf("daemon: jsonl_line_schema strategy of %s: %w", m.Harness, err)
		}
		hp.jsonl = scan
	case parse.StrategySQLiteTableScan:
		scan, err := parse.NewSQLiteScan(*m, th)
		if err != nil {
			return nil, fmt.Errorf("daemon: sqlite_table_scan strategy of %s: %w", m.Harness, err)
		}
		hp.sqlite = scan
	case parse.StrategyJSONLBrain:
		scan, err := parse.NewJSONLBrainScan(*m, th)
		if err != nil {
			return nil, fmt.Errorf("daemon: jsonl_brain strategy of %s: %w", m.Harness, err)
		}
		hp.brain = scan
	case parse.StrategyJSONLRollout:
		scan, err := parse.NewJSONLRolloutScan(*m, th)
		if err != nil {
			return nil, fmt.Errorf("daemon: jsonl_rollout strategy of %s: %w", m.Harness, err)
		}
		hp.rollout = scan
	default:
		// json_dir_scan: COMPATIBILITY strategy (D2, legacy pre-1.2 of
		// opencode) — disabled without the session JSON dirs; it is not
		// instantiated.
		return nil, nil
	}
	return hp, nil
}

// resolveAll expands and filters: the paths that cannot be resolved are NOT
// an error (§2.0).
func resolveAll(list []string) []string {
	var out []string
	for _, p := range list {
		if resolved, err := paths.Expand(p); err == nil && strings.TrimSpace(resolved) != "" {
			out = append(out, resolved)
		}
	}
	return out
}
