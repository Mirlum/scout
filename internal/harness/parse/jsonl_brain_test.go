package parse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
)

// antigravitySchemaHashes are the schema hashes (§9.5/A1) of the REAL-SHAPE
// antigravity fixtures (testdata/fixtures/antigravity): the desktop root
// `~/.gemini/antigravity` and the IDE root `~/.gemini/antigravity-ide` have
// DIFFERENT shapes (types and keys per type), both verified against the host's
// real transcripts (2026-12-30). Shape-only (no values), so each fixture's
// hash MATCHES the real host root's hash — the same values are registered in
// daemon.KnownSchemaHashes.
const (
	antigravityDesktopHash = "9b8f729e5334ce7e1119a55641c06f133d79c222d5ecde68f63aa040c86a3a50"
	antigravityIDEHash     = "b49e1a48b5cc94dd4828625d58ebac9f5ec2fb2ee8a6c00c27caa348c20503ae"
)

const (
	antigravityDesktopSessionID = "aaaa1111-2222-3333-4444-555566667777"
	antigravityIDESessionID     = "bbbb1111-2222-3333-4444-555566667777"
)

var (
	antigravityDesktopFxDir = filepath.Join("..", "..", "..", "testdata", "fixtures", "antigravity", "1.0.0-doc")
	antigravityIDEFxDir     = filepath.Join("..", "..", "..", "testdata", "fixtures", "antigravity", "1.0.0-doc-ide")
)

func antigravityScan(t *testing.T, root string, known map[string]struct{}) (*JSONLBrainScan, *JSONLBrainScanResult) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
	}
	m := ms["antigravity"]
	sc, err := NewJSONLBrainScan(*m, Thresholds{ActiveAfter: time.Hour, StaleAfter: 15 * time.Minute})
	if err != nil {
		t.Fatalf("NewJSONLBrainScan: %v", err)
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatalf("redactor: %v", err)
	}
	res, err := sc.Scan(root, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), red, JSONLBrainScanOptions{KnownSchemaHashes: known})
	if err != nil {
		t.Fatalf("Scan %s: %v", root, err)
	}
	return sc, res
}

// TestJSONLBrainGolden verifies the whole pipeline over the real-shape
// fixtures (desktop root + IDE root): one session discovered, tokens summed
// across steps, metrics-only attrs (no content), and the certified schema hash.
func TestJSONLBrainGolden(t *testing.T) {
	cases := []struct {
		name          string
		dir           string
		hash          string
		sessionID     string
		wantTokens    *int64
		wantInput     int64
		wantOutput    int64
		wantCache     int64
		wantTurns     int64
		wantTools     int64
		wantTitle     string
		wantWorkspace string
		wantModel     string
	}{
		{
			name: "desktop", dir: antigravityDesktopFxDir, hash: antigravityDesktopHash,
			sessionID: antigravityDesktopSessionID, wantTokens: ptrInt64(205),
			wantInput: 135, wantOutput: 70, wantCache: 18, wantTurns: 8, wantTools: 3,
			wantTitle: "Synthetic Desktop Session", wantWorkspace: "C:/Users/demo/SyntheticProject",
			wantModel: "gemini-test-flash",
		},
		{
			// The IDE transcript carries NO token keys (real shape): tokens are
			// absent, not zero-valued in attrs. No conversation .db → model
			// stays unknown (honest; the newer empty-slug row is ignored).
			name: "ide", dir: antigravityIDEFxDir, hash: antigravityIDEHash,
			sessionID: antigravityIDESessionID, wantTokens: nil,
			wantTurns: 7, wantTools: 1,
			wantTitle: "Synthetic IDE Session", wantWorkspace: "/home/demo/synthetic-ide",
			wantModel: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			known := map[string]struct{}{tc.hash: {}}
			_, res := antigravityScan(t, tc.dir, known)
			if len(res.Files) != 1 || len(res.Samples) != 1 || len(res.Agents) != 1 {
				t.Fatalf("files/samples/agents = %d/%d/%d, want 1/1/1", len(res.Files), len(res.Samples), len(res.Agents))
			}
			if res.SchemaHash != tc.hash {
				t.Fatalf("schema_hash = %q, want %q (shape changed: regenerate)", res.SchemaHash, tc.hash)
			}
			if !res.SchemaKnown || res.SchemaIssue != "" {
				t.Fatalf("schema_known=%v issue=%v (hash must be certified)", res.SchemaKnown, res.SchemaIssue)
			}

			s := res.Samples[0]
			if s.AgentID != "antigravity:"+tc.sessionID {
				t.Fatalf("agent_id = %q", s.AgentID)
			}
			if s.Estado != model.EstadoOK {
				t.Fatalf("estado = %q, want OK", s.Estado)
			}
			if s.Confidence != model.ConfidenceMeasured {
				t.Fatalf("confidence = %q, want measured", s.Confidence)
			}
			if s.Model != tc.wantModel {
				t.Fatalf("model = %q, want %q", s.Model, tc.wantModel)
			}
			if _, leaked := s.Attrs["model"]; leaked {
				t.Fatalf("attrs carries model (belongs in samples.model only)")
			}
			fr := res.Files[0]
			if fr.Title != tc.wantTitle {
				t.Errorf("title = %q, want %q", fr.Title, tc.wantTitle)
			}
			if fr.Workspace != tc.wantWorkspace {
				t.Errorf("workspace = %q, want %q", fr.Workspace, tc.wantWorkspace)
			}
			if fr.Model != tc.wantModel {
				t.Errorf("file model = %q, want %q", fr.Model, tc.wantModel)
			}
			if tc.wantTokens == nil {
				if s.Tokens != nil {
					t.Fatalf("tokens = %d, want nil (no token keys in the IDE transcript)", *s.Tokens)
				}
				if _, ok := s.Attrs["tokens_input"]; ok {
					t.Fatalf("attrs carries tokens_input without token keys: %v", s.Attrs["tokens_input"])
				}
				if _, ok := s.Attrs["tokens_output"]; ok {
					t.Fatalf("attrs carries tokens_output without token keys: %v", s.Attrs["tokens_output"])
				}
				if _, ok := s.Attrs["tokens_cache_read"]; ok {
					t.Fatalf("attrs carries tokens_cache_read without token keys: %v", s.Attrs["tokens_cache_read"])
				}
			} else {
				if s.Tokens == nil || *s.Tokens != *tc.wantTokens {
					t.Fatalf("tokens = %v, want %d", s.Tokens, *tc.wantTokens)
				}
				check := func(k string, want int64) {
					if got := numOfAnyInt(s.Attrs[k]); got != want {
						t.Errorf("attrs[%s] = %d, want %d", k, got, want)
					}
				}
				check("tokens_input", tc.wantInput)
				check("tokens_output", tc.wantOutput)
				check("tokens_cache_read", tc.wantCache)
			}
			checkInt := func(k string, want int64) {
				if got := numOfAnyInt(s.Attrs[k]); got != want {
					t.Errorf("attrs[%s] = %d, want %d", k, got, want)
				}
			}
			checkInt("turns", tc.wantTurns)
			checkInt("tool_calls", tc.wantTools)
			if got, _ := s.Attrs["session_id"].(string); got != tc.sessionID {
				t.Errorf("session_id = %q, want %q", got, tc.sessionID)
			}
			// Privacy (§6.2): content/thinking/tool args NEVER cross the boundary.
			// ("tool_calls" IS present — as an integer COUNT, not content.)
			for _, banned := range []string{"content", "thinking", "args", "message"} {
				if _, ok := s.Attrs[banned]; ok {
					t.Errorf("attrs carries content-ish key %q — §6.2 boundary violated", banned)
				}
			}
		})
	}
}

// TestJSONLBrainSubagents verifies the empirical Antigravity parent→child
// link (parent brain dir `.system_generated/subagents/<child-uuid>.json`
// with `conversationId`): the child session stays its own sample/agent but is
// nested under its verified parent (`ParentAgentID` + attrs), while a dangling
// link file with no child session is ignored (never invents an agent).
func TestJSONLBrainSubagents(t *testing.T) {
	const parentID = "aaaa1111-2222-3333-4444-555566667777"
	const childID = "cccc1111-2222-3333-4444-555566667777"
	dir := filepath.Join("..", "..", "..", "testdata", "fixtures", "antigravity", "1.0.0-subagents")
	known := map[string]struct{}{antigravityDesktopHash: {}}
	_, res := antigravityScan(t, dir, known)

	if len(res.Files) != 2 || len(res.Samples) != 2 || len(res.Agents) != 2 {
		t.Fatalf("files/samples/agents = %d/%d/%d, want 2/2/2 (parent + child; dangling ignored)",
			len(res.Files), len(res.Samples), len(res.Agents))
	}
	if res.SchemaHash != antigravityDesktopHash {
		t.Fatalf("schema_hash = %q, want desktop hash %q", res.SchemaHash, antigravityDesktopHash)
	}

	parentAgentID := "antigravity:" + parentID
	childAgentID := "antigravity:" + childID
	byID := map[string]int{}
	for i, ag := range res.Agents {
		byID[ag.AgentID] = i
	}
	pi, ok := byID[parentAgentID]
	if !ok {
		t.Fatalf("parent %q missing from Agents: %+v", parentAgentID, res.Agents)
	}
	ci, ok := byID[childAgentID]
	if !ok {
		t.Fatalf("child %q missing from Agents: %+v", childAgentID, res.Agents)
	}
	if res.Agents[pi].ParentAgentID != "" {
		t.Errorf("parent parent_agent_id = %q, want empty (root)", res.Agents[pi].ParentAgentID)
	}
	if res.Files[pi].ParentAgentID != "" {
		t.Errorf("parent file parent_agent_id = %q, want empty", res.Files[pi].ParentAgentID)
	}
	if _, has := res.Samples[pi].Attrs["parent_agent_id"]; has {
		t.Errorf("parent attrs unexpectedly carries parent_agent_id")
	}
	if res.Agents[ci].ParentAgentID != parentAgentID {
		t.Errorf("child agent parent_agent_id = %q, want %q", res.Agents[ci].ParentAgentID, parentAgentID)
	}
	if res.Files[ci].ParentAgentID != parentAgentID {
		t.Errorf("child file parent_agent_id = %q, want %q", res.Files[ci].ParentAgentID, parentAgentID)
	}
	if got, _ := res.Samples[ci].Attrs["parent_agent_id"].(string); got != parentAgentID {
		t.Errorf("child sample attrs parent_agent_id = %q, want %q", got, parentAgentID)
	}
	// v1.19: the child's LOCAL-ONLY display name comes from the link
	// descriptor (role preferred over typeName); the parent has none. It
	// travels in the file result ONLY (the daemon persists it to
	// agent_locations.subagent) — never in samples/attrs.
	if res.Files[ci].Subagent != "synthetic subagent role" {
		t.Errorf("child file subagent = %q, want the descriptor role %q", res.Files[ci].Subagent, "synthetic subagent role")
	}
	if res.Files[pi].Subagent != "" {
		t.Errorf("parent file subagent = %q, want empty (not a subagent)", res.Files[pi].Subagent)
	}
	// Privacy (§6.2): the link record's descriptor/state are NEVER projected.
	for _, banned := range []string{"subagentDescriptor", "role", "typeName", "state", "workspaceUris", "subagent"} {
		if _, leak := res.Samples[ci].Attrs[banned]; leak {
			t.Errorf("child attrs leaks link-record field %q", banned)
		}
	}
	// The child keeps its own identity/sample (not folded into the parent).
	if got, _ := res.Samples[ci].Attrs["session_id"].(string); got != childID {
		t.Errorf("child session_id = %q, want %q", got, childID)
	}
	// v1.19 state derivation from the REAL transcript fields: the child's
	// transcript ends with a completed final MODEL PLANNER_RESPONSE DONE with
	// no tool_calls → OK/turno_succeeded (the host's finished subagent shape).
	// The parent fixture still ends on a tool step (VIEW_FILE) → NOT a
	// confirmed completed turn → honest fallback historica (never invented).
	if res.Samples[ci].Estado != model.EstadoOK || res.Samples[ci].Reason != "turno_succeeded" {
		t.Errorf("child state/reason = %s/%q, want OK/turno_succeeded", res.Samples[ci].Estado, res.Samples[ci].Reason)
	}
	if res.Samples[pi].Estado != model.EstadoOK || res.Samples[pi].Reason != "historica" {
		t.Errorf("parent state/reason = %s/%q, want OK/historica (last step is a tool step)", res.Samples[pi].Estado, res.Samples[pi].Reason)
	}
}

// TestJSONLBrainTurnState: OK reasons use the transcript's REAL final-step
// fields (verified host shape, 2026-12-30): only a MODEL PLANNER_RESPONSE
// DONE with NO tool_calls is a confirmed completed turn (turno_succeeded).
// Anything else (pending tool_calls, a tool step, the user's prompt without
// reply, a non-DONE status) is NOT invented as success: fresh → the existing
// actividad_reciente, stale → historica.
func TestJSONLBrainTurnState(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	freshTS := now.Add(-2 * time.Minute).Format(time.RFC3339)
	oldTS := now.Add(-48 * time.Hour).Format(time.RFC3339)
	type tc struct {
		name      string
		lines     []string
		wantState model.Estado
		wantReas  string
	}
	cases := []tc{
		{
			name: "completed final response",
			lines: []string{
				`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + oldTS + `","content":"x"}`,
				`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + oldTS + `","content":"final answer"}`,
			},
			wantState: model.EstadoOK, wantReas: "turno_succeeded",
		},
		{
			name: "completed final response (recent)",
			lines: []string{
				`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + freshTS + `","content":"final answer"}`,
			},
			wantState: model.EstadoOK, wantReas: "turno_succeeded",
		},
		{
			name: "planner response with pending tool_calls is not a completed turn",
			lines: []string{
				`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + freshTS + `","content":"calling tool","tool_calls":[{"name":"read","args":{}}]}`,
			},
			wantState: model.EstadoOK, wantReas: "actividad_reciente",
		},
		{
			name: "planner response with pending tool_calls (stale)",
			lines: []string{
				`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + oldTS + `","content":"calling tool","tool_calls":[{"name":"read","args":{}}]}`,
			},
			wantState: model.EstadoOK, wantReas: "historica",
		},
		{
			name: "final step is a tool step (stale)",
			lines: []string{
				`{"step_index":0,"source":"MODEL","type":"VIEW_FILE","status":"DONE","created_at":"` + oldTS + `","content":"view"}`,
			},
			wantState: model.EstadoOK, wantReas: "historica",
		},
		{
			name: "final step is the user prompt with no reply (stale)",
			lines: []string{
				`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + oldTS + `","content":"x"}`,
			},
			wantState: model.EstadoOK, wantReas: "historica",
		},
		{
			name: "planner response with non-DONE status is not succeeded",
			lines: []string{
				`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","created_at":"` + oldTS + `","content":"x"}`,
			},
			wantState: model.EstadoOK, wantReas: "historica",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			const id = "aaaa1111-2222-3333-4444-555566667777"
			p := filepath.Join(root, "brain", id, ".system_generated", "logs", "transcript.jsonl")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(strings.Join(c.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, res := antigravityScan(t, root, nil)
			if len(res.Samples) != 1 {
				t.Fatalf("samples = %d, want 1", len(res.Samples))
			}
			if got := res.Samples[0]; got.Estado != c.wantState || got.Reason != c.wantReas {
				t.Errorf("state/reason = %s/%q, want %s/%q", got.Estado, got.Reason, c.wantState, c.wantReas)
			}
		})
	}
}

// TestJSONLBrainSubagentLinksEdge: only verified, unique, in-root links are
// resolved. Self-references, malformed records, dangling children, and
// conflicting parents stay root; duplicate records from the SAME parent are
// one claim (and still resolve).
func TestJSONLBrainSubagentLinksEdge(t *testing.T) {
	const (
		parent1 = "11111111-1111-4111-8111-111111111111"
		parent2 = "22222222-2222-4222-8222-222222222222"
		ambig   = "33333333-3333-4333-8333-333333333333"
		dup     = "44444444-4444-4444-8444-444444444444"
		missing = "55555555-5555-4555-8555-555555555555"
	)
	root := t.TempDir()
	line := `{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-08T09:12:46Z","content":"x","thinking":"","input_tokens":10,"output_tokens":5,"cache_read_tokens":0,"tool_calls":[],"truncated_fields":[]}` + "\n"
	writeSession := func(id string) {
		p := filepath.Join(root, "brain", id, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRef := func(parent, name, content string) {
		dir := filepath.Join(root, "brain", parent, ".system_generated", "subagents")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{parent1, parent2, ambig, dup} {
		writeSession(id)
	}
	// Ambiguous: two DIFFERENT parents claim the same child.
	writeRef(parent1, ambig+".json", `{"conversationId":"`+ambig+`"}`)
	writeRef(parent2, "claim-a.json", `{"conversationId":"`+ambig+`"}`)
	// Duplicate claims from the SAME parent → one claim, resolves. The first
	// record (sorted) carries NO descriptor and the second a typeName-only
	// one: the display name is the first NON-EMPTY (typeName fallback).
	writeRef(parent1, "dup-copy.json", `{"conversationId":"`+dup+`"}`)
	writeRef(parent1, dup+".json", `{"conversationId":"`+dup+`","subagentDescriptor":{"typeName":"synthetic-dup-type"}}`)
	// Invalid / ignored records under parent1.
	writeRef(parent1, "self.json", `{"conversationId":"`+parent1+`"}`)
	writeRef(parent1, "dangling.json", `{"conversationId":"`+missing+`"}`)
	writeRef(parent1, "malformed.json", `{`)

	_, res := antigravityScan(t, root, nil)
	if len(res.Agents) != 4 || len(res.Files) != 4 || len(res.Samples) != 4 {
		t.Fatalf("files/samples/agents = %d/%d/%d, want 4/4/4", len(res.Files), len(res.Samples), len(res.Agents))
	}
	wantParent := map[string]string{
		"antigravity:" + parent1: "",
		"antigravity:" + parent2: "",
		"antigravity:" + ambig:   "", // conflicting parents → unresolved root
		"antigravity:" + dup:     "antigravity:" + parent1,
	}
	// v1.19: the LOCAL-ONLY display name rides ONLY with a RESOLVED link
	// (and the typeName fallback when role is absent); unresolved roots and
	// parents never carry one.
	wantSub := map[string]string{
		"antigravity:" + parent1: "",
		"antigravity:" + parent2: "",
		"antigravity:" + ambig:   "",
		"antigravity:" + dup:     "synthetic-dup-type",
	}
	for i, ag := range res.Agents {
		if want, ok := wantParent[ag.AgentID]; !ok {
			t.Fatalf("unexpected agent %q", ag.AgentID)
		} else if ag.ParentAgentID != want {
			t.Errorf("%s parent_agent_id = %q, want %q", ag.AgentID, ag.ParentAgentID, want)
		}
		if res.Files[i].ParentAgentID != ag.ParentAgentID {
			t.Errorf("%s file parent_agent_id = %q, agent = %q", ag.AgentID, res.Files[i].ParentAgentID, ag.ParentAgentID)
		}
		if want := wantSub[ag.AgentID]; res.Files[i].Subagent != want {
			t.Errorf("%s file subagent = %q, want %q", ag.AgentID, res.Files[i].Subagent, want)
		}
		got, has := res.Samples[i].Attrs["parent_agent_id"].(string)
		if wantParent[ag.AgentID] == "" {
			if has {
				t.Errorf("%s attrs unexpectedly carries parent_agent_id=%q", ag.AgentID, got)
			}
		} else if !has || got != wantParent[ag.AgentID] {
			t.Errorf("%s attrs parent_agent_id = %q (present=%v), want %q", ag.AgentID, got, has, wantParent[ag.AgentID])
		}
	}
}

// TestJSONLBrainDrift: an unrecognized role (source) above the threshold →
// UNKNOWN schema_drift (the mechanical drift gate, §9.5).
func TestJSONLBrainDrift(t *testing.T) {
	root := t.TempDir()
	transcript := filepath.Join(root, "brain", antigravityDesktopSessionID, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":0,"source":"BOGUS_ROLE","type":"GENERIC","status":"DONE","created_at":"2026-11-08T09:12:44Z","content":"x"}` + "\n"
	if err := os.WriteFile(transcript, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	_, res := antigravityScan(t, root, nil)
	if len(res.Samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(res.Samples))
	}
	if res.SchemaIssue != model.ReasonSchemaDrift {
		t.Fatalf("schema issue = %q, want %q", res.SchemaIssue, model.ReasonSchemaDrift)
	}
	if res.Samples[0].Estado != model.EstadoUnknown {
		t.Fatalf("estado = %q, want UNKNOWN (drift)", res.Samples[0].Estado)
	}
}

// TestFileURIToPath: workspace URIs decode to local paths (percent-escapes,
// Windows drive form, Unix absolute path, non-file rejected).
func TestFileURIToPath(t *testing.T) {
	cases := map[string]string{
		"file:///c:/Users/demo/My%20Project": "C:/Users/demo/My Project",
		"file:///C:/work/x":                  "C:/work/x",
		"file:///home/demo/proj":             "/home/demo/proj",
		"https://example.com/x":              "",
		"":                                   "",
	}
	for in, want := range cases {
		if got := fileURIToPath(in); got != want {
			t.Errorf("fileURIToPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func ptrInt64(v int64) *int64 { return &v }

// numOfAnyInt reads an int64 from an attrs value (both int64 and float64
// travel through JSON).
func numOfAnyInt(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case float64:
		return int64(t)
	}
	return 0
}
