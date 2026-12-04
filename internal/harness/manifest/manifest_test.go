package manifest

import (
	"io/fs"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestEmbeddedOpenCodeManifest verifica que el manifiesto opencode embebido es
// el REAL del diseño v1.5 (§3.3): installed_check primary/secondary (D3),
// estrategia sqlite_table_scan (D2), introspección/columnas-candidatas/
// json_extract+fallback (D7/C1/C2), tokens_source (R14), deny dura con las
// tablas congeladas (C3/C4), states E1, cost_source y confidence (D4).
func TestEmbeddedOpenCodeManifest(t *testing.T) {
	data, err := fs.ReadFile(Embedded(), "manifests/opencode.yaml")
	if err != nil {
		t.Fatalf("leer manifiesto embebido: %v", err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	want := map[string]any{
		"harness":      "opencode",
		"strategy":     "sqlite_table_scan",
		"states":       "opencode_e1",
		"cost_source":  "session_column",
		"confidence":   "measured",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("opencode.yaml %s = %v, quiero %v", k, got[k], v)
		}
	}
	if _, has := got["versions"]; has {
		t.Error("opencode.yaml: `versions` debe AUSENTAR (v1.5, C1: el criterio es el hash del schema, no la versión)")
	}
	if got["exec"] != nil {
		t.Errorf("opencode.yaml exec = %v, quiero null", got["exec"])
	}
	// installed_check (D3): primary = datos en las 3 OS; secondary = solo "instalado sin datos".
	ic, ok := got["installed_check"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: falta installed_check (D3)")
	}
	wantIC := map[string]any{
		"primary":   []any{"~/.local/share/opencode"},
		"secondary": []any{`%LOCALAPPDATA%\opencode`},
	}
	for k, w := range wantIC {
		if v, ok := ic[k]; !ok || !equalAnySlice(v, w) {
			t.Errorf("opencode.yaml installed_check.%s = %v, quiero %v", k, ic[k], w)
		}
	}
	// paths: XDG sobre USERPROFILE incluso en Windows (O1 VERIFICADO, D1).
	paths, ok := got["paths"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: falta paths por OS")
	}
	for os := range wantPaths3() {
		w := []any{"~/.local/share/opencode"}
		if v, ok := paths[os]; !ok || !equalAnySlice(v, w) {
			t.Errorf("opencode.yaml paths[%s] = %v, quiero %v (D1/O1)", os, paths[os], w)
		}
	}
	// params clave de la estrategia (§3.1 v1.5).
	params, ok := got["params"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: falta params")
	}
	wantParams := map[string]any{
		"db": "opencode.db", "introspect": true, "columns_as_candidates": true,
		"json_extract": true, "json_extract_fallback": "surgical",
		"tokens_source": "session_v2_columns",
	}
	for k, w := range wantParams {
		if params[k] != w {
			t.Errorf("opencode.yaml params.%s = %v, quiero %v", k, params[k], w)
		}
	}
	uri, _ := params["read_only_uri"].(string)
	if !strings.Contains(uri, "mode=ro") || strings.Contains(uri, "immutable") {
		t.Errorf("read_only_uri = %q: exige mode=ro y PROHIBE immutable (G1, §3.1)", uri)
	}
	tables, ok := params["tables"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: falta params.tables")
	}
	for _, tbl := range []string{"session_v2", "session_message", "session_part", "project"} {
		if _, ok := tables[tbl]; !ok {
			t.Errorf("opencode.yaml: falta tabla %q (O5)", tbl)
		}
	}
	// Deny dura (C3): lista exacta + tablas congeladas (C4).
	denyAny, ok := got["deny"].([]any)
	if !ok {
		t.Fatal("opencode.yaml: falta deny (C3)")
	}
	var deny []string
	for _, d := range denyAny {
		deny = append(deny, d.(string))
	}
	for _, want := range append(DenyNames(), FrozenTables()...) {
		if !contains(deny, want) {
			t.Errorf("opencode.yaml deny sin %q (C3/C4)", want)
		}
	}
}

func wantPaths3() map[string]struct{} {
	return map[string]struct{}{"linux": {}, "darwin": {}, "windows": {}}
}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

// TestEmbeddedClaudeCodeManifest verifica que el manifiesto claude-code
// embebido es el DOCUMENTAL del diseño (§3.3: el host NO tiene claude-code —
// ORD v1.3 — sus fixtures serán schema_unverified hasta captura real).
func TestEmbeddedClaudeCodeManifest(t *testing.T) {
	want := map[string]any{
		"harness":  "claude-code",
		"strategy": "jsonl_line_schema",
	}
	data, err := fs.ReadFile(Embedded(), "manifests/claude-code.yaml")
	if err != nil {
		t.Fatalf("leer manifiesto embebido: %v", err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("claude-code.yaml %s = %v, quiero %v", k, got[k], v)
		}
	}
	paths, ok := got["paths"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta paths por OS")
	}
	wantPaths := map[string]any{
		"linux":   []any{"~/.claude/projects"},
		"darwin":  []any{"~/.claude/projects"},
		"windows": []any{`%USERPROFILE%\.claude\projects`},
	}
	for os, w := range wantPaths {
		if gotPaths, ok := paths[os]; !ok || !equalAnySlice(gotPaths, w) {
			t.Errorf("claude-code.yaml paths[%s] = %v, quiero %v", os, paths[os], w)
		}
	}
	if got["exec"] != nil {
		t.Errorf("claude-code.yaml exec = %v, quiero null", got["exec"])
	}
	if got["capabilities"] == nil || got["hash"] == nil || got["allow"] == nil {
		t.Error("claude-code.yaml: faltan capabilities / hash / allow")
	}
}

// TestLoadAllEmbedded es el guard del scaffold: los tres manifiestos embebidos
// cargan y validan con las reglas estrictas de §3.1 (incl. la regla de carga
// deny dura C3 y C4).
func TestLoadAllEmbedded(t *testing.T) {
	ms, errs, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 0 {
		t.Fatalf("manifiestos embebidos con errores de validación: %v", errs)
	}
	for _, name := range []string{"claude-code", "opencode", "hermes"} {
		m, ok := ms[name]
		if !ok {
			t.Fatalf("manifiesto %s ausente en LoadAll", name)
		}
		if m.Harness != name {
			t.Errorf("%s.yaml: harness = %q", name, m.Harness)
		}
		if m.Exec != nil {
			t.Errorf("%s.yaml: exec debe ser null en hito 1 (§3.2)", name)
		}
	}
	oc := ms["opencode"]
	if oc.States != StatesOpenCodeE1 || oc.Confidence != ConfidenceMeasured || oc.CostSource != CostSourceSessionColumn {
		t.Errorf("opencode: states/cost_source/confidence = %q/%q/%q, want opencode_e1/session_column/measured (D4/D5)",
			oc.States, oc.CostSource, oc.Confidence)
	}
}

// TestReglaDeCargaDenyDura (v1.5, C3/m): un manifiesto que referencie
// credential/account/session_share/kv/auth.json/service.json en allow, hash,
// tables o json_keys se RECHAZA AL CARGAR (error de arranque), en cualquier
// variante.
func TestReglaDeCargaDenyDura(t *testing.T) {
	cases := map[string]string{
		"allow": `
harness: opencode
paths: {linux: ["~/.local/share/opencode"]}
strategy: sqlite_table_scan
params: {tables: {session_v2: {columns: {id: [id]}}}}
allow: [id, credential.value]
hash: []
`,
		"hash": `
harness: opencode
paths: {linux: ["~/.local/share/opencode"]}
strategy: sqlite_table_scan
params: {tables: {session_v2: {columns: {id: [id]}}}}
allow: [id]
hash: [account.access_token]
`,
		"tables": `
harness: opencode
paths: {linux: ["~/.local/share/opencode"]}
strategy: sqlite_table_scan
params:
  tables:
    credential: {columns: {value: [value]}}
allow: [id]
hash: []
`,
		"json_keys": `
harness: opencode
paths: {linux: ["~/.local/share/opencode"]}
strategy: sqlite_table_scan
params:
  tables:
    session_v2:
      columns: {id: [id]}
      json_extract:
        secret: "$.credential.value"
allow: [id]
hash: []
`,
		"tabla-congelada-v1": `
harness: opencode
paths: {linux: ["~/.local/share/opencode"]}
strategy: sqlite_table_scan
params:
  tables:
    session: {columns: {id: [id]}}
allow: [id]
hash: []
`,
		"paths-auth-json": `
harness: opencode
paths: {linux: ["~/.local/share/opencode", "~/.config/opencode/auth.json"]}
strategy: sqlite_table_scan
params: {tables: {session_v2: {columns: {id: [id]}}}}
allow: [id]
hash: []
`,
	}
	for name, yml := range cases {
		if _, err := Parse([]byte(yml)); err == nil {
			t.Errorf("caso %s: la regla de carga ACEPTÓ un manifiesto prohibido (C3/m / C4)", name)
		} else if !strings.Contains(err.Error(), "REGLA DE CARGA") && !strings.Contains(err.Error(), "C4") {
			t.Errorf("caso %s: error sin marca de regla de carga: %v", name, err)
		}
	}
}

// TestValidacionEstricta rechaza shapes fuera del vocabulario (§3.1).
func TestValidacionEstricta(t *testing.T) {
	base := `
harness: opencode
paths: {linux: ["~/.local/share/opencode"]}
strategy: sqlite_table_scan
params: {tables: {session_v2: {columns: {id: [id]}}}}
allow: [id]
hash: []
`
	if _, err := Parse([]byte(base + "exec: wasm\n")); err == nil {
		t.Error("exec != null aceptado (§3.2: rechazado en hito 1)")
	}
	if _, err := Parse([]byte(strings.Replace(base, "strategy: sqlite_table_scan", "strategy: la_vieja", 1))); err == nil {
		t.Error("strategy desconocida aceptada")
	}
	if _, err := Parse([]byte(base + "states: mi_estado\n")); err == nil {
		t.Error("states desconocido aceptado (v1.5 E1)")
	}
	if _, err := Parse([]byte(base + "confidence: adivinada\n")); err == nil {
		t.Error("confidence desconocida aceptada (§1.5)")
	}
	// Campo no declarado → error (KnownFields estricto).
	if _, err := Parse([]byte(base + "campo_fantasma: 1\n")); err == nil {
		t.Error("campo no declarado aceptado (validación estricta §3.1)")
	}
	// hermes: su tabla `session` nativa es VÁLIDA (C4 es de opencode; §2.3).
	hermesYML, err := fs.ReadFile(Embedded(), "manifests/hermes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(hermesYML); err != nil {
		t.Errorf("hermes.yaml rechazado (C4 NO debe aplicar a hermes): %v", err)
	}
}

func equalAnySlice(a, b any) bool {
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if !aok || !bok || len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}
