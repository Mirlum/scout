package parse

// Contract tests for the jsonl_line_schema strategy for claude-code
// (§9.1/§9.2/§9.3 v1.5, §12 step 7). The fixtures are DOCUMENTARY (ORD v1.3:
// the host does NOT have claude-code) → `schema_unverified` until a real
// capture:
//
//   - Golden tests per fixture (state + confidence + flags), regenerable
//     with SCOUT_GOLDEN_UPDATE=1 (repo pattern, §9.1).
//   - H1 (CRITICAL): usage dedup by message.id — the key assertion:
//     N lines from the same turn → tokens counted ONCE, LAST value wins.
//   - R13a/R13: offset streaming with a continuing cursor (large file
//     processed in parts, concurrent append with a truncated last line,
//     resume REOPENS the file days later).
//   - D1 (§9.2): JSONL canary — malformed line with a secret → offset+hash,
//     NEVER the raw line; sweep of the output, buffer, and "log".
//   - H2: subagents linked through toolUseResult.agentId; absence = data.
//   - H6d: non-transcripts tolerated without raising an alarm.
//   - A1/§9.5: schema_unverified (hash without a fixture) and hash stability.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
)

// fxDocDir: documentary claude-code fixtures from this package.
var fxDocDir = filepath.Join("..", "..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc")

// stateLookup adapts a map of accumulated states to the CALLBACK form of
// JSONLScanOptions.States (the parser asks for a state only when it needs
// it — §9.4).
func stateLookup(states map[string]*JSONLSourceState) func(string) *JSONLSourceState {
	return func(rel string) *JSONLSourceState { return states[rel] }
}

// frozen golden now (2026-12-01T02:00:00Z real) and activity threshold
// (90 s, §2.1): the resume fixture has its second segment 30 s earlier.
const (
	goldenNowMS         = int64(1796090400000)
	goldenActiveAfterMS = int64(90 * 1000)
)

type ccExpectedCheck struct {
	TokensInput         int64  `json:"tokens_input"`
	TokensOutput        int64  `json:"tokens_output"`
	TokensCacheRead     int64  `json:"tokens_cache_read"`
	TokensCacheCreation int64  `json:"tokens_cache_creation"`
	Turns               int64  `json:"turns"`
	ToolCalls           int64  `json:"tool_calls"`
	ParentAgentID       string `json:"parent_agent_id"`
	IsSidechain         bool   `json:"is_sidechain"`
}

type ccExpectedFlags struct {
	Truncated    bool  `json:"truncated"`
	UnknownLines int64 `json:"unknown_lines"`
	ParseErrors  int64 `json:"parse_errors"`
}

type ccExpectedSource struct {
	AgentID    string          `json:"agent_id"`
	Estado     string          `json:"estado"`
	Reason     string          `json:"reason"`
	Confidence string          `json:"confidence"`
	Model      string          `json:"model"`
	Tokens     *int64          `json:"tokens"`
	Check      ccExpectedCheck `json:"check"`
	Flags      ccExpectedFlags `json:"flags"`
}

type ccExpectedFile struct {
	Doc            string             `json:"doc"`
	FixtureVersion string             `json:"fixture_version"`
	Generated      string             `json:"generated"`
	NowMS          int64              `json:"now_ms"`
	ActiveAfterMS  int64              `json:"active_after_ms"`
	SchemaHash     string             `json:"schema_hash"`
	Tolerated      []string           `json:"tolerated,omitempty"`
	Sources        []ccExpectedSource `json:"sources"`
}

// jsonlScanDir is the golden pipeline: embedded manifest → strategy →
// redact → samples, over an arbitrary project directory with the given opts.
func jsonlScanDir(t *testing.T, dir string, opts JSONLScanOptions, nowMS int64) (*JSONLScan, *JSONLScanResult) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
	}
	sc, err := NewJSONLScan(*ms["claude-code"], Thresholds{
		ActiveAfter: time.Duration(goldenActiveAfterMS) * time.Millisecond,
		StaleAfter:  15 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewJSONLScan: %v", err)
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(ms["claude-code"].Allow, ms["claude-code"].Hash, key)
	if err != nil {
		t.Fatalf("redactor: %v", err)
	}
	res, err := sc.Scan(dir, time.UnixMilli(nowMS), red, opts)
	if err != nil {
		t.Fatalf("Scan %s: %v", dir, err)
	}
	return sc, res
}

// scanJSONLFixture: golden pipeline over a case with the expected data loaded
// and KnownSchemaHashes auto-filled with the fixture's hash (as for opencode).
func scanJSONLFixture(t *testing.T, casename string, opts JSONLScanOptions) (*JSONLScan, *JSONLScanResult, *ccExpectedFile) {
	t.Helper()
	dir := filepath.Join(fxDocDir, casename)
	expRaw, err := os.ReadFile(filepath.Join(dir, "manifest-expected.json"))
	if err != nil {
		t.Fatalf("missing golden for %s: %v", casename, err)
	}
	var exp ccExpectedFile
	if err := json.Unmarshal(expRaw, &exp); err != nil {
		t.Fatalf("invalid golden %s: %v", casename, err)
	}
	if opts.KnownSchemaHashes == nil {
		opts.KnownSchemaHashes = map[string]struct{}{exp.SchemaHash: {}}
	}
	_, res := jsonlScanDir(t, dir, opts, exp.NowMS)
	return nil, res, &exp
}

// TestGoldenClaudeCode (§9.2): fixture → complete pipeline → manifest-expected
// (state + confidence + flags). The fixtures are DOCUMENTARY (ORD v1.3):
// the hash registered here validates the MECHANISM; the real wiring only
// registers hashes from real captures → `doctor` reports schema_unverified
// until then (TestJSONLHonestoUnverified, §9.3 honest note).
func TestGoldenClaudeCode(t *testing.T) {
	for _, casename := range []string{"base", "h1-dedup", "h2-subagents", "h2-sessionid-ajeno", "r13-robustez", "resume"} {
		t.Run(casename, func(t *testing.T) {
			_, res, exp := scanJSONLFixture(t, casename, JSONLScanOptions{})
			if len(exp.Sources) == 0 {
				t.Fatal("golden without sources (vacuous fixture)")
			}
			if len(res.Samples) != len(exp.Sources) {
				t.Fatalf("samples = %d, golden expects %d", len(res.Samples), len(exp.Sources))
			}
			if res.SchemaHash != exp.SchemaHash {
				t.Fatalf("schema_hash = %q, golden %q (the fixture's shape changed: regenerate with SCOUT_GOLDEN_UPDATE=1)", res.SchemaHash, exp.SchemaHash)
			}
			if !res.SchemaKnown || res.SchemaIssue != "" {
				t.Fatalf("schema_known=%v issue=%v (fixture's hash registered: must validate)", res.SchemaKnown, res.SchemaIssue)
			}
			if res.SourceUnreadable {
				t.Fatalf("unexpected unreadable source: %s", res.UnreadableDetail)
			}
			for i, es := range exp.Sources {
				s := res.Samples[i]
				fr := res.Files[i]
				if s.AgentID != es.AgentID {
					t.Errorf("source %d agent_id = %q, golden %q", i, s.AgentID, es.AgentID)
				}
				if string(s.Estado) != es.Estado || s.Reason != es.Reason {
					t.Errorf("source %d (%s) state = %s/%q, golden %s/%q", i, s.AgentID, s.Estado, s.Reason, es.Estado, es.Reason)
				}
				if string(s.Confidence) != es.Confidence {
					t.Errorf("source %d confidence = %q, golden %q (tokens read directly from the transcript)", i, s.Confidence, es.Confidence)
				}
				if s.Model != es.Model {
					t.Errorf("source %d model = %q, golden %q (H3: message.model)", i, s.Model, es.Model)
				}
				if !equalPtrInt64(s.Tokens, es.Tokens) {
					t.Errorf("source %d tokens = %v, golden %v (H1: dedup by message.id)", i, deref(s.Tokens), deref(es.Tokens))
				}
				if err := checkAttrNum(s.Attrs, "tokens_input", float64(es.Check.TokensInput)); err != nil {
					t.Errorf("source %d: %v", i, err)
				}
				if err := checkAttrNum(s.Attrs, "tokens_output", float64(es.Check.TokensOutput)); err != nil {
					t.Errorf("source %d: %v", i, err)
				}
				if err := checkAttrNum(s.Attrs, "tokens_cache_read", float64(es.Check.TokensCacheRead)); err != nil {
					t.Errorf("source %d: %v", i, err)
				}
				if err := checkAttrNum(s.Attrs, "tokens_cache_creation", float64(es.Check.TokensCacheCreation)); err != nil {
					t.Errorf("source %d: %v", i, err)
				}
				if err := checkAttrNum(s.Attrs, "turns", float64(es.Check.Turns)); err != nil {
					t.Errorf("source %d: %v", i, err)
				}
				if err := checkAttrNum(s.Attrs, "tool_calls", float64(es.Check.ToolCalls)); err != nil {
					t.Errorf("source %d: %v", i, err)
				}
				if got, _ := s.Attrs["parent_agent_id"].(string); got != es.Check.ParentAgentID {
					t.Errorf("source %d parent_agent_id = %q, golden %q (H2: toolUseResult.agentId)", i, got, es.Check.ParentAgentID)
				}
				if got, _ := s.Attrs["is_sidechain"].(bool); got != es.Check.IsSidechain {
					t.Errorf("source %d is_sidechain = %v, golden %v (H2)", i, got, es.Check.IsSidechain)
				}
				// Flags R13/H5.
				if fr.Truncated != es.Flags.Truncated {
					t.Errorf("source %d truncated = %v, golden %v (R13d)", i, fr.Truncated, es.Flags.Truncated)
				}
				if int64(fr.UnknownLines) != es.Flags.UnknownLines {
					t.Errorf("source %d unknown_lines = %d, golden %d (H5)", i, fr.UnknownLines, es.Flags.UnknownLines)
				}
				if int64(len(fr.ParseErrors)) != es.Flags.ParseErrors {
					t.Errorf("source %d parse_errors = %d, golden %d (D1)", i, len(fr.ParseErrors), es.Flags.ParseErrors)
				}
				// §6.2: never paths or content in attrs.
				for k, v := range s.Attrs {
					sv := fmt.Sprint(v)
					if strings.Contains(sv, "C:/Users") || strings.Contains(sv, "/home/dev") || strings.Contains(sv, "<REDACTADO>") {
						t.Errorf("source %d attr %s = %q: path/content in attrs (hash expected, H4/§6.2)", i, k, sv)
					}
				}
			}
			// AgentRecord: local HMAC project_hash present (H4: from cwd).
			for _, a := range res.Agents {
				if a.ProjectHash == "" || len(a.ProjectHash) != 32 {
					t.Errorf("agent %s: project_hash empty or not hex32 (H4: HMAC of the cwd)", a.AgentID)
				}
			}
			// Cursors: final offset per source (R13a, step 4).
			if len(res.Cursors) != len(res.Files) {
				t.Errorf("cursors = %d, files = %d (cursor per source, R13a)", len(res.Cursors), len(res.Files))
			}
		})
	}
}

// TestGoldenRegenerableJSONL regenerates the goldens with SCOUT_GOLDEN_UPDATE=1.
func TestGoldenRegenerableJSONL(t *testing.T) {
	if os.Getenv("SCOUT_GOLDEN_UPDATE") != "1" {
		t.Skip("manual regeneration: SCOUT_GOLDEN_UPDATE=1")
	}
	for _, casename := range []string{"base", "h1-dedup", "h2-subagents", "h2-sessionid-ajeno", "r13-robustez", "resume"} {
		dir := filepath.Join(fxDocDir, casename)
		// First pass: discovers the hash of the observed shape (documentary).
		_, first := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
		// Second pass with the hash registered: states without UNKNOWN (the
		// golden validates the mechanism; the honest case is
		// TestJSONLHonestoUnverified).
		known := map[string]struct{}{first.SchemaHash: {}}
		_, res := jsonlScanDir(t, dir, JSONLScanOptions{KnownSchemaHashes: known}, goldenNowMS)
		out := ccExpectedFile{
			Doc:            "Golden claude-code DOCUMENTAL (§9.1/§9.2): muestras esperadas del pipeline parser→redact→aggregate. Fixtures derivados de análisis documental (host sin claude-code, ORD v1.3): el hash registrado valida el MECANISMO; en producción solo se registran hashes de captura real (schema_unverified hasta entonces). REGENERADO con SCOUT_GOLDEN_UPDATE=1.",
			FixtureVersion: "0.0.0-doc",
			Generated:      "SCOUT_GOLDEN_UPDATE=1",
			NowMS:          goldenNowMS,
			ActiveAfterMS:  goldenActiveAfterMS,
			SchemaHash:     res.SchemaHash,
			Tolerated:      res.Tolerated,
		}
		for i, s := range res.Samples {
			total := int64(0)
			if s.Tokens != nil {
				total = *s.Tokens
			}
			fr := res.Files[i]
			es := ccExpectedSource{
				AgentID: s.AgentID, Estado: string(s.Estado), Reason: s.Reason,
				Confidence: string(s.Confidence), Model: s.Model, Tokens: &total,
				Check: ccExpectedCheck{
					ParentAgentID: strAttr(s.Attrs, "parent_agent_id"),
					IsSidechain:   boolAttr(s.Attrs, "is_sidechain"),
				},
				Flags: ccExpectedFlags{
					Truncated:    fr.Truncated,
					UnknownLines: int64(fr.UnknownLines),
					ParseErrors:  int64(len(fr.ParseErrors)),
				},
			}
			es.Check.TokensInput = int64(numAttr(s.Attrs, "tokens_input"))
			es.Check.TokensOutput = int64(numAttr(s.Attrs, "tokens_output"))
			es.Check.TokensCacheRead = int64(numAttr(s.Attrs, "tokens_cache_read"))
			es.Check.TokensCacheCreation = int64(numAttr(s.Attrs, "tokens_cache_creation"))
			es.Check.Turns = int64(numAttr(s.Attrs, "turns"))
			es.Check.ToolCalls = int64(numAttr(s.Attrs, "tool_calls"))
			out.Sources = append(out.Sources, es)
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "manifest-expected.json")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// --- H1 (CRITICAL): usage dedup by message.id (§9.2, §3.1 a) ---

// TestH1DedupTokens is the key assertion: N assistant lines from the SAME
// turn (same message.id) → tokens counted ONCE, using the LAST value seen.
// The naive sum multiplies by the number of blocks (an order-of-magnitude
// error, H1).
func TestH1DedupTokens(t *testing.T) {
	_, res, _ := scanJSONLFixture(t, "h1-dedup", JSONLScanOptions{})
	if len(res.Samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(res.Samples))
	}
	s := res.Samples[0]
	// Naive (prohibited): in 100+200+300=600, out 10+20+30=60 → 660.
	// DEDUP (H1, last value wins): in 300 + out 30 = 330.
	if s.Tokens == nil || *s.Tokens != 330 {
		t.Fatalf("tokens = %v, want 330 — the naive sum (660) inflates by the number of blocks (CRITICAL H1)", deref(s.Tokens))
	}
	if got := int64(numAttr(s.Attrs, "tokens_input")); got != 300 {
		t.Errorf("tokens_input = %d, want 300 (LAST value of the 3 lines with the same message.id)", got)
	}
	if got := int64(numAttr(s.Attrs, "tokens_output")); got != 30 {
		t.Errorf("tokens_output = %d, want 30", got)
	}
	if got := int64(numAttr(s.Attrs, "tokens_cache_read")); got != 7 {
		t.Errorf("tokens_cache_read = %d, want 7 (last value)", got)
	}
	if got := int64(numAttr(s.Attrs, "tokens_cache_creation")); got != 3 {
		t.Errorf("tokens_cache_creation = %d, want 3", got)
	}
	if got := int64(numAttr(s.Attrs, "turns")); got != 1 {
		t.Errorf("turns = %d, want 1 (one API turn = N lines)", got)
	}

	// base: 4 assistant lines (3 from turn msg_01 + 1 from msg_02) → 2
	// turns; tokens = deduplicated (275), NOT the naive sum (605).
	_, resBase, _ := scanJSONLFixture(t, "base", JSONLScanOptions{})
	sb := resBase.Samples[0]
	if got := int64(numAttr(sb.Attrs, "turns")); got != 2 {
		t.Errorf("base turns = %d, want 2 (3 lines of the same message.id deduplicated)", got)
	}
	if sb.Tokens == nil || *sb.Tokens != 275 {
		t.Errorf("base tokens = %v, want 275 (dedup) — naive would give 605", deref(sb.Tokens))
	}
	if got := int64(numAttr(sb.Attrs, "tool_calls")); got != 2 {
		t.Errorf("base tool_calls = %d, want 2 (tool_use blocks; count only, §6.2)", got)
	}
}

// --- R13a/R13: offset streaming + truncated + resume (cursor continues) ---

func TestStreamingOffsetCursor(t *testing.T) {
	dir := t.TempDir()
	fuente := "7a1b2c3d-1111-4a1b-8c2d-3e4f5a6b7c8d.jsonl"
	sessionUUID := "7a1b2c3d-1111-4a1b-8c2d-3e4f5a6b7c8d"
	path := filepath.Join(dir, fuente)

	writeSeg := func(lines []map[string]any, truncatedTail string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, ln := range lines {
			b, _ := json.Marshal(ln)
			if _, err := f.Write(append(b, '\n')); err != nil {
				t.Fatal(err)
			}
		}
		if truncatedTail != "" {
			if _, err := f.WriteString(truncatedTail); err != nil { // WITHOUT \n (truncated)
				t.Fatal(err)
			}
		}
	}
	turn := func(id string, in, out int64, big bool) []map[string]any {
		text := fmt.Sprintf("turno %s", id)
		if big {
			text = strings.Repeat("PADDING_DELTA_", 40000) // ~560 KB: normal giant line (R13a)
		}
		assist := map[string]any{
			"type": "assistant", "sessionId": sessionUUID, "isSidechain": false,
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-5", "id": id,
				"content": []any{map[string]any{"type": "text", "text": text}},
				"usage":   mkUsage(in, out, 10, 5),
			},
		}
		user := map[string]any{
			"type": "user", "sessionId": sessionUUID, "isSidechain": false,
			"message": map[string]any{"role": "user", "content": "siguiente"},
		}
		return []map[string]any{assist, user}
	}

	// Pass 1: two turns.
	writeSeg(turn("t1", 100, 10, false), "")
	writeSeg(turn("t2", 200, 20, false), "")
	_, p1 := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if len(p1.Samples) != 1 || p1.Samples[0].Tokens == nil || *p1.Samples[0].Tokens != 330 {
		t.Fatalf("pass 1: tokens = %v, want 330", deref(p1.Samples[0].Tokens))
	}
	cursor1 := p1.Cursors[fuente]
	state1 := p1.States[fuente]

	// Concurrent append: one more turn (GIANT LINE, R13a) + last line
	// TRUNCATED (without a terminator).
	truncada := `{"type":"assistant","message":{"id":"t4","usage":{"input_tokens":999`
	writeSeg(turn("t3", 50, 5, true), truncada)
	_, p2 := jsonlScanDir(t, dir, JSONLScanOptions{Cursors: map[string]int64{fuente: cursor1}, States: stateLookup(map[string]*JSONLSourceState{fuente: state1})}, goldenNowMS)
	fr2 := p2.Files[0]
	if !fr2.Truncated {
		t.Fatal("pass 2: the truncated last line was not detected (R13d)")
	}
	cursor2 := p2.Cursors[fuente]
	size, _ := os.Stat(path)
	if cursor2 >= size.Size() {
		t.Fatalf("cursor2 = %d must point to the START of the truncated line (< size %d) to re-parse it (R13d)", cursor2, size.Size())
	}
	// The truncation did not count: the tokens remain 330+55=385... wait:
	// t3 (50+5) was already counted; truncated t4 was NOT. Total 385.
	if got := *p2.Samples[0].Tokens; got != 385 {
		t.Fatalf("pass 2: tokens = %d, want 385 (the truncated line does NOT count, R13d)", got)
	}

	// The harness completes the truncated line and adds another turn: pass 3
	// continues FROM cursor2 (the previous delta is not re-counted). The
	// completion writes the rest of the JSON at the END of the truncated
	// bytes (cursor2 + len(truncated)), NOT over the start (cursor2, R13d):
	// the line becomes complete, valid JSON and will be re-parsed in
	// pass 3 (t4: 999+40).
	resto := []byte(`,"output_tokens":40,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}` + "\n")
	f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(resto, cursor2+int64(len(truncada))); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	writeSeg(turn("t5", 10, 2, false), "")

	state2 := p2.States[fuente]
	_, p3 := jsonlScanDir(t, dir, JSONLScanOptions{Cursors: map[string]int64{fuente: cursor2}, States: stateLookup(map[string]*JSONLSourceState{fuente: state2})}, goldenNowMS)
	// Fresh: complete re-read of the same file (the result must be identical
	// to the accumulated deltas: the offset cursor neither loses nor
	// duplicates data, R13a).
	_, fresh := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if got, want := *p3.Samples[0].Tokens, *fresh.Samples[0].Tokens; got != want {
		t.Fatalf("pass 3: tokens = %d, want %d (fresh) — the offset cursor lost/duplicated data", got, want)
	}
	// NON-trivial equality (R13d): the completed t4 line IS counted in
	// pass 3 (re-parsed from cursor2). Expected total:
	// 330 (t1+t2) + 55 (t3) + 1039 (t4: 999+40) + 12 (t5) = 1436.
	const wantTokens = 1436
	if got := *p3.Samples[0].Tokens; got != wantTokens {
		t.Fatalf("pass 3: tokens = %d, want %d — t4 (the completed truncated line) was NOT counted in the delta: R13d broken", got, wantTokens)
	}
	if got := *fresh.Samples[0].Tokens; got != wantTokens {
		t.Fatalf("fresh: tokens = %d, want %d — t4 (the completed truncated line) was NOT counted in the full read", got, wantTokens)
	}
	if _, ok := p3.States[fuente].Usage["t4"]; !ok {
		t.Errorf("pass 3: t4 is not in the delta's dedup state (the re-parsed truncated line was not counted, R13d)")
	}
	if _, ok := fresh.States[fuente].Usage["t4"]; !ok {
		t.Errorf("fresh: t4 is not in the full read's dedup state")
	}
	if int64(numAttr(p3.Samples[0].Attrs, "turns")) != int64(numAttr(fresh.Samples[0].Attrs, "turns")) {
		t.Errorf("turns differ between accumulated delta and fresh (H1 with state across passes)")
	}
	if int64(numAttr(p3.Samples[0].Attrs, "tool_calls")) != int64(numAttr(fresh.Samples[0].Attrs, "tool_calls")) {
		t.Errorf("tool_calls differ between accumulated delta and fresh")
	}
	// The delta re-parses the completed truncated line (cursor2 → end): t4
	// enters ONCE through both paths; the accumulated total (state between
	// passes) equals the complete read (H1 without double counting, R13d).
}

// TestResumeCursorContinua (H5): the RESUME REOPENS the same file with
// timestamps days apart → the per-file cursor continues and the first/last
// seen range spans days.
func TestResumeCursorContinua(t *testing.T) {
	resumeUUID := "f6a7b8c9-d0e1-4f6a-8b7c-8d9e0a1b2c3d"
	dir := t.TempDir()
	path := filepath.Join(dir, resumeUUID+".jsonl")

	// Day 1 (2026-11-18): initial fixture segment.
	day1 := []map[string]any{
		{"type": "user", "sessionId": resumeUUID, "timestamp": "2026-11-18T09:00:00.000Z",
			"message": map[string]any{"role": "user", "content": "Empieza la migración"}, "version": "2.1.9", "isSidechain": false},
		{"type": "assistant", "sessionId": resumeUUID, "timestamp": "2026-11-18T09:02:00.000Z", "isSidechain": false,
			"message": map[string]any{"role": "assistant", "model": "claude-sonnet-4-5", "id": "msg_res1",
				"content": []any{map[string]any{"type": "text", "text": "Migración iniciada"}},
				"usage":   mkUsage(110, 35, 600, 250)}},
	}
	day2 := []map[string]any{
		{"type": "user", "sessionId": resumeUUID, "timestamp": "2026-12-01T01:59:30.000Z",
			"message": map[string]any{"role": "user", "content": "Continúa donde quedó"}, "version": "2.1.9", "isSidechain": false},
		{"type": "assistant", "sessionId": resumeUUID, "timestamp": "2026-12-01T01:59:55.000Z", "isSidechain": false,
			"message": map[string]any{"role": "assistant", "model": "claude-sonnet-4-5", "id": "msg_res2",
				"content": []any{map[string]any{"type": "text", "text": "Continuado"}},
				"usage":   mkUsage(95, 28, 500, 210)}},
	}
	writeFile := func(lines []map[string]any, appendMode bool) {
		t.Helper()
		flag := os.O_CREATE | os.O_WRONLY
		if appendMode {
			flag |= os.O_APPEND
		} else {
			flag |= os.O_TRUNC
		}
		f, err := os.OpenFile(path, flag, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, ln := range lines {
			b, _ := json.Marshal(ln)
			if _, err := f.Write(append(b, '\n')); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeFile(day1, false)
	_, p1 := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	cursor1 := p1.Cursors[resumeUUID+".jsonl"]
	state1 := p1.States[resumeUUID+".jsonl"]

	// Days later: the resume REOPENS the SAME file and appends (H5).
	writeFile(day2, true)
	_, p2 := jsonlScanDir(t, dir, JSONLScanOptions{
		Cursors: map[string]int64{resumeUUID + ".jsonl": cursor1},
		States:  stateLookup(map[string]*JSONLSourceState{resumeUUID + ".jsonl": state1}),
	}, goldenNowMS)
	s2 := p2.Samples[0]
	if got := *s2.Tokens; got != 268 { // (110+35)+(95+28) — both turns, without double counting
		t.Errorf("continued resume: tokens = %d, want 268 (per-file cursor continues, H5)", got)
	}
	if got := int64(numAttr(s2.Attrs, "turns")); got != 2 {
		t.Errorf("turns = %d, want 2", got)
	}
	ag := p2.Agents[0]
	spanDays := (ag.LastSeen - ag.FirstSeen) / (24 * 3600 * 1000)
	if spanDays < 12 {
		t.Errorf("first/last seen range = %d days, want ≥ 12 (the resume reopens the file: the JSONL spans days, H5)", spanDays)
	}
	_, fresh := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if *fresh.Samples[0].Tokens != *s2.Tokens {
		t.Errorf("tokens delta-continuado (%d) != fresh (%d)", *s2.Tokens, *fresh.Samples[0].Tokens)
	}
}

// --- D1: JSONL canary (§9.2) ---

// TestD1CanarioJSONL extends the existing D1 canary to the JSONL strategy:
// malformed line WITH a secret → the error records the element's offset+hash,
// NEVER the raw line; no planted marker survives in the parser's output, the
// buffer (raw bytes + dump), or the process "log".
func TestD1CanarioJSONL(t *testing.T) {
	dir := filepath.Join(fxDocDir, "r13-robustez")
	var planted struct {
		Markers []string `json:"markers"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "planted.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &planted); err != nil {
		t.Fatal(err)
	}
	if len(planted.Markers) < 8 {
		t.Fatal("vacuous canary: few planted markers")
	}

	_, res := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if len(res.Samples) == 0 {
		t.Fatal("the canary must still BE useful: zero samples")
	}
	fr := res.Files[0]
	if len(fr.ParseErrors) != 1 {
		t.Fatalf("the fixture must have exactly 1 malformed line (D1): there are %d", len(fr.ParseErrors))
	}

	// D1: the error carries the element's offset + hash, never the raw line.
	pe := fr.ParseErrors[0]
	if !strings.Contains(pe, "offset") || !strings.Contains(pe, "element") {
		t.Fatalf("D1: the error does not record the element's offset/hash: %s", pe)
	}
	var logs strings.Builder
	for _, e := range fr.ParseErrors {
		logs.WriteString(e + "\n") // what WOULD go to the process log (§9.2)
	}
	// Sweep of the parser OUTPUT: samples/attrs, agents, files, cursors.
	for i, s := range res.Samples {
		if err := s.Validate(); err != nil {
			logs.WriteString(err.Error() + "\n")
			t.Fatalf("canary sample %d violates the contract: %v", i, err)
		}
		sweep := fmt.Sprint(s.Model, s.Reason)
		for k, v := range s.Attrs {
			sweep += fmt.Sprintf("|%s=%v", k, v)
		}
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("D1/H6: marker %q SURVIVED in sample %d (content/toolUseResult/cwd are never extracted, §6.2)", marker, i)
			}
		}
	}
	for _, a := range res.Agents {
		sweep := fmt.Sprint(a.AgentID, a.ProjectHash, a.Version, a.ParentAgentID) // C4: agent_id sweep
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("C4/D1: marker %q survived in the agent/project_hash: %s", marker, sweep)
			}
		}
	}
	for _, f := range res.Files {
		sweep := f.Fuente + strings.Join(f.ParseErrors, "|") + strings.Join(f.SpawnedAgents, "|")
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("D1: marker %q survived in parser errors (never the raw line): %s", marker, sweep)
			}
		}
	}
	for fuente := range res.Cursors { // C4: cursors.fuente sweep
		for _, marker := range planted.Markers {
			if strings.Contains(fuente, marker) {
				t.Fatalf("C4: marker %q in cursors.fuente %q (no slug nor cwd in clear, H4)", marker, fuente)
			}
		}
	}

	// Persist to the real buffer (§5) and sweep raw bytes + dump + log.
	dbPath := filepath.Join(t.TempDir(), "buffer.db")
	st, err := store.Open(dbPath, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := persistJSONL(t, st, res); err != nil {
		t.Fatalf("canary buffer: %v", err)
	}
	dbDump, err := dumpBufferAll(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var raws []string
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(dbPath + suf)
		if err != nil {
			if os.IsNotExist(err) {
				continue // DELETE journal does not generate -wal/-shm
			}
			t.Fatalf("incomplete sweep: missing %s%s (§9.2, D2)", dbPath, suf)
		}
		raws = append(raws, string(b))
	}
	raws = append(raws, dbDump, logs.String())
	for _, marker := range planted.Markers {
		for _, src := range raws {
			if strings.Contains(src, marker) {
				t.Fatalf("D1 LEAK: marker %q appears in the buffer or the JSONL canary logs (§9.2)", marker)
			}
		}
	}
}

// persistJSONL writes agents/samples/cursors as step 4 will (§5).
func persistJSONL(t *testing.T, st *store.Store, res *JSONLScanResult) error {
	t.Helper()
	return st.WithTx(context.Background(), func(tx *sql.Tx) error {
		for i, a := range res.Agents {
			if _, err := tx.Exec(`INSERT INTO agents (agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen) VALUES (?,?,?,?,?,?,?)`,
				a.AgentID, a.Harness, a.Version, a.ProjectHash, nullableStr(a.ParentAgentID), a.FirstSeen, a.LastSeen); err != nil {
				return err
			}
			s := res.Samples[i]
			attrs, _ := json.Marshal(s.Attrs)
			if _, err := tx.Exec(`INSERT INTO samples (agent_id, ts, model, tokens, estado, confidence, attrs) VALUES (?,?,?,?,?,?,?)`,
				s.AgentID, s.Ts, s.Model, nullableInt(s.Tokens), string(s.Estado), string(s.Confidence), string(attrs)); err != nil {
				return err
			}
		}
		for fuente, offset := range res.Cursors {
			if _, err := tx.Exec(`INSERT INTO cursors (fuente, cursor, inode, updated_at) VALUES (?,?,?,?)`,
				fuente, fmt.Sprintf("offset=%d", offset), res.Inodes[fuente], goldenNowMS); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- H2: subagents and absence = data ---

func TestH2Subagentes(t *testing.T) {
	_, res, exp := scanJSONLFixture(t, "h2-subagents", JSONLScanOptions{})
	if len(res.Samples) != len(exp.Sources) {
		t.Fatalf("samples = %d, golden %d", len(res.Samples), len(exp.Sources))
	}
	agentIDs := map[string]bool{}
	for _, a := range res.Agents {
		agentIDs[a.AgentID] = true
	}
	var raices, subagentes int
	for i, fr := range res.Files {
		_ = i
		if fr.Sidechain {
			subagentes++
			if fr.ParentAgentID == "" || !agentIDs[fr.ParentAgentID] {
				t.Errorf("subagent %s: parent_agent_id %q not resolved to a real agent_id (H2: toolUseResult.agentId)", fr.AgentID, fr.ParentAgentID)
			}
			continue
		}
		raices++
		if fr.ParentAgentID != "" {
			t.Errorf("root %s with parent_agent_id %q (must be empty, H2/X2)", fr.AgentID, fr.ParentAgentID)
		}
	}
	if raices != 2 || subagentes != 2 {
		t.Fatalf("roots/subagents = %d/%d, want 2/2", raices, subagentes)
	}
	// sourceToolAssistantUUID is NOT the pointer: subagents link only
	// through the PARENT's toolUseResult.agentId (verified by the golden:
	// both subagents remain under root A).

	// Absence of subagents/ = DATA (H6e): root B produces neither an error
	// nor phantom sources; base does not have subagents/ either.
	_, resBase, _ := scanJSONLFixture(t, "base", JSONLScanOptions{})
	for _, fr := range resBase.Files {
		if fr.Sidechain {
			t.Errorf("base: unexpected sidechain source %s (without subagents/)", fr.Fuente)
		}
	}
	if len(resBase.Files) != 1 {
		t.Errorf("base: files = %d, want 1 (the absence of subagents/ does not produce sources)", len(resBase.Files))
	}
}

// TestH2SessionIdAjeno (Assignment 7): subagent whose lines carry a
// sessionId DIFFERENT from the directory's uuid (transcript copies/
// resumptions). The identity does NOT use the line: it comes from the H2
// LAYOUT (parent directory's uuid) — the finding documented in nativeJSONL,
// exercised and asserted here. The lying sessionId remains as redacted DATA
// in attrs (allowlist §6.2) — the assertion is that it NEVER enters the
// AGENT_ID.
func TestH2SessionIdAjeno(t *testing.T) {
	// Generator constants (testdata/.../gen/gen.go: h2Mentiroso/
	// h2Ajeno/agentC) — duplicated here because gen is package main.
	const (
		dirUUID      = "a7b8c9d0-e1f2-4a7b-8c9d-0e1f2a3b4c5d" // directory's uuid (identity)
		sessionAjeno = "0a1b2c3d-4e5f-4a6b-8c9d-7e6f5a4b3c2d" // sessionId of the subagent's LINES
		agentC       = "5e4d3c2b"
	)
	_, res, _ := scanJSONLFixture(t, "h2-sessionid-ajeno", JSONLScanOptions{})
	wantRoot := "claude-code:" + dirUUID
	wantSub := "claude-code:" + dirUUID + "/" + agentC
	parents := map[string]string{}
	for _, fr := range res.Files {
		parents[fr.AgentID] = fr.ParentAgentID
	}
	if _, ok := parents[wantRoot]; !ok {
		t.Fatalf("root %q absent (dir source): %v", wantRoot, parents)
	}
	parent, ok := parents[wantSub]
	if !ok {
		t.Fatalf("subagent %q absent: %v (the identity comes from the H2 LAYOUT, not the line)", wantSub, parents)
	}
	if parent != wantRoot {
		t.Fatalf("subagent's parent = %q, want %q (H2 link preserved)", parent, wantRoot)
	}
	// The lines' LYING sessionId NEVER enters the identity.
	for id := range parents {
		if strings.Contains(id, sessionAjeno) {
			t.Fatalf("agent_id %q uses the LINE's sessionId — the contract (nativeJSONL) comes from the dir's uuid", id)
		}
	}
	// And NEVER in the source path (source-safe = C4, a separate concept).
	for _, fr := range res.Files {
		if strings.Contains(fr.Fuente, sessionAjeno+".jsonl") {
			t.Errorf("source %q points at the lying uuid: the fixture is badly built (the dir is %s)", fr.Fuente, dirUUID)
		}
	}
}

// --- H6d: non-transcripts tolerated without raising an alarm ---

func TestH6dNonTranscriptsTolerados(t *testing.T) {
	_, res, _ := scanJSONLFixture(t, "r13-robustez", JSONLScanOptions{})
	tolerated := map[string]bool{}
	for _, name := range res.Tolerated {
		tolerated[name] = true
	}
	for _, want := range []string{"notes.txt", "debug-log.jsonl"} {
		if !tolerated[want] {
			t.Errorf("H6d: %q was not recorded as tolerated (it must be tolerated without alarming): %v", want, res.Tolerated)
		}
	}
	// Tolerated files do NOT produce samples or affect the schema state.
	if len(res.Samples) != 1 {
		t.Fatalf("samples = %d, want 1 (only the uuid-named transcript)", len(res.Samples))
	}
	if res.SourceUnreadable || res.SchemaIssue != "" {
		t.Errorf("H6d: the tolerated ones must not alarm (unreadable=%v issue=%v)", res.SourceUnreadable, res.SchemaIssue)
	}
	// A slug directory without any transcript (only non-transcripts): no
	// samples, no errors, tolerated.
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, "readme.md"), []byte("nada"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, resEmpty := jsonlScanDir(t, empty, JSONLScanOptions{}, goldenNowMS)
	if len(resEmpty.Samples) != 0 || resEmpty.SourceUnreadable {
		t.Errorf("dir without transcripts: samples=%d unreadable=%v (must be silent, H6d)", len(resEmpty.Samples), resEmpty.SourceUnreadable)
	}
}

// --- R13: complete case robustness (BOM/CRLF/giant/malformed/truncated) ---

func TestR13Robustez(t *testing.T) {
	_, res, _ := scanJSONLFixture(t, "r13-robustez", JSONLScanOptions{})
	fr := res.Files[0]
	// BOM + CRLF (R13b): the lines are parsed (the golden validates metrics);
	// here are the robustness counters:
	if !fr.Truncated {
		t.Error("R13d: the truncated last line was not flagged")
	}
	if len(fr.ParseErrors) != 1 {
		t.Errorf("D1: parse errors = %d, want 1 (the malformed line with the secret)", len(fr.ParseErrors))
	}
	if fr.UnknownLines != 1 {
		t.Errorf("H5: unknown_lines = %d, want 1 (the future-entry-9x type is NOT in known_discarded)", fr.UnknownLines)
	}
	// The giant line (~600 KB) was parsed: parsed = 6 valid lines
	// (prompt, msg_r1, tool_result, giant, unknown, msg_r3); the truncated
	// and malformed lines do not count.
	if fr.parsed != 6 {
		t.Errorf("parsed lines = %d, want 6 (the giant one must be parsed in streaming, R13a)", fr.parsed)
	}
	// The cursor offset remained at the START of the truncated line (< size).
	info, err := os.Stat(filepath.Join(fxDocDir, "r13-robustez", "e5f6a7b8-c9d0-4e5f-8a6b-7c8d9e0a1b2c.jsonl"))
	if err == nil && fr.Offset >= info.Size() {
		t.Errorf("R13d: offset %d >= size %d — the next pass would not re-parse the truncated line", fr.Offset, info.Size())
	}
}

// --- A1/§9.5 (v1.17): uncertified shape ≠ UNKNOWN state; shape hash ---

// TestJSONLUncertifiedRealState (v1.17, owner decision — replaces
// TestJSONLHonestoUnverified): without registered hashes from real captures
// (nil map), the DOCUMENTARY fixtures are UNCERTIFIED (SchemaKnown=false)
// but the read is healthy (unrecognized-line rate below the threshold) →
// the samples carry the REAL state (OK from the line timestamps), NOT
// UNKNOWN schema_unverified. The certification gap is AUDIT information
// (schema_observations + doctor). The mechanical gate remains: unrecognized
// rate over threshold → schema_drift (§9.5).
func TestJSONLUncertifiedRealState(t *testing.T) {
	for _, casename := range []string{"base", "h1-dedup", "h2-subagents", "resume"} {
		t.Run(casename, func(t *testing.T) {
			_, res := jsonlScanDir(t, filepath.Join(fxDocDir, casename), JSONLScanOptions{}, goldenNowMS)
			if res.SchemaKnown || res.SchemaIssue != "" {
				t.Fatalf("schema_known=%v issue=%v, want false/\"\" (v1.17: the unknown hash does NOT gate the state)", res.SchemaKnown, res.SchemaIssue)
			}
			if len(res.Samples) == 0 {
				t.Fatal("no samples (vacuous fixture)")
			}
			for _, s := range res.Samples {
				if s.Estado == model.EstadoUnknown {
					t.Errorf("sample %s state = UNKNOWN/%q with a healthy read — v1.17 derives the REAL state", s.AgentID, s.Reason)
				}
				if s.Estado != model.EstadoOK {
					t.Errorf("sample %s state = %s/%q, want OK (jsonl derives actividad_reciente/historica from the timestamps)", s.AgentID, s.Estado, s.Reason)
				}
				if s.Confidence != model.ConfidenceMeasured {
					t.Errorf("sample %s confidence = %q (tokens are read directly from the transcript)", s.AgentID, s.Confidence)
				}
				if s.Tokens == nil || *s.Tokens == 0 {
					t.Errorf("sample %s without tokens: what is readable must keep traveling (§1.1 p6)", s.AgentID)
				}
			}
		})
	}
}

// TestSchemaHashEstable: the same shape produces the same hash (two scans),
// and different shapes produce different hashes (hash criterion, C1/A1).
func TestSchemaHashEstable(t *testing.T) {
	_, resBase := jsonlScanDir(t, filepath.Join(fxDocDir, "base"), JSONLScanOptions{}, goldenNowMS)
	_, resBase2 := jsonlScanDir(t, filepath.Join(fxDocDir, "base"), JSONLScanOptions{}, goldenNowMS)
	if resBase.SchemaHash == "" || resBase.SchemaHash != resBase2.SchemaHash {
		t.Fatalf("unstable hash: %q vs %q", resBase.SchemaHash, resBase2.SchemaHash)
	}
	_, resH1 := jsonlScanDir(t, filepath.Join(fxDocDir, "h1-dedup"), JSONLScanOptions{}, goldenNowMS)
	if resH1.SchemaHash == resBase.SchemaHash {
		t.Error("different shapes (base vs h1-dedup) produced the same hash")
	}
}

// --- Strict params validation (§3.1) ---

func TestJSONLValidacionParams(t *testing.T) {
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
	}
	base := *ms["claude-code"]
	cases := map[string]func(m *manifest.Manifest){
		"glob-incorrecto": func(m *manifest.Manifest) { m.Params["glob"] = "*.json" },
		"sin-dedup-key":   func(m *manifest.Manifest) { delete(m.Params, "dedup_key") },
		"sin-usage-at":    func(m *manifest.Manifest) { delete(m.Params, "usage_at") },
		"usage-at-fuera":  func(m *manifest.Manifest) { m.Params["usage_at"] = "usage.otro" },
		"entries-desconocida": func(m *manifest.Manifest) {
			m.Params["entries"] = map[string]any{
				"assistant": map[string]any{"model": []any{"message.model"}, "usage": []any{"message.usage"}},
				"rara":      map[string]any{},
			}
		},
		"entries-campo-fuera": func(m *manifest.Manifest) {
			m.Params["entries"] = map[string]any{
				"assistant": map[string]any{"model": []any{"message.model"}, "usage": []any{"message.usage"}, "extra": 1},
			}
		},
		"user-kind-invalido": func(m *manifest.Manifest) {
			m.Params["entries"] = map[string]any{
				"assistant": map[string]any{"model": []any{"message.model"}, "usage": []any{"message.usage"}},
				"user":      map[string]any{"kind": "otra"},
			}
		},
		"hash-sin-cwd":       func(m *manifest.Manifest) { m.Hash = []string{"project_slug"} },
		"allow-sin-usage-h3": func(m *manifest.Manifest) { m.Allow = []string{"sessionId", "message.model"} },
		"extra-path-raro":    func(m *manifest.Manifest) { m.ExtraPaths = []string{"<session-uuid>/otra-cosa/*.jsonl"} },
	}
	for name, mutate := range cases {
		m := base
		m.Params = cloneParams(m.Params) // deep copy: the embedded params are not contaminated
		mutate(&m)
		if _, err := NewJSONLScan(m, DefaultThresholds()); err == nil {
			t.Errorf("case %s: invalid params ACCEPTED (strict validation §3.1)", name)
		}
	}
	// The embedded manifest, intact, DOES load.
	if _, err := NewJSONLScan(*ms["claude-code"], DefaultThresholds()); err != nil {
		t.Fatalf("embedded claude-code manifest rejected: %v", err)
	}
}

// mkUsage constructs a documentary usage object (H3) for test lines.
func mkUsage(in, out, cacheRead, cacheCreation int64) map[string]any {
	return map[string]any{
		"input_tokens":                in,
		"output_tokens":               out,
		"cache_read_input_tokens":     cacheRead,
		"cache_creation_input_tokens": cacheCreation,
	}
}

// TestOnlyEscaneaSoloLasFuentesReportadas (§9.4 budget): the EVENT path
// scans ONLY the sources the watcher reported — the target dir is NOT
// listed and the other sources are NOT touched (they were stat'ed, opened
// and closed for nothing: the storm amplification).
//
// It also pins the two edges of the narrowing:
//   - a rel that is not a transcript is ignored (H6d);
//   - the ROOT session of a reported subagent is scanned too (the parent
//     → child link, H2, comes from the root's accumulated state).
func TestOnlyEscaneaSoloLasFuentesReportadas(t *testing.T) {
	dir := t.TempDir()
	root1 := "7a1b2c3d-1111-4a1b-8c2d-3e4f5a6b7c8d.jsonl"
	root2 := "8b2c3d4e-2222-4b2b-9d3e-4f5a6b7c8d9e.jsonl"
	sub := "9c3d4e5f-3333-4c3c-ae4f-5a6b7c8d9e0f.jsonl"
	subAgent := "9c3d4e5f-3333-4c3c-ae4f-5a6b7c8d9e0f/subagents/agent-77.jsonl"
	writeTurn := func(rel, id string) {
		t.Helper()
		ln := map[string]any{
			"type": "assistant", "sessionId": strings.TrimSuffix(rel, ".jsonl"), "isSidechain": false,
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-5", "id": id,
				"content": []any{map[string]any{"type": "text", "text": "hola"}},
				"usage":   mkUsage(10, 5, 1, 1),
			},
		}
		b, _ := json.Marshal(ln)
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeTurn(root1, "t1")
	writeTurn(root2, "t2")
	writeTurn(sub, "t3")
	writeTurn(subAgent, "t4")

	// ONLY the first source: the scan touches ONE file.
	_, res := jsonlScanDir(t, dir, JSONLScanOptions{Only: []string{root1}}, goldenNowMS)
	if len(res.Files) != 1 {
		t.Fatalf("files = %d, want 1 (the event path scans only the reported sources): %+v", len(res.Files), res.Files)
	}
	if res.Files[0].Fuente != root1 {
		t.Fatalf("file = %q, want %q", res.Files[0].Fuente, root1)
	}
	if len(res.Cursors) != 1 || len(res.States) != 1 {
		t.Fatalf("cursors/states = %d/%d, want 1/1 (only the reported source)", len(res.Cursors), len(res.States))
	}
	if len(res.Samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(res.Samples))
	}

	// A reported SUBAGENT also scans its ROOT session (the parent link, H2).
	_, res = jsonlScanDir(t, dir, JSONLScanOptions{Only: []string{subAgent}}, goldenNowMS)
	rels := map[string]bool{}
	for _, fr := range res.Files {
		rels[fr.Fuente] = true
	}
	if !rels[subAgent] {
		t.Fatalf("files = %+v, want the reported subagent %q", res.Files, subAgent)
	}
	if !rels[sub] {
		t.Fatalf("files = %+v, want the root session %q too (the parent link comes from its state, H2)", res.Files, sub)
	}
	if rels[root1] || rels[root2] {
		t.Fatalf("files = %+v, want only the reported subagent and its root", res.Files)
	}

	// A rel that is not a transcript is ignored (H6d): the scan is EMPTY.
	_, res = jsonlScanDir(t, dir, JSONLScanOptions{Only: []string{"debug-log.jsonl"}}, goldenNowMS)
	if len(res.Files) != 0 || len(res.Cursors) != 0 {
		t.Fatalf("files/cursors = %d/%d, want 0/0 (a non-transcript is not a source, H6d)", len(res.Files), len(res.Cursors))
	}
}

// --- Budget fast path (§9.4): sources without new data ---

// TestBudgetFastPathSkipsSourcesWithoutNewData (§9.4 budget, R9): a source
// with NO bytes beyond the cursor must not be parsed and its accumulated
// state (H1) must not be copied.
//
// WHY: the event path re-scans the whole slug dir while only one file
// changed (the daemon coalesces by target, P4). Copying the accumulated
// state — one map entry per message.id — and re-diffing it for every
// untouched source was the dominant cost of the storm scenario: the daemon
// burned ~2 % CPU for a storm the design budgets at < 3 % absolute and
// <= base + 0.5 points relative (§9.4).
//
// MUTATION-REVERSAL: dropping the fast path (re-reading the file, cloning
// the state) makes FilesSkipped == 0 and StatesCloned == 3 in the second
// pass → this test fails.
func TestBudgetFastPathSkipsSourcesWithoutNewData(t *testing.T) {
	dir := t.TempDir()
	rels := []string{
		"7a1b2c3d-1111-4a1b-8c2d-3e4f5a6b7c8d.jsonl",
		"8b2c3d4e-2222-4b2b-9d3e-4f5a6b7c8d9e.jsonl",
		"9c3d4e5f-3333-4c3c-ae4f-5a6b7c8d9e0f.jsonl",
	}
	writeTurn := func(rel, id string, in, out int64) {
		t.Helper()
		ln := map[string]any{
			"type": "assistant", "sessionId": strings.TrimSuffix(rel, ".jsonl"), "isSidechain": false,
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-5", "id": id,
				"content": []any{map[string]any{"type": "text", "text": "hola"}},
				"usage":   mkUsage(in, out, 10, 5),
			},
		}
		b, _ := json.Marshal(ln)
		f, err := os.OpenFile(filepath.Join(dir, rel), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	for i, rel := range rels {
		writeTurn(rel, fmt.Sprintf("t%d", i), int64(100*(i+1)), int64(10*(i+1)))
	}

	// PASS 1: everything is new — nothing is skipped, no state is copied.
	_, p1 := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if len(p1.Samples) != len(rels) {
		t.Fatalf("pass 1: samples = %d, want %d", len(p1.Samples), len(rels))
	}
	if p1.FilesSkipped != 0 || p1.StatesCloned != 0 {
		t.Fatalf("pass 1: FilesSkipped = %d, StatesCloned = %d, want 0/0 (first pass: every source is new)",
			p1.FilesSkipped, p1.StatesCloned)
	}
	cursors := map[string]int64{}
	states := map[string]*JSONLSourceState{}
	for rel, st := range p1.States {
		cursors[rel] = p1.Cursors[rel]
		states[rel] = st
	}
	tokens1 := map[string]int64{}
	for _, s := range p1.Samples {
		if s.Tokens != nil {
			tokens1[s.AgentID] = *s.Tokens
		}
	}

	// PASS 2: nothing changed on disk → every source is skipped and NO
	// accumulated state is copied. The state (H1) is still returned intact.
	_, p2 := jsonlScanDir(t, dir, JSONLScanOptions{Cursors: cursors, States: stateLookup(states)}, goldenNowMS)
	if p2.FilesSkipped != len(rels) {
		t.Errorf("pass 2: FilesSkipped = %d, want %d (sources with no bytes beyond the cursor must not be parsed)",
			p2.FilesSkipped, len(rels))
	}
	if p2.StatesCloned != 0 {
		t.Errorf("pass 2: StatesCloned = %d, want 0 — the accumulated state of an untouched source must NOT be copied (the storm amplification, §9.4)",
			p2.StatesCloned)
	}
	for rel, st := range p2.States {
		if st == nil {
			t.Fatalf("pass 2: state of %q is nil — the accumulated state (H1) must survive the fast path", rel)
		}
		if len(st.Usage) != 1 {
			t.Errorf("pass 2: state of %q has %d usage entries, want 1 (the accumulated usage must survive)", rel, len(st.Usage))
		}
	}
	// The emitted values do not regress: the sample still carries the
	// accumulated totals of its session.
	if len(p2.Samples) != len(p1.Samples) {
		t.Fatalf("pass 2: samples = %d, want %d (one sample per session per pass, §6.1)", len(p2.Samples), len(p1.Samples))
	}
	for _, s := range p2.Samples {
		var got int64
		if s.Tokens != nil {
			got = *s.Tokens
		}
		if want := tokens1[s.AgentID]; got != want {
			t.Errorf("pass 2: tokens of %s = %d, want %d (the accumulated totals must not change)", s.AgentID, got, want)
		}
	}

	// PASS 3: ONE source grows → only that one is parsed and only that one
	// state is copied; the other two are still skipped.
	writeTurn(rels[0], "t0b", 7, 3)
	_, p3 := jsonlScanDir(t, dir, JSONLScanOptions{Cursors: cursors, States: stateLookup(states)}, goldenNowMS)
	if p3.FilesSkipped != len(rels)-1 {
		t.Errorf("pass 3: FilesSkipped = %d, want %d (only the grown source is parsed)", p3.FilesSkipped, len(rels)-1)
	}
	if p3.StatesCloned != 1 {
		t.Errorf("pass 3: StatesCloned = %d, want 1 (only the grown source merges its state)", p3.StatesCloned)
	}
	if got := len(p3.States[rels[0]].Usage); got != 2 {
		t.Errorf("pass 3: usage entries of the grown source = %d, want 2 (the new message.id joins the accumulated state, H1)", got)
	}
	for _, rel := range rels[1:] {
		if got := len(p3.States[rel].Usage); got != 1 {
			t.Errorf("pass 3: usage entries of the untouched %q = %d, want 1", rel, got)
		}
	}
}

func boolAttr(attrs map[string]any, key string) bool {
	b, _ := attrs[key].(bool)
	return b
}
