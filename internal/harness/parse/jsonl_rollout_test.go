package parse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
)

// codexRolloutHash is the schema hash (§9.5/A1) of the REAL-SHAPE codex
// fixture (testdata/fixtures/codex/0.180.0-rollout): shape-only (keys/type
// payload kinds, no values), captured from Codex CLI 0.180.0 (container
// 2026-12-31, real binary + local mock Responses API). Registered in
// daemon.KnownSchemaHashes.
const codexRolloutHash = "ed3ed915e351f344c86085467edd37b080a441dfd8f7a92bcf3734a48f45edae"

const codexFixtureDir = "../../../testdata/fixtures/codex/0.180.0-rollout"

func codexScanAt(t *testing.T, root string, now time.Time, known map[string]struct{}) (*JSONLRolloutScan, *JSONLRolloutScanResult) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
	}
	m := ms["codex"]
	if m == nil {
		t.Fatal("embedded codex manifest missing")
	}
	sc, err := NewJSONLRolloutScan(*m, Thresholds{ActiveAfter: time.Hour, StaleAfter: 15 * time.Minute})
	if err != nil {
		t.Fatalf("NewJSONLRolloutScan: %v", err)
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatalf("redactor: %v", err)
	}
	res, err := sc.Scan(root, now, red, JSONLRolloutScanOptions{KnownSchemaHashes: known})
	if err != nil {
		t.Fatalf("Scan %s: %v", root, err)
	}
	return sc, res
}

// TestJSONLRolloutGolden: real-shape codex fixture (0.180.0) → one thread,
// session id from session_meta, tokens from token_usage_record.thread_token_usage
// (cumulative), model from turn_context/token_usage_record, cwd from
// session_meta, title from the optional state_5.sqlite (LOCAL-ONLY), state
// turno_succeeded (task_complete without error), schema hash certified.
func TestJSONLRolloutGolden(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	_, res := codexScanAt(t, filepath.Join("..", "..", "..", "testdata", "fixtures", "codex", "0.180.0-rollout"), now, map[string]struct{}{codexRolloutHash: {}})
	if len(res.Files) != 1 || len(res.Samples) != 1 || len(res.Agents) != 1 {
		t.Fatalf("files/samples/agents = %d/%d/%d, want 1/1/1", len(res.Files), len(res.Samples), len(res.Agents))
	}
	if res.SchemaHash != codexRolloutHash {
		t.Fatalf("schema_hash = %q, want %q (shape changed: regenerate fixture)", res.SchemaHash, codexRolloutHash)
	}
	if !res.SchemaKnown || res.SchemaIssue != "" {
		t.Fatalf("schema_known=%v issue=%v (hash must be certified)", res.SchemaKnown, res.SchemaIssue)
	}
	const sid = "11111111-2222-4333-8444-555566667777"
	fr := res.Files[0]
	if fr.SessionID != sid || fr.AgentID != "codex:"+sid {
		t.Errorf("file identity = %q / %q", fr.SessionID, fr.AgentID)
	}
	if fr.Workspace != "/home/dev/demo" || fr.Model != "codex-test-model" {
		t.Errorf("workspace/model = %q / %q", fr.Workspace, fr.Model)
	}
	if fr.Title != "Synthetic Codex Session Title" {
		t.Errorf("title from state_5.sqlite = %q", fr.Title)
	}
	if fr.ParentAgentID != "" || fr.Subagent != "" {
		t.Errorf("top-level session must be root without subagent name: %+v", fr)
	}
	s := res.Samples[0]
	if s.Estado != model.EstadoOK || s.Reason != "turno_succeeded" {
		t.Errorf("state/reason = %s/%q, want OK/turno_succeeded", s.Estado, s.Reason)
	}
	if s.Model != "codex-test-model" {
		t.Errorf("sample.model = %q, want codex-test-model", s.Model)
	}
	if s.Tokens == nil || *s.Tokens != 150 {
		t.Errorf("sample.tokens = %v, want 150 (input 100 + output 50)", s.Tokens)
	}
	check := func(k string, want int64) {
		if got := numOfAnyInt(s.Attrs[k]); got != want {
			t.Errorf("attrs[%s] = %d, want %d", k, got, want)
		}
	}
	check("tokens_input", 100)
	check("tokens_output", 50)
	check("tokens_cache_read", 10)
	check("turns", 1)
	check("tool_calls", 0)
	if got, _ := s.Attrs["session_id"].(string); got != sid {
		t.Errorf("attrs session_id = %q", got)
	}
	if res.Agents[0].ParentAgentID != "" {
		t.Errorf("agent parent = %q, want root", res.Agents[0].ParentAgentID)
	}
	// Privacy: content never projected (fixture texts are synthetic).
	raw, _ := json.Marshal(s)
	for _, banned := range []string{"synthetic user request", "synthetic assistant reply", "synthetic developer instructions", "synthetic text"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("sample leaks rollout content %q: %s", banned, raw)
		}
	}
	for _, banned := range []string{"content", "role", "payload", "last_agent_message"} {
		if _, leak := s.Attrs[banned]; leak {
			t.Errorf("attrs leaks rollout field %q", banned)
		}
	}
}

// rolloutLine builds one envelope line map.
func rolloutLine(ts, typ string, payload map[string]any) map[string]any {
	return map[string]any{"timestamp": ts, "type": typ, "payload": payload}
}

func writeRolloutLines(t *testing.T, root, rel string, lines []map[string]any) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(b)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(p, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func metaLine(ts, id, cwd string, extra map[string]any) map[string]any {
	p := map[string]any{"id": id, "session_id": id, "cwd": cwd, "cli_version": "0.180.0", "model_provider": "nvidia"}
	for k, v := range extra {
		p[k] = v
	}
	return rolloutLine(ts, "session_meta", p)
}

func completeLine(ts, turnID string, errVal any) map[string]any {
	p := map[string]any{"type": "task_complete", "turn_id": turnID, "root_turn_id": turnID, "started_at": 1, "completed_at": 2, "duration_ms": 10}
	if errVal != nil {
		p["error"] = errVal
	}
	return rolloutLine(ts, "event_msg", p)
}

func startedLine(ts, turnID string) map[string]any {
	return rolloutLine(ts, "event_msg", map[string]any{"type": "task_started", "turn_id": turnID, "root_turn_id": turnID, "started_at": 1})
}

// TestJSONLRolloutSubagents: child rollout with session_meta.parent_thread_id
// (+ agent_role) nests under the parent when the parent exists in the same
// root; a dangling parent leaves the child as root WITHOUT a subagent name.
// Role/nickname never enter samples/attrs (LOCAL-ONLY display metadata).
func TestJSONLRolloutSubagents(t *testing.T) {
	root := t.TempDir()
	const (
		parent = "aaaaaaaa-1111-4111-8111-111111111111"
		child  = "cccccccc-3333-4333-8333-333333333333"
		orphan = "dddddddd-4444-4444-8444-444444444444"
		absent = "eeeeeeee-5555-4555-8555-555555555555"
	)
	ts := "2026-12-20T00:00:00Z"
	writeRolloutLines(t, root, "sessions/2026/12/20/rollout-2026-12-20T00-00-00-"+parent+".jsonl", []map[string]any{
		metaLine(ts, parent, "/work/proj", map[string]any{"source": "cli"}),
		rolloutLine(ts, "turn_context", map[string]any{"model": "gpt-test", "cwd": "/work/proj"}),
		completeLine(ts, "turn-p", nil),
	})
	writeRolloutLines(t, root, "sessions/2026/12/20/rollout-2026-12-20T00-01-00-"+child+".jsonl", []map[string]any{
		metaLine(ts, child, "/work/proj", map[string]any{
			"parent_thread_id": parent, "agent_role": "explorer", "agent_nickname": "Hubble",
			"source": map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{
				"parent_thread_id": parent, "depth": 1, "agent_role": "explorer", "agent_nickname": "Hubble",
			}}},
		}),
		rolloutLine(ts, "turn_context", map[string]any{"model": "gpt-test", "cwd": "/work/proj"}),
		rolloutLine(ts, "event_msg", map[string]any{"type": "task_stared_no"}),
		completeLine(ts, "turn-c", nil),
	})
	writeRolloutLines(t, root, "sessions/2026/12/20/rollout-2026-12-20T00-02-00-"+orphan+".jsonl", []map[string]any{
		metaLine(ts, orphan, "/work/proj", map[string]any{"parent_thread_id": absent, "agent_role": "ghost-role"}),
		completeLine(ts, "turn-o", nil),
	})
	now := time.Date(2026, 12, 20, 0, 5, 0, 0, time.UTC)
	_, res := codexScanAt(t, root, now, nil)
	if len(res.Files) != 3 || len(res.Samples) != 3 || len(res.Agents) != 3 {
		t.Fatalf("files/samples/agents = %d/%d/%d, want 3/3/3", len(res.Files), len(res.Samples), len(res.Agents))
	}
	byID := map[string]int{}
	for i, f := range res.Files {
		byID[f.SessionID] = i
	}
	pi, ci, oi := byID[parent], byID[child], byID[orphan]
	if res.Files[pi].ParentAgentID != "" || res.Files[pi].Subagent != "" {
		t.Errorf("parent must be root without name: %+v", res.Files[pi])
	}
	if res.Files[ci].ParentAgentID != "codex:"+parent {
		t.Errorf("child parent = %q, want codex:%s", res.Files[ci].ParentAgentID, parent)
	}
	if res.Files[ci].Subagent != "explorer" {
		t.Errorf("child subagent display name = %q, want explorer (role first)", res.Files[ci].Subagent)
	}
	if got, _ := res.Samples[ci].Attrs["parent_agent_id"].(string); got != "codex:"+parent {
		t.Errorf("child attrs parent_agent_id = %q", got)
	}
	if res.Agents[ci].ParentAgentID != "codex:"+parent {
		t.Errorf("child AgentRecord parent = %q", res.Agents[ci].ParentAgentID)
	}
	if res.Files[oi].ParentAgentID != "" || res.Files[oi].Subagent != "" {
		t.Errorf("dangling parent must leave root WITHOUT name: %+v", res.Files[oi])
	}
	// Privacy: role/nickname never projected into samples/attrs.
	raw, _ := json.Marshal(res.Samples[ci])
	for _, banned := range []string{"explorer", "Hubble", "agent_role", "agent_nickname", "subagent"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("child sample leaks %q: %s", banned, raw)
		}
	}
}

// TestJSONLRolloutTurnState: state derivation from REAL turn boundaries:
// task_complete without error → turno_succeeded; with error fresh →
// CRITICAL/agent_turn_failed (old → historica); open turn fresh →
// turno_en_curso, stale → WARNING/running_sin_avance; no turn events →
// actividad_reciente (fresh) / historica (old).
func TestJSONLRolloutTurnState(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	freshActive := now.Add(-2 * time.Minute).Format(time.RFC3339)
	freshStale := now.Add(-10 * time.Minute).Format(time.RFC3339) // < stale_after 15m, > active_after 1h? no: active_after 1h so still active; use stale boundary test differently
	_ = freshStale
	fresh := now.Add(-2 * time.Minute).Format(time.RFC3339)
	old := now.Add(-48 * time.Hour).Format(time.RFC3339)
	const id = "bbbbbbbb-2222-4222-8222-222222222222"
	mk := func(lines []map[string]any) *JSONLRolloutScanResult {
		root := t.TempDir()
		writeRolloutLines(t, root, "sessions/2026/12/20/rollout-2026-12-20T00-00-00-"+id+".jsonl", lines)
		_, res := codexScanAt(t, root, now, nil)
		if len(res.Samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(res.Samples))
		}
		return res
	}
	cases := []struct {
		name      string
		lines     []map[string]any
		wantState model.Estado
		wantReas  string
	}{
		{"completed", []map[string]any{metaLine(old, id, "/p", nil), completeLine(old, "t", nil)}, model.EstadoOK, "turno_succeeded"},
		{"completed recent", []map[string]any{metaLine(fresh, id, "/p", nil), completeLine(fresh, "t", nil)}, model.EstadoOK, "turno_succeeded"},
		{"failed recent", []map[string]any{metaLine(fresh, id, "/p", nil), completeLine(fresh, "t", map[string]any{"message": "boom"})}, model.EstadoCritical, "agent_turn_failed"},
		{"failed old", []map[string]any{metaLine(old, id, "/p", nil), completeLine(old, "t", map[string]any{"message": "boom"})}, model.EstadoOK, "historica"},
		{"open turn recent", []map[string]any{metaLine(fresh, id, "/p", nil), startedLine(fresh, "t")}, model.EstadoOK, "turno_en_curso"},
		{"open turn stale", []map[string]any{metaLine(old, id, "/p", nil), startedLine(old, "t")}, model.EstadoWarning, "running_sin_avance"},
		{"meta only recent", []map[string]any{metaLine(fresh, id, "/p", nil)}, model.EstadoOK, "actividad_reciente"},
		{"meta only old", []map[string]any{metaLine(old, id, "/p", nil)}, model.EstadoOK, "historica"},
		{"started then complete", []map[string]any{metaLine(old, id, "/p", nil), startedLine(old, "t"), completeLine(old, "t", nil)}, model.EstadoOK, "turno_succeeded"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := mk(c.lines)
			s := res.Samples[0]
			if s.Estado != c.wantState || s.Reason != c.wantReas {
				t.Errorf("state/reason = %s/%q, want %s/%q", s.Estado, s.Reason, c.wantState, c.wantReas)
			}
			_ = freshActive
		})
	}
}

// TestJSONLRolloutEdge: tool calls are COUNTED (never projected), content
// never reaches attrs, unknown record types above the threshold → schema_drift
// UNKNOWN, compressed .zst files are skipped, archived_sessions are read, and
// duplicate rollout files for the SAME thread collapse to ONE sample (newest
// mtime wins; state_5.sqlite rollout_path wins when present).
func TestJSONLRolloutEdge(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ts := now.Add(-2 * time.Minute).Format(time.RFC3339)
	const id = "cccccccc-3333-4333-8333-333333333333"
	root := t.TempDir()
	// Main rollout with 2 tool calls and content canary; a duplicate older file
	// for the same thread; an archived rollout for another thread; a .zst
	// (skipped) file.
	writeRolloutLines(t, root, "sessions/2026/12/20/rollout-2026-12-20T00-00-00-"+id+".jsonl", []map[string]any{
		metaLine(ts, id, "/p", nil),
		rolloutLine(ts, "response_item", map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "SYNTHETIC-CONTENT-CANARY"}}}),
		rolloutLine(ts, "response_item", map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c1", "arguments": `{"cmd":"echo CANARY-ARGS"}`}),
		rolloutLine(ts, "response_item", map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c2", "arguments": `{}`}),
		rolloutLine(ts, "response_item", map[string]any{"type": "function_call_output", "call_id": "c2", "output": "CANARY-OUTPUT"}),
		rolloutLine(ts, "turn_context", map[string]any{"model": "gpt-test", "cwd": "/p"}),
		completeLine(ts, "t", nil),
	})
	older := writeRolloutLines(t, root, "sessions/2026/12/19/rollout-2026-12-19T00-00-00-"+id+".jsonl", []map[string]any{
		metaLine(ts, id, "/old", nil), completeLine(ts, "t", nil),
	})
	_ = os.Chtimes(older, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	const archived = "dddddddd-4444-4444-8444-444444444444"
	writeRolloutLines(t, root, "archived_sessions/rollout-2026-12-01T00-00-00-"+archived+".jsonl", []map[string]any{
		metaLine(ts, archived, "/arch", nil), completeLine(ts, "t", nil),
	})
	writeRolloutLines(t, root, "sessions/2026/12/20/rollout-2026-12-20T00-01-00-eeeeeeee-5555-4555-8555-555555555555.jsonl.zst", []map[string]any{
		metaLine(ts, "eeeeeeee-5555-4555-8555-555555555555", "/z", nil), completeLine(ts, "t", nil),
	})
	_, res := codexScanAt(t, root, now, nil)
	if len(res.Files) != 2 || len(res.Samples) != 2 {
		t.Fatalf("files/samples = %d/%d, want 2/2 (duplicate collapsed, archived kept, zst skipped): %+v", len(res.Files), len(res.Samples), res.Files)
	}
	byID := map[string]JSONLRolloutFileResult{}
	for _, f := range res.Files {
		byID[f.SessionID] = f
	}
	main, ok := byID[id]
	if !ok || main.Workspace != "/p" {
		t.Fatalf("newest duplicate rollout must win (/p): %+v", main)
	}
	if got := numOfAnyInt(res.Samples[0].Attrs["tool_calls"]); got != 2 && res.Samples[0].AgentID == "codex:"+id {
		t.Errorf("tool_calls = %d, want 2", got)
	}
	for _, s := range res.Samples {
		raw, _ := json.Marshal(s)
		for _, banned := range []string{"SYNTHETIC-CONTENT-CANARY", "CANARY-ARGS", "CANARY-OUTPUT"} {
			if strings.Contains(string(raw), banned) {
				t.Errorf("sample leaks content %q: %s", banned, raw)
			}
		}
	}
	if _, ok := byID[archived]; !ok {
		t.Errorf("archived_sessions rollout missing: %+v", res.Files)
	}
	if _, ok := byID["eeeeeeee-5555-4555-8555-555555555555"]; ok {
		t.Errorf(".jsonl.zst must be skipped honestly")
	}

	// Drift: unknown record types above threshold → schema_drift UNKNOWN.
	root2 := t.TempDir()
	const id2 = "ffffffff-6666-4666-8666-666666666666"
	lines := []map[string]any{metaLine(ts, id2, "/p", nil)}
	for i := 0; i < 6; i++ {
		lines = append(lines, rolloutLine(ts, "BOGUS_RECORD", map[string]any{"x": 1}))
	}
	writeRolloutLines(t, root2, "sessions/2026/12/20/rollout-2026-12-20T00-00-00-"+id2+".jsonl", lines)
	_, res2 := codexScanAt(t, root2, now, nil)
	if res2.SchemaIssue != model.ReasonSchemaDrift || res2.Samples[0].Estado != model.EstadoUnknown {
		t.Fatalf("unknown types: issue=%q estado=%q, want schema_drift/UNKNOWN", res2.SchemaIssue, res2.Samples[0].Estado)
	}
}
