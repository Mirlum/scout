package manifest

// Manifiesto consolidado (§3.1, v1.5) y su carga/validación estricta.
//
// Validación al cargar (§3.1): "Validación estricta al cargar; un manifiesto
// inválido deshabilita solo ese harness". Incluye:
//   - exec != null → rechazado (§3.2: capa ejecutable fuera del hito 1);
//   - REGLA DE CARGA deny dura (v1.5, C3/m): se rechaza CUALQUIER manifiesto
//     que referencie credential/account/session_share/kv/auth.json/service.json
//     en allow, hash, tables, json_keys o paths — los secretos jamás entran al
//     parser ni por configuración;
//   - C4 (solo opencode): las tablas v1 congeladas session/message/part están
//     PROHIBIDAS como tablas declaradas (los ids ses_ existen también en v2:
//     unir = duplicados, O3);
//   - estados/cost_source/confidence fuera del vocabulario del diseño → error.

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

// Embedded expone los manifiestos embebidos del binario (§3.1).
func Embedded() fs.FS { return embedded }

// StrategyJSONLLineSchema / StrategySQLiteTableScan / StrategyJSONDirScan: las
// tres estrategias builtin (§3.1). El valor vive aquí para que manifest no
// dependa de parse (la flecha es parse → manifest).
const (
	StrategyJSONLLineSchema = "jsonl_line_schema"
	StrategySQLiteTableScan = "sqlite_table_scan"
	StrategyJSONDirScan     = "json_dir_scan"
)

// Estados por harness (v1.5, E1/D5): el manifiesto declara qué derivación de
// estado usa. Vacío = contrato genérico §1.5.
const StatesOpenCodeE1 = "opencode_e1"

// CostSource / Confidence declarados por el manifiesto (v1.5, D4): opencode
// expone valores directos → confidence: measured y cost = columna de sesión
// (0.0 es DATO VÁLIDO, no "sin dato").
const (
	CostSourceNone          = "none"
	CostSourceSessionColumn = "session_column"
	ConfidenceMeasured      = "measured"
	ConfidenceEstimated     = "estimated"
)

// InstalledCheck (v1.5, D3): "instalado" = existencia de DATOS, no PATH ni
// binario. secondary SOLO sirve para detectar "instalado sin datos".
type InstalledCheck struct {
	Primary   []string `yaml:"primary"`
	Secondary []string `yaml:"secondary"`
}

// Manifest es el manifiesto consolidado (§3.1, formato v1.1 + v1.5).
type Manifest struct {
	Harness        string              `yaml:"harness"`                    // claude-code | opencode | hermes
	Versions       []string            `yaml:"versions"`                   // OPCIONAL (v1.5, C1): el criterio real es el HASH del schema observado contra fixtures (schema_observations); el DDL no es contrato
	InstalledCheck *InstalledCheck     `yaml:"installed_check,omitempty"`  // v1.5, D3: instalado = existencia de DATOS
	Paths          map[string][]string `yaml:"paths"`                      // directorios raíz por OS (linux|darwin|windows): el watcher vigila DIRECTORIOS (D9)
	ExtraPaths     []string            `yaml:"extra_paths,omitempty"`      // fuentes adicionales del MISMO harness (v1.3, H2: claude-code <session-uuid>/subagents/agent-<agentId>.jsonl; el watcher por directorios ya las cubre)
	Strategy       string              `yaml:"strategy"`                   // jsonl_line_schema | sqlite_table_scan | json_dir_scan (§3.1)
	Params         map[string]any      `yaml:"params,omitempty"`           // parámetros de la estrategia
	Allow          []string            `yaml:"allow"`                      // allowlist: todo lo demás se descarta en redact (§6.2)
	Hash           []string            `yaml:"hash"`                       // campos que redact convierte a hash con la clave local (§6.2)
	Deny           []string            `yaml:"deny,omitempty"`             // v1.5, C3: deny dura documental; la REGLA DE CARGA está en Validate
	States         string              `yaml:"states,omitempty"`           // v1.5, E1: derivación de estado por harness (opencode_e1)
	CostSource     string              `yaml:"cost_source,omitempty"`      // v1.5, D4: none | session_column
	Confidence     string              `yaml:"confidence,omitempty"`       // v1.5, D4: measured | estimated (opencode expone valores directos)
	Capabilities   []string            `yaml:"capabilities"`               // luego: pause, switch_model (§4)
	Exec           *string             `yaml:"exec"`                       // null en hito 1; != null → rechazado al cargar (§3.2)
}

// DenyNames (v1.5, C3/m): tablas/archivos de SECRETOS con deny dura. La regla
// de carga rechaza cualquier manifiesto que los referencie en allow, hash,
// tables, json_keys o paths. Es la lista EXACTA que el análisis real del host
// reveló (O5): credential.value, account.*_token, session_share.secret, kv
// (JSON de 14 MB), auth.json y service.json (con password).
func DenyNames() []string {
	return []string{"credential", "account", "session_share", "kv", "auth.json", "service.json"}
}

// FrozenTables (v1.5, C4): tablas v1 congeladas de opencode — PROHIBIDAS como
// tablas declaradas (ids ses_ duplicados en v2, O3). El rechazo aplica SOLO a
// opencode: hermes usa su propia tabla `session` nativa (§2.3, [A VERIFICAR]).
func FrozenTables() []string { return []string{"session", "message", "part"} }

// Parse decodifica y valida un manifiesto YAML (validación estricta §3.1).
// Un error del parseo/rechazo NO aborta el proceso: el llamador deshabilita
// solo ese harness.
func Parse(data []byte) (*Manifest, error) {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true) // estricto: campos no declarados → error (§3.1)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: yaml inválido: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// LoadAll carga y valida todos los manifiestos *.yaml del directorio dir de un
// FS (embebidos u overrides manifests.d, ADR-0007). Devuelve mapa por harness;
// un manifiesto inválido NO contamina a los demás (§3.1: deshabilita solo ese
// harness) pero el error se reporta en el mapa de errores.
func LoadAll(fsys fs.FS, dir string) (map[string]*Manifest, map[string]error, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, nil, fmt.Errorf("manifest: leyendo FS de manifiestos: %w", err)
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

// LoadEmbedded carga los manifiestos embebidos del binario (§3.1).
func LoadEmbedded() (map[string]*Manifest, map[string]error, error) {
	return LoadAll(embedded, "manifests")
}

// Validate aplica las reglas de carga (§3.1 + v1.5 C3/m, C4).
func (m *Manifest) Validate() error {
	if strings.TrimSpace(m.Harness) == "" {
		return fmt.Errorf("manifest: harness vacío")
	}
	switch m.Strategy {
	case StrategyJSONLLineSchema, StrategySQLiteTableScan, StrategyJSONDirScan:
	default:
		return fmt.Errorf("manifest %s: strategy %q fuera del vocabulario (§3.1)", m.Harness, m.Strategy)
	}
	if m.Exec != nil {
		return fmt.Errorf("manifest %s: exec != null — la capa ejecutable está FUERA del hito 1 (§3.2)", m.Harness)
	}
	if len(m.Paths) == 0 {
		return fmt.Errorf("manifest %s: paths ausentes (el watcher vigila DIRECTORIOS, D9)", m.Harness)
	}
	if len(m.Allow) == 0 {
		return fmt.Errorf("manifest %s: allow vacía (§6.2: el extractor solo emite campos de allow)", m.Harness)
	}
	if m.States != "" && m.States != StatesOpenCodeE1 {
		return fmt.Errorf("manifest %s: states %q desconocido (v1.5: solo %q)", m.Harness, m.States, StatesOpenCodeE1)
	}
	switch m.CostSource {
	case "", CostSourceNone, CostSourceSessionColumn:
	default:
		return fmt.Errorf("manifest %s: cost_source %q desconocido (§3.3)", m.Harness, m.CostSource)
	}
	switch m.Confidence {
	case "", ConfidenceMeasured, ConfidenceEstimated:
	default:
		return fmt.Errorf("manifest %s: confidence %q desconocida (§1.5)", m.Harness, m.Confidence)
	}

	// REGLA DE CARGA (v1.5, C3/m): deny dura. Cualquier referencia a las
	// tablas/archivos de secretos en allow, hash, tables, json_keys o paths
	// rechaza el manifiesto COMPLETO al cargar. El matching por substring es
	// deliberado (p. ej. "credential.value" o "account_state" también cuentan).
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
	// El destino del parser también pasa por la deny dura: params.db y
	// read_only_uri no pueden apuntar a service.json/auth.json/etc. (C3).
	for _, key := range []string{"db", "read_only_uri"} {
		if v, ok := m.Params[key].(string); ok {
			if err := denyHit(m.Harness, "params."+key, v); err != nil {
				return err
			}
		}
	}

	// C4: tablas v1 congeladas PROHIBIDAS (solo opencode; hermes tiene su
	// propia tabla session nativa).
	if m.Harness == "opencode" {
		for _, name := range paramTableNames(m.Params) {
			for _, frozen := range FrozenTables() {
				if name == frozen {
					return fmt.Errorf("manifest opencode: tabla congelada %q declarada — C4: leer SOLO v2 (session_v2/session_message/session_part); ids ses_ duplicados en v1 (O3)", name)
				}
			}
		}
	}
	return nil
}

// denyInParams recorre params buscando tablas declaradas y claves de
// json_keys/json_extract, y las pasa por la deny dura (C3/m: "en allow, hash,
// tables o json_keys"). También columnas candidatas (una columna llamada
// credential sería el mismo hueco).
func (m *Manifest) denyInParams() error {
	var walk func(ctx string, v any) error
	walk = func(ctx string, v any) error {
		switch t := v.(type) {
		case map[string]any:
			for k, sub := range t {
				// El nombre de tabla/columna/clave JSON declarada bajo uno de
				// los contextos sensibles pasa por la deny dura.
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
			// Valores declarados en contextos sensibles (paths JSON de
			// json_keys/json_extract, nombres de columnas en listas): una ruta
			// "$.credential.value" es el mismo hueco que su clave.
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

// paramTableNames extrae los nombres de tabla declarados bajo params.tables
// (mapa nombre → spec), tolerando shapes no-JSON (hermes usa listas).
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
			return fmt.Errorf("manifest %s: REGLA DE CARGA deny dura (C3): %q en %s referencia %q — los secretos (credential.value, account.*_token, session_share.secret, kv, auth.json, service.json) JAMÁS se declaran (§3.1 m)", harness, s, where, d)
		}
	}
	return nil
}
