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
		"harness":     "opencode",
		"strategy":    "sqlite_table_scan",
		"states":      "opencode_e1",
		"cost_source": "session_column",
		"confidence":  "measured",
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
// embebido es el DOCUMENTAL del diseño v1.5 (§3.3; H1–H6): estrategia
// jsonl_line_schema, sin `versions` (C1: criterio por hash del schema),
// params con dedup_key (H1), usage_at + candidatos (H3/C1), entries
// (assistant/user doble-semántica H5, known_discarded bookkeeping),
// extra_paths subagents/ (H2), allow candidata completa, hash [cwd] (H4) y
// cost_source none (H3: cost/duration NO existen en el transcript). El host
// NO tiene claude-code (ORD v1.3) → fixtures schema_unverified hasta captura
// real.
func TestEmbeddedClaudeCodeManifest(t *testing.T) {
	data, err := fs.ReadFile(Embedded(), "manifests/claude-code.yaml")
	if err != nil {
		t.Fatalf("leer manifiesto embebido: %v", err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	want := map[string]any{
		"harness":     "claude-code",
		"strategy":    "jsonl_line_schema",
		"cost_source": "none", // H3: cost/duration NO existen en el transcript
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("claude-code.yaml %s = %v, quiero %v", k, got[k], v)
		}
	}
	if _, has := got["versions"]; has {
		t.Error("claude-code.yaml: `versions` debe AUSENTAR (v1.5, C1: el criterio es el hash del schema, no la versión)")
	}
	if got["exec"] != nil {
		t.Errorf("claude-code.yaml exec = %v, quiero null", got["exec"])
	}
	// paths por OS (§2.1).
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
	// params clave de jsonl_line_schema (§3.3: H1/H3/H5/H6d).
	params, ok := got["params"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta params")
	}
	wantParams := map[string]any{
		"glob":      "*.jsonl",       // H6d: nombre-uuid; non-transcripts tolerados
		"dedup_key": "message.id",    // H1: último valor gana
		"usage_at":  "message.usage", // H3: usage NO es top-level
	}
	for k, w := range wantParams {
		if params[k] != w {
			t.Errorf("claude-code.yaml params.%s = %v, quiero %v", k, params[k], w)
		}
	}
	entries, ok := params["entries"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta params.entries")
	}
	assistant, ok := entries["assistant"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta entries.assistant")
	}
	if !equalAnySlice(assistant["model"], []any{"message.model"}) {
		t.Errorf("entries.assistant.model = %v, quiero [message.model] (H3: modelo NO top-level)", assistant["model"])
	}
	// C1: candidatos ORDENADOS de usage (usage top-level en versiones viejas).
	if !equalAnySlice(assistant["usage"], []any{"message.usage", "usage"}) {
		t.Errorf("entries.assistant.usage = %v, quiero [message.usage, usage] (C1)", assistant["usage"])
	}
	user, ok := entries["user"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta entries.user")
	}
	if user["kind"] != "doble-semantica" {
		t.Errorf("entries.user.kind = %v, quiero doble-semantica (H5: prompt vs tool_result)", user["kind"])
	}
	kdAny, ok := entries["known_discarded"].([]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta entries.known_discarded (H5: bookkeeping no infla unknown_lines)")
	}
	var knownDiscarded []string
	for _, d := range kdAny {
		knownDiscarded = append(knownDiscarded, d.(string))
	}
	for _, want := range []string{"summary", "attachment", "ai-title", "custom-title",
		"agent-name", "permission-mode", "file-history-snapshot"} {
		if !contains(knownDiscarded, want) {
			t.Errorf("claude-code.yaml known_discarded sin %q (H5)", want)
		}
	}
	// H2: subagentes del mismo harness como fuente adicional.
	extraAny, ok := got["extra_paths"].([]any)
	if !ok || len(extraAny) != 1 {
		t.Fatalf("claude-code.yaml extra_paths = %v, quiero el patrón subagents/ (H2)", got["extra_paths"])
	}
	if extra, _ := extraAny[0].(string); extra != "<session-uuid>/subagents/agent-<agentId>.jsonl" {
		t.Errorf("extra_paths[0] = %q, quiero el patrón subagents/ (H2)", extra)
	}
	// allow candidata exacta (§3.3: H3/H1 — message.usage.* y toolUseResult.agentId).
	allowAny, ok := got["allow"].([]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta allow")
	}
	var allow []string
	for _, a := range allowAny {
		allow = append(allow, a.(string))
	}
	for _, want := range []string{"timestamp", "uuid", "sessionId", "type", "isSidechain",
		"agentId", "message.id", "version", "message.model",
		"message.usage.input_tokens", "message.usage.output_tokens",
		"message.usage.cache_read_input_tokens", "message.usage.cache_creation_input_tokens",
		"toolUseResult.agentId"} {
		if !contains(allow, want) {
			t.Errorf("claude-code.yaml allow sin %q (§3.3 H3/H1)", want)
		}
	}
	// H4: hash por cwd (NUNCA por slug).
	hashAny, ok := got["hash"].([]any)
	if !ok || len(hashAny) != 1 || hashAny[0] != "cwd" {
		t.Errorf("claude-code.yaml hash = %v, quiero [cwd] (H4: project_hash desde el CWD, jamás desde el slug)", got["hash"])
	}
	if got["capabilities"] == nil {
		t.Error("claude-code.yaml: faltan capabilities")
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
	cc := ms["claude-code"]
	if cc.CostSource != CostSourceNone {
		t.Errorf("claude-code: cost_source = %q, want none (H3: cost/duration NO existen en el transcript)", cc.CostSource)
	}
	if len(cc.ExtraPaths) != 1 || !strings.Contains(cc.ExtraPaths[0], "subagents") {
		t.Errorf("claude-code: extra_paths = %v, want el patrón subagents/ (H2)", cc.ExtraPaths)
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
