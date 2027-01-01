package manifest

// Consolidated manifest (§3.1, v1.5) and its strict loading and validation.
//
// Validation on load (§3.1): "Strict validation on load; an invalid manifest
// disables only that harness". It includes:
//   - exec != null → rejected (§3.2: executable layer outside milestone 1);
//   - HARD deny load rule (v1.5, C3/m): ANY manifest that references
//     credential/account/session_share/kv/auth.json/service.json in allow,
//     hash, tables, json_keys or paths is rejected — secrets never reach the
//     parser through configuration;
//   - C4 (opencode only): the frozen v1 tables session/message/part are
//     PROHIBITED as declared tables (ses_ ids also exist in v2: combining them
//     creates duplicates, O3);
//   - states/cost_source/confidence outside the design vocabulary → error.

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed manifests/*.yaml
var embedded embed.FS

// Embedded exposes the manifests embedded in the binary (§3.1).
func Embedded() fs.FS { return embedded }

// StrategyJSONLLineSchema / StrategySQLiteTableScan / StrategyJSONDirScan: the
// three built-in strategies (§3.1). The value lives here so manifest does not
// depend on parse (the arrow is parse → manifest).
const (
	StrategyJSONLLineSchema = "jsonl_line_schema"
	StrategySQLiteTableScan = "sqlite_table_scan"
	StrategyJSONDirScan     = "json_dir_scan"
	// StrategyJSONLBrain reads Antigravity's "brain" layout (§3.3): one
	// session per `brain/<uuid>/` directory, with a JSONL transcript at a
	// fixed relative path. Plain-JSONL sibling of jsonl_line_schema, but the
	// session id comes from the DIRECTORY (not a uuid-named file) and the
	// tokens/model/timestamp fields are top-level (no message.usage).
	StrategyJSONLBrain = "jsonl_brain"
	// StrategyJSONLRollout reads OpenAI Codex CLI's local store (§3.3): one
	// JSONL "rollout" per thread under `sessions/YYYY/MM/DD/rollout-*.jsonl`
	// (record envelope {timestamp, type, payload}), plus optional LOCAL-ONLY
	// state_5.sqlite metadata (title/cwd/model fallbacks).
	StrategyJSONLRollout = "jsonl_rollout"
)

// States per harness (v1.5, E1/D5): the manifest declares which state
// derivation to use. Empty = generic contract §1.5.
const StatesOpenCodeE1 = "opencode_e1"

// CostSource / Confidence declared by the manifest (v1.5, D4): opencode
// exposes direct values → confidence: measured and cost = session column
// (0.0 is VALID DATA, not "no data").
const (
	CostSourceNone          = "none"
	CostSourceSessionColumn = "session_column"
	ConfidenceMeasured      = "measured"
	ConfidenceEstimated     = "estimated"
)

// InstalledCheck (v1.5, D3): "installed" = presence of DATA, not PATH or a
// binary. secondary only detects "installed without data".
type InstalledCheck struct {
	Primary   []string `yaml:"primary"`
	Secondary []string `yaml:"secondary"`
}

// Manifest is the consolidated manifest (§3.1, format v1.1 + v1.5).
type Manifest struct {
	Harness string `yaml:"harness"` // claude-code | opencode | hermes
	// Versions is OPTIONAL (v1.5, C1). The real criterion is the HASH of the
	// observed schema against fixtures (schema_observations); DDL is not a
	// contract.
	Versions []string `yaml:"versions"`
	// InstalledCheck is v1.5, D3: installed = presence of DATA.
	InstalledCheck *InstalledCheck `yaml:"installed_check,omitempty"`
	// Paths are root directories per OS (linux|darwin|windows). The watcher
	// watches DIRECTORIES (D9).
	Paths map[string][]string `yaml:"paths"`
	// ExtraPaths are additional sources from the SAME harness (v1.3, H2:
	// claude-code <session-uuid>/subagents/agent-<agentId>.jsonl). The
	// directory watcher already covers them.
	ExtraPaths []string `yaml:"extra_paths,omitempty"`
	// Strategy is jsonl_line_schema | sqlite_table_scan | json_dir_scan
	// (§3.1).
	Strategy string `yaml:"strategy"`
	// Params contains the strategy parameters.
	Params map[string]any `yaml:"params,omitempty"`
	// Allow is the allowlist: everything else is discarded during redaction
	// (§6.2).
	Allow []string `yaml:"allow"`
	// Hash lists fields that redaction converts to a hash with the local key
	// (§6.2).
	Hash []string `yaml:"hash"`
	// Deny is v1.5, C3: documentary hard deny; the LOAD RULE is in Validate.
	Deny []string `yaml:"deny,omitempty"`
	// States is v1.5, E1: state derivation per harness (opencode_e1).
	States string `yaml:"states,omitempty"`
	// CostSource is v1.5, D4: none | session_column.
	CostSource string `yaml:"cost_source,omitempty"`
	// Confidence is v1.5, D4: measured | estimated (opencode exposes direct
	// values).
	Confidence string `yaml:"confidence,omitempty"`
	// Capabilities are later: pause, switch_model (§4).
	Capabilities []string `yaml:"capabilities"`
	// Exec is null in milestone 1; != null → rejected on load (§3.2).
	Exec *string `yaml:"exec"`
}

// DenyNames (v1.5, C3/m): SECRET tables/files with a hard deny. The load rule
// rejects any manifest that references them in allow, hash, tables, json_keys
// or paths. This is the EXACT list revealed by the real host analysis (O5):
// credential.value, account.*_token, session_share.secret, kv (14 MB JSON),
// auth.json and service.json (with password).
func DenyNames() []string {
	return []string{"credential", "account", "session_share", "kv", "auth.json", "service.json"}
}

// FrozenTables (v1.5, C4): opencode's frozen v1 tables — PROHIBITED as
// declared tables (ses_ ids are duplicated in v2, O3). The rejection applies
// ONLY to opencode: hermes uses its own native `session` table (§2.3,
// [TO VERIFY]).
func FrozenTables() []string { return []string{"session", "message", "part"} }

// Parse decodes and validates a YAML manifest (strict validation §3.1).
// A parsing or rejection error does NOT abort the process: the caller disables
// only that harness.
func Parse(data []byte) (*Manifest, error) {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true) // strict: undeclared fields → error (§3.1)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: invalid YAML: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// LoadAll loads and validates every *.yaml file in dir from an FS (embedded
// files or manifests.d overrides, ADR-0007). It returns a map by harness; an
// invalid manifest does NOT contaminate the others (§3.1: disables only that
// harness), but the error is reported in the error map.
func LoadAll(fsys fs.FS, dir string) (map[string]*Manifest, map[string]error, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, nil, fmt.Errorf("manifest: reading manifest FS: %w", err)
	}
	out := map[string]*Manifest{}
	errs := map[string]error{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			errs[e.Name()] = err
			continue
		}
		m, err := Parse(data)
		if err != nil {
			errs[e.Name()] = err
			continue
		}
		out[m.Harness] = m
	}
	return out, errs, nil
}

// LoadEmbedded loads the manifests embedded in the binary (§3.1).
func LoadEmbedded() (map[string]*Manifest, map[string]error, error) {
	return LoadAll(embedded, "manifests")
}

// Validate applies the load rules (§3.1 + v1.5 C3/m, C4).
func (m *Manifest) Validate() error {
	if strings.TrimSpace(m.Harness) == "" {
		return fmt.Errorf("manifest: empty harness")
	}
	switch m.Strategy {
	case StrategyJSONLLineSchema, StrategySQLiteTableScan, StrategyJSONDirScan, StrategyJSONLBrain, StrategyJSONLRollout:
	default:
		return fmt.Errorf("manifest %s: strategy %q outside the vocabulary (§3.1)", m.Harness, m.Strategy)
	}
	if m.Exec != nil {
		return fmt.Errorf("manifest %s: exec != null — the executable layer is OUTSIDE milestone 1 (§3.2)", m.Harness)
	}
	if len(m.Paths) == 0 {
		return fmt.Errorf("manifest %s: paths missing (the watcher watches DIRECTORIES, D9)", m.Harness)
	}
	if len(m.Allow) == 0 {
		return fmt.Errorf("manifest %s: empty allow (§6.2: the extractor only emits allow fields)", m.Harness)
	}
	if m.States != "" && m.States != StatesOpenCodeE1 {
		return fmt.Errorf("manifest %s: unknown states %q (v1.5: only %q)", m.Harness, m.States, StatesOpenCodeE1)
	}
	switch m.CostSource {
	case "", CostSourceNone, CostSourceSessionColumn:
	default:
		return fmt.Errorf("manifest %s: unknown cost_source %q (§3.3)", m.Harness, m.CostSource)
	}
	switch m.Confidence {
	case "", ConfidenceMeasured, ConfidenceEstimated:
	default:
		return fmt.Errorf("manifest %s: unknown confidence %q (§1.5)", m.Harness, m.Confidence)
	}

	// HARD LOAD RULE (v1.5, C3/m): hard deny. Any reference to secret
	// tables/files in allow, hash, tables, json_keys or paths rejects the
	// COMPLETE manifest on load. Substring matching is deliberate (e.g.
	// "credential.value" or "account_state" also count).
	for _, field := range append(append([]string{}, m.Allow...), m.Hash...) {
		if err := denyHit(m.Harness, "allow/hash", field); err != nil {
			return err
		}
	}
	for os, list := range m.Paths {
		for _, p := range list {
			if err := denyHit(m.Harness, "paths["+os+"]", p); err != nil {
				return err
			}
		}
	}
	if err := m.denyInParams(); err != nil {
		return err
	}
	// The parser destination also passes the hard deny: params.db and
	// read_only_uri cannot point to service.json/auth.json/etc. (C3).
	for _, key := range []string{"db", "read_only_uri"} {
		if v, ok := m.Params[key].(string); ok {
			if err := denyHit(m.Harness, "params."+key, v); err != nil {
				return err
			}
		}
	}

	// C4: frozen v1 tables are PROHIBITED (opencode only; hermes has its own
	// native session table).
	if m.Harness == "opencode" {
		for _, name := range paramTableNames(m.Params) {
			for _, frozen := range FrozenTables() {
				if name == frozen {
					return fmt.Errorf("manifest opencode: frozen table %q declared — C4: read ONLY v2 (session_v2/session_message/session_part); ses_ ids are duplicated in v1 (O3)", name)
				}
			}
		}
	}
	return nil
}

// denyInParams traverses params looking for declared tables and
// json_keys/json_extract keys, and passes them through the hard deny
// (C3/m: "in allow, hash, tables or json_keys"). It also covers candidate
// columns (a column named credential would be the same gap).
func (m *Manifest) denyInParams() error {
	var walk func(ctx string, v any) error
	walk = func(ctx string, v any) error {
		switch t := v.(type) {
		case map[string]any:
			for k, sub := range t {
				// A table/column/JSON key name declared under one of the
				// sensitive contexts passes through the hard deny.
				if ctx == "tables" || ctx == "columns" || ctx == "json_keys" || ctx == "json_extract" {
					if err := denyHit(m.Harness, ctx, k); err != nil {
						return err
					}
				}
				next := ctx
				if k == "tables" || k == "columns" || k == "json_keys" || k == "json_extract" {
					next = k
				}
				if err := walk(next, sub); err != nil {
					return err
				}
			}
		case []any:
			for _, e := range t {
				if err := walk(ctx, e); err != nil {
					return err
				}
			}
		case string:
			// Values declared in sensitive contexts (JSON paths for
			// json_keys/json_extract, column names in lists): a path such as
			// "$.credential.value" is the same gap as its key.
			if ctx == "tables" || ctx == "columns" || ctx == "json_keys" || ctx == "json_extract" {
				if err := denyHit(m.Harness, ctx, t); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk("", m.Params)
}

// paramTableNames extracts the declared table names under params.tables
// (name → spec map), tolerating non-JSON shapes (hermes uses lists).
func paramTableNames(params map[string]any) []string {
	t, ok := params["tables"]
	if !ok {
		return nil
	}
	m, ok := t.(map[string]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func denyHit(harness, where, s string) error {
	for _, d := range DenyNames() {
		if strings.Contains(s, d) {
			return fmt.Errorf("manifest %s: HARD deny LOAD RULE (C3): %q in %s references %q — secrets (credential.value, account.*_token, session_share.secret, kv, auth.json, service.json) are NEVER declared (§3.1 m)", harness, s, where, d)
		}
	}
	return nil
}
