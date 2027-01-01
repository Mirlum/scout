package manifest

import (
	"io/fs"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestEmbeddedOpenCodeManifest verifies that the embedded opencode manifest is
// the REAL design v1.5 manifest (§3.3): installed_check primary/secondary
// (D3), sqlite_table_scan strategy (D2), introspection/candidate columns/
// json_extract+fallback (D7/C1/C2), tokens_source (R14), hard deny with the
// frozen tables (C3/C4), E1 states, cost_source and confidence (D4).
func TestEmbeddedOpenCodeManifest(t *testing.T) {
	data, err := fs.ReadFile(Embedded(), "manifests/opencode.yaml")
	if err != nil {
		t.Fatalf("read embedded manifest: %v", err)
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
			t.Errorf("opencode.yaml %s = %v, want %v", k, got[k], v)
		}
	}
	if _, has := got["versions"]; has {
		t.Error("opencode.yaml: `versions` must be ABSENT (v1.5, C1: the criterion is the schema hash, not the version)")
	}
	if got["exec"] != nil {
		t.Errorf("opencode.yaml exec = %v, want null", got["exec"])
	}
	// installed_check (D3): primary = data on the 3 OSes; secondary = only
	// "installed without data".
	ic, ok := got["installed_check"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: installed_check missing (D3)")
	}
	wantIC := map[string]any{
		"primary":   []any{"~/.local/share/opencode"},
		"secondary": []any{`%LOCALAPPDATA%\opencode`},
	}
	for k, w := range wantIC {
		if v, ok := ic[k]; !ok || !equalAnySlice(v, w) {
			t.Errorf("opencode.yaml installed_check.%s = %v, want %v", k, ic[k], w)
		}
	}
	// paths: XDG over USERPROFILE even on Windows (O1 VERIFIED, D1).
	paths, ok := got["paths"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: per-OS paths missing")
	}
	for os := range wantPaths3() {
		w := []any{"~/.local/share/opencode"}
		if v, ok := paths[os]; !ok || !equalAnySlice(v, w) {
			t.Errorf("opencode.yaml paths[%s] = %v, want %v (D1/O1)", os, paths[os], w)
		}
	}
	// Key strategy parameters (§3.1 v1.5).
	params, ok := got["params"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: params missing")
	}
	wantParams := map[string]any{
		"db": "opencode.db", "introspect": true, "columns_as_candidates": true,
		"json_extract": true, "json_extract_fallback": "surgical",
		"tokens_source": "session_v2_columns",
	}
	for k, w := range wantParams {
		if params[k] != w {
			t.Errorf("opencode.yaml params.%s = %v, want %v", k, params[k], w)
		}
	}
	uri, _ := params["read_only_uri"].(string)
	if !strings.Contains(uri, "mode=ro") || strings.Contains(uri, "immutable") {
		t.Errorf("read_only_uri = %q: requires mode=ro and PROHIBITS immutable (G1, §3.1)", uri)
	}
	tables, ok := params["tables"].(map[string]any)
	if !ok {
		t.Fatal("opencode.yaml: params.tables missing")
	}
	for _, tbl := range []string{"session_v2", "session_message", "session_part", "project"} {
		if _, ok := tables[tbl]; !ok {
			t.Errorf("opencode.yaml: table %q missing (O5)", tbl)
		}
	}
	// Hard deny (C3): exact list + frozen tables (C4).
	denyAny, ok := got["deny"].([]any)
	if !ok {
		t.Fatal("opencode.yaml: deny missing (C3)")
	}
	var deny []string
	for _, d := range denyAny {
		deny = append(deny, d.(string))
	}
	for _, want := range append(DenyNames(), FrozenTables()...) {
		if !contains(deny, want) {
			t.Errorf("opencode.yaml deny missing %q (C3/C4)", want)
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

// TestEmbeddedClaudeCodeManifest verifies that the embedded claude-code
// manifest is the DOCUMENTARY design v1.5 manifest (§3.3; H1–H6):
// jsonl_line_schema strategy, no `versions` (C1: criterion by schema hash),
// params with dedup_key (H1), usage_at + candidates (H3/C1), entries
// (assistant/user dual semantics H5, known_discarded bookkeeping),
// extra_paths subagents/ (H2), complete candidate allow list, hash [cwd] (H4)
// and cost_source none (H3: cost/duration do NOT exist in the transcript). The
// host does NOT have claude-code (ORD v1.3) → schema_unverified fixtures
// until a real capture.
func TestEmbeddedClaudeCodeManifest(t *testing.T) {
	data, err := fs.ReadFile(Embedded(), "manifests/claude-code.yaml")
	if err != nil {
		t.Fatalf("read embedded manifest: %v", err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	want := map[string]any{
		"harness":     "claude-code",
		"strategy":    "jsonl_line_schema",
		"cost_source": "none", // H3: cost/duration do NOT exist in the transcript
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("claude-code.yaml %s = %v, want %v", k, got[k], v)
		}
	}
	if _, has := got["versions"]; has {
		t.Error("claude-code.yaml: `versions` must be ABSENT (v1.5, C1: the criterion is the schema hash, not the version)")
	}
	if got["exec"] != nil {
		t.Errorf("claude-code.yaml exec = %v, want null", got["exec"])
	}
	// paths per OS (§2.1).
	paths, ok := got["paths"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: per-OS paths missing")
	}
	wantPaths := map[string]any{
		"linux":   []any{"~/.claude/projects"},
		"darwin":  []any{"~/.claude/projects"},
		"windows": []any{`%USERPROFILE%\.claude\projects`},
	}
	for os, w := range wantPaths {
		if gotPaths, ok := paths[os]; !ok || !equalAnySlice(gotPaths, w) {
			t.Errorf("claude-code.yaml paths[%s] = %v, want %v", os, paths[os], w)
		}
	}
	// Key jsonl_line_schema parameters (§3.3: H1/H3/H5/H6d).
	params, ok := got["params"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: params missing")
	}
	wantParams := map[string]any{
		"glob":      "*.jsonl",       // H6d: name-uuid; non-transcripts tolerated
		"dedup_key": "message.id",    // H1: last value wins
		"usage_at":  "message.usage", // H3: usage is NOT top-level
	}
	for k, w := range wantParams {
		if params[k] != w {
			t.Errorf("claude-code.yaml params.%s = %v, want %v", k, params[k], w)
		}
	}
	entries, ok := params["entries"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: params.entries missing")
	}
	assistant, ok := entries["assistant"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: entries.assistant missing")
	}
	if !equalAnySlice(assistant["model"], []any{"message.model"}) {
		t.Errorf("entries.assistant.model = %v, want [message.model] (H3: model is NOT top-level)", assistant["model"])
	}
	// C1: ORDERED usage candidates (usage top-level in older versions).
	if !equalAnySlice(assistant["usage"], []any{"message.usage", "usage"}) {
		t.Errorf("entries.assistant.usage = %v, want [message.usage, usage] (C1)", assistant["usage"])
	}
	user, ok := entries["user"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: entries.user missing")
	}
	if user["kind"] != "doble-semantica" {
		t.Errorf("entries.user.kind = %v, want doble-semantica (H5: prompt vs tool_result)", user["kind"])
	}
	kdAny, ok := entries["known_discarded"].([]any)
	if !ok {
		t.Fatal("claude-code.yaml: entries.known_discarded missing (H5: bookkeeping does not inflate unknown_lines)")
	}
	var knownDiscarded []string
	for _, d := range kdAny {
		knownDiscarded = append(knownDiscarded, d.(string))
	}
	for _, want := range []string{"summary", "attachment", "ai-title", "custom-title",
		"agent-name", "permission-mode", "file-history-snapshot"} {
		if !contains(knownDiscarded, want) {
			t.Errorf("claude-code.yaml known_discarded missing %q (H5)", want)
		}
	}
	// H2: subagents from the same harness as an additional source.
	extraAny, ok := got["extra_paths"].([]any)
	if !ok || len(extraAny) != 1 {
		t.Fatalf("claude-code.yaml extra_paths = %v, want the subagents/ pattern (H2)", got["extra_paths"])
	}
	if extra, _ := extraAny[0].(string); extra != "<session-uuid>/subagents/agent-<agentId>.jsonl" {
		t.Errorf("extra_paths[0] = %q, want the subagents/ pattern (H2)", extra)
	}
	// Exact candidate allow list (§3.3: H3/H1 — message.usage.* and
	// toolUseResult.agentId).
	allowAny, ok := got["allow"].([]any)
	if !ok {
		t.Fatal("claude-code.yaml: allow missing")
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
			t.Errorf("claude-code.yaml allow missing %q (§3.3 H3/H1)", want)
		}
	}
	// H4: hash by cwd (NEVER by slug).
	hashAny, ok := got["hash"].([]any)
	if !ok || len(hashAny) != 1 || hashAny[0] != "cwd" {
		t.Errorf("claude-code.yaml hash = %v, want [cwd] (H4: project_hash from the CWD, NEVER from the slug)", got["hash"])
	}
	if got["capabilities"] == nil {
		t.Error("claude-code.yaml: capabilities missing")
	}
}

// TestLoadAllEmbedded is the scaffold guard: the three embedded manifests load
// and validate under the strict rules of §3.1 (including the C3 hard deny load
// rule and C4).
func TestLoadAllEmbedded(t *testing.T) {
	ms, errs, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 0 {
		t.Fatalf("embedded manifests have validation errors: %v", errs)
	}
	for _, name := range []string{"claude-code", "opencode", "hermes", "antigravity"} {
		m, ok := ms[name]
		if !ok {
			t.Fatalf("manifest %s missing from LoadAll", name)
		}
		if m.Harness != name {
			t.Errorf("%s.yaml: harness = %q", name, m.Harness)
		}
		if m.Exec != nil {
			t.Errorf("%s.yaml: exec must be null in milestone 1 (§3.2)", name)
		}
	}
	oc := ms["opencode"]
	if oc.States != StatesOpenCodeE1 || oc.Confidence != ConfidenceMeasured || oc.CostSource != CostSourceSessionColumn {
		t.Errorf("opencode: states/cost_source/confidence = %q/%q/%q, want opencode_e1/session_column/measured (D4/D5)",
			oc.States, oc.CostSource, oc.Confidence)
	}
	cc := ms["claude-code"]
	if cc.CostSource != CostSourceNone {
		t.Errorf("claude-code: cost_source = %q, want none (H3: cost/duration do NOT exist in the transcript)", cc.CostSource)
	}
	if len(cc.ExtraPaths) != 1 || !strings.Contains(cc.ExtraPaths[0], "subagents") {
		t.Errorf("claude-code: extra_paths = %v, want the subagents/ pattern (H2)", cc.ExtraPaths)
	}
}

// TestHardDenyLoadRule (v1.5, C3/m): a manifest that references
// credential/account/session_share/kv/auth.json/service.json in allow, hash,
// tables or json_keys is REJECTED ON LOAD (startup error), in any variant.
func TestHardDenyLoadRule(t *testing.T) {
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
		"frozen-table-v1": `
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
			t.Errorf("case %s: the load rule ACCEPTED a forbidden manifest (C3/m / C4)", name)
		} else if !strings.Contains(err.Error(), "HARD deny LOAD RULE") && !strings.Contains(err.Error(), "C4") {
			t.Errorf("case %s: error lacks the load-rule marker: %v", name, err)
		}
	}
}

// TestStrictValidation rejects shapes outside the vocabulary (§3.1).
func TestStrictValidation(t *testing.T) {
	base := `
harness: opencode
paths: {linux: ["~/.local/share/opencode"]}
strategy: sqlite_table_scan
params: {tables: {session_v2: {columns: {id: [id]}}}}
allow: [id]
hash: []
`
	if _, err := Parse([]byte(base + "exec: wasm\n")); err == nil {
		t.Error("exec != null accepted (§3.2: rejected in milestone 1)")
	}
	if _, err := Parse([]byte(strings.Replace(base, "strategy: sqlite_table_scan", "strategy: the_old", 1))); err == nil {
		t.Error("unknown strategy accepted")
	}
	if _, err := Parse([]byte(base + "states: my_state\n")); err == nil {
		t.Error("unknown states accepted (v1.5 E1)")
	}
	if _, err := Parse([]byte(base + "confidence: guessed\n")); err == nil {
		t.Error("unknown confidence accepted (§1.5)")
	}
	// Undeclared field → error (strict KnownFields).
	if _, err := Parse([]byte(base + "ghost_field: 1\n")); err == nil {
		t.Error("undeclared field accepted (strict validation §3.1)")
	}
	// hermes: its native `session` table is VALID (C4 is for opencode; §2.3).
	hermesYML, err := fs.ReadFile(Embedded(), "manifests/hermes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(hermesYML); err != nil {
		t.Errorf("hermes.yaml rejected (C4 must NOT apply to hermes): %v", err)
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
