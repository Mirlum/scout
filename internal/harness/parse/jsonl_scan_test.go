package parse

// Tests de contrato de la estrategia jsonl_line_schema para claude-code
// (§9.1/§9.2/§9.3 v1.5, §12 paso 7). Los fixtures son DOCUMENTALES (ORD v1.3:
// el host NO tiene claude-code) → `schema_unverified` hasta captura real:
//
//   - Golden tests por fixture (estado + confidence + flags), regenerables
//     con SCOUT_GOLDEN_UPDATE=1 (patrón del repo, §9.1).
//   - H1 (CRÍTICO): dedup de usage por message.id — el aserción estrella:
//     N líneas del mismo turno → tokens contados UNA vez, ÚLTIMO valor gana.
//   - R13a/R13: streaming por offset con cursor que continúa (archivo grande
//     procesado por partes, append concurrente con última línea truncada,
//     resume REABRE el archivo a días de distancia).
//   - D1 (§9.2): canario JSONL — línea malformada con secreto → offset+hash,
//     JAMÁS la línea cruda; barrido de salida, buffer y "log".
//   - H2: subagentes con vínculo toolUseResult.agentId; ausencia = dato.
//   - H6d: non-transcripts tolerados sin alarmar.
//   - A1/§9.5: schema_unverified (hash sin fixture) y estabilidad del hash.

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

// fxDocDir: fixtures documentales de claude-code desde este paquete.
var fxDocDir = filepath.Join("..", "..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc")

// stateLookup adapts a map of accumulated states to the CALLBACK form of
// JSONLScanOptions.States (the parser asks for a state only when it needs
// it — §9.4).
func stateLookup(states map[string]*JSONLSourceState) func(string) *JSONLSourceState {
	return func(rel string) *JSONLSourceState { return states[rel] }
}

// now congelado del golden (2026-12-01T02:00:00Z real) y umbral de actividad
// (90 s, §2.1): el resume fixture tiene su segundo segmento 30 s antes.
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

// jsonlScanDir es el pipeline de golden: manifiesto embebido → estrategia →
// redact → muestras, sobre un dir de proyecto arbitrario con opts dados.
func jsonlScanDir(t *testing.T, dir string, opts JSONLScanOptions, nowMS int64) (*JSONLScan, *JSONLScanResult) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos embebidos: %v %v", err, errs)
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

// scanJSONLFixture: pipeline de golden sobre un caso con expected cargado y
// KnownSchemaHashes auto-llenado con el hash del fixture (como opencode).
func scanJSONLFixture(t *testing.T, casename string, opts JSONLScanOptions) (*JSONLScan, *JSONLScanResult, *ccExpectedFile) {
	t.Helper()
	dir := filepath.Join(fxDocDir, casename)
	expRaw, err := os.ReadFile(filepath.Join(dir, "manifest-expected.json"))
	if err != nil {
		t.Fatalf("golden ausente para %s: %v", casename, err)
	}
	var exp ccExpectedFile
	if err := json.Unmarshal(expRaw, &exp); err != nil {
		t.Fatalf("golden inválido %s: %v", casename, err)
	}
	if opts.KnownSchemaHashes == nil {
		opts.KnownSchemaHashes = map[string]struct{}{exp.SchemaHash: {}}
	}
	_, res := jsonlScanDir(t, dir, opts, exp.NowMS)
	return nil, res, &exp
}

// TestGoldenClaudeCode (§9.2): fixture → pipeline completo → manifest-expected
// (estado + confidence + flags). Los fixtures son DOCUMENTALES (ORD v1.3):
// el hash registrado aquí valida el MECANISMO; el wiring real solo registrará
// hashes de captura real → `doctor` reporta schema_unverified hasta entonces
// (TestJSONLHonestoUnverified, §9.3 nota honesta).
func TestGoldenClaudeCode(t *testing.T) {
	for _, casename := range []string{"base", "h1-dedup", "h2-subagents", "h2-sessionid-ajeno", "r13-robustez", "resume"} {
		t.Run(casename, func(t *testing.T) {
			_, res, exp := scanJSONLFixture(t, casename, JSONLScanOptions{})
			if len(exp.Sources) == 0 {
				t.Fatal("golden sin fuentes (fixture vacuo)")
			}
			if len(res.Samples) != len(exp.Sources) {
				t.Fatalf("muestras = %d, golden espera %d", len(res.Samples), len(exp.Sources))
			}
			if res.SchemaHash != exp.SchemaHash {
				t.Fatalf("schema_hash = %q, golden %q (el shape del fixture cambió: regenerar con SCOUT_GOLDEN_UPDATE=1)", res.SchemaHash, exp.SchemaHash)
			}
			if !res.SchemaKnown || res.SchemaIssue != "" {
				t.Fatalf("schema_known=%v issue=%v (hash del fixture registrado: debe validar)", res.SchemaKnown, res.SchemaIssue)
			}
			if res.SourceUnreadable {
				t.Fatalf("fuente ilegible inesperada: %s", res.UnreadableDetail)
			}
			for i, es := range exp.Sources {
				s := res.Samples[i]
				fr := res.Files[i]
				if s.AgentID != es.AgentID {
					t.Errorf("source %d agent_id = %q, golden %q", i, s.AgentID, es.AgentID)
				}
				if string(s.Estado) != es.Estado || s.Reason != es.Reason {
					t.Errorf("source %d (%s) estado = %s/%q, golden %s/%q", i, s.AgentID, s.Estado, s.Reason, es.Estado, es.Reason)
				}
				if string(s.Confidence) != es.Confidence {
					t.Errorf("source %d confidence = %q, golden %q (tokens leídos directamente del transcript)", i, s.Confidence, es.Confidence)
				}
				if s.Model != es.Model {
					t.Errorf("source %d model = %q, golden %q (H3: message.model)", i, s.Model, es.Model)
				}
				if !equalPtrInt64(s.Tokens, es.Tokens) {
					t.Errorf("source %d tokens = %v, golden %v (H1: dedup por message.id)", i, deref(s.Tokens), deref(es.Tokens))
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
				// §6.2: jamás rutas ni contenido en attrs.
				for k, v := range s.Attrs {
					sv := fmt.Sprint(v)
					if strings.Contains(sv, "C:/Users") || strings.Contains(sv, "/home/dev") || strings.Contains(sv, "<REDACTADO>") {
						t.Errorf("source %d attr %s = %q: ruta/contenido en attrs (hash esperado, H4/§6.2)", i, k, sv)
					}
				}
			}
			// AgentRecord: project_hash HMAC local presente (H4: desde cwd).
			for _, a := range res.Agents {
				if a.ProjectHash == "" || len(a.ProjectHash) != 32 {
					t.Errorf("agent %s: project_hash vacío o no hex32 (H4: HMAC del cwd)", a.AgentID)
				}
			}
			// Cursors: offset final por fuente (R13a, paso 4).
			if len(res.Cursors) != len(res.Files) {
				t.Errorf("cursors = %d, files = %d (cursor por fuente, R13a)", len(res.Cursors), len(res.Files))
			}
		})
	}
}

// TestGoldenRegenerableJSONL regenera los goldens con SCOUT_GOLDEN_UPDATE=1.
func TestGoldenRegenerableJSONL(t *testing.T) {
	if os.Getenv("SCOUT_GOLDEN_UPDATE") != "1" {
		t.Skip("regeneración manual: SCOUT_GOLDEN_UPDATE=1")
	}
	for _, casename := range []string{"base", "h1-dedup", "h2-subagents", "h2-sessionid-ajeno", "r13-robustez", "resume"} {
		dir := filepath.Join(fxDocDir, casename)
		// Primer pase: descubre el hash del shape observado (documental).
		_, first := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
		// Segundo pase con el hash registrado: estados sin UNKNOWN (el
		// golden valida el mecanismo; el honesto es TestJSONLHonestoUnverified).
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

// --- H1 (CRÍTICO): dedup del usage por message.id (§9.2, §3.1 a) ---

// TestH1DedupTokens es la aserción estrella: N líneas assistant del MISMO
// turno (mismo message.id) → tokens contados UNA vez, con el ÚLTIMO valor
// visto. La suma naive multiplica por el nº de bloques (error de orden de
// magnitud, H1).
func TestH1DedupTokens(t *testing.T) {
	_, res, _ := scanJSONLFixture(t, "h1-dedup", JSONLScanOptions{})
	if len(res.Samples) != 1 {
		t.Fatalf("muestras = %d, want 1", len(res.Samples))
	}
	s := res.Samples[0]
	// Naive (prohibida): in 100+200+300=600, out 10+20+30=60 → 660.
	// DEDUP (H1, último valor gana): in 300 + out 30 = 330.
	if s.Tokens == nil || *s.Tokens != 330 {
		t.Fatalf("tokens = %v, want 330 — la suma naive (660) infla por el nº de bloques (H1 CRÍTICO)", deref(s.Tokens))
	}
	if got := int64(numAttr(s.Attrs, "tokens_input")); got != 300 {
		t.Errorf("tokens_input = %d, want 300 (ÚLTIMO valor de las 3 líneas con el mismo message.id)", got)
	}
	if got := int64(numAttr(s.Attrs, "tokens_output")); got != 30 {
		t.Errorf("tokens_output = %d, want 30", got)
	}
	if got := int64(numAttr(s.Attrs, "tokens_cache_read")); got != 7 {
		t.Errorf("tokens_cache_read = %d, want 7 (último valor)", got)
	}
	if got := int64(numAttr(s.Attrs, "tokens_cache_creation")); got != 3 {
		t.Errorf("tokens_cache_creation = %d, want 3", got)
	}
	if got := int64(numAttr(s.Attrs, "turns")); got != 1 {
		t.Errorf("turns = %d, want 1 (un turno API = N líneas)", got)
	}

	// base: 4 líneas assistant (3 del turno msg_01 + 1 del msg_02) → 2
	// turnos; tokens = deduped (275), NO la suma naive (605).
	_, resBase, _ := scanJSONLFixture(t, "base", JSONLScanOptions{})
	sb := resBase.Samples[0]
	if got := int64(numAttr(sb.Attrs, "turns")); got != 2 {
		t.Errorf("base turns = %d, want 2 (3 líneas del mismo message.id deduplicadas)", got)
	}
	if sb.Tokens == nil || *sb.Tokens != 275 {
		t.Errorf("base tokens = %v, want 275 (dedup) — naive daría 605", deref(sb.Tokens))
	}
	if got := int64(numAttr(sb.Attrs, "tool_calls")); got != 2 {
		t.Errorf("base tool_calls = %d, want 2 (bloques tool_use; solo conteo, §6.2)", got)
	}
}

// --- R13a/R13: streaming por offset + truncada + resume (cursor continúa) ---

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
			if _, err := f.WriteString(truncatedTail); err != nil { // SIN \n (truncada)
				t.Fatal(err)
			}
		}
	}
	turn := func(id string, in, out int64, big bool) []map[string]any {
		text := fmt.Sprintf("turno %s", id)
		if big {
			text = strings.Repeat("PADDING_DELTA_", 40000) // ~560 KB: línea gigante normal (R13a)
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

	// Pasada 1: dos turnos.
	writeSeg(turn("t1", 100, 10, false), "")
	writeSeg(turn("t2", 200, 20, false), "")
	_, p1 := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if len(p1.Samples) != 1 || p1.Samples[0].Tokens == nil || *p1.Samples[0].Tokens != 330 {
		t.Fatalf("pasada 1: tokens = %v, want 330", deref(p1.Samples[0].Tokens))
	}
	cursor1 := p1.Cursors[fuente]
	state1 := p1.States[fuente]

	// Append concurrente: un turno más (LÍNEA GIGANTE, R13a) + última línea
	// TRUNCADA (sin terminador).
	truncada := `{"type":"assistant","message":{"id":"t4","usage":{"input_tokens":999`
	writeSeg(turn("t3", 50, 5, true), truncada)
	_, p2 := jsonlScanDir(t, dir, JSONLScanOptions{Cursors: map[string]int64{fuente: cursor1}, States: stateLookup(map[string]*JSONLSourceState{fuente: state1})}, goldenNowMS)
	fr2 := p2.Files[0]
	if !fr2.Truncated {
		t.Fatal("pasada 2: la última línea truncada no se detectó (R13d)")
	}
	cursor2 := p2.Cursors[fuente]
	size, _ := os.Stat(path)
	if cursor2 >= size.Size() {
		t.Fatalf("cursor2 = %d debe apuntar al INICIO de la línea truncada (< tamaño %d) para re-parsearla (R13d)", cursor2, size.Size())
	}
	// El truncado no contó: los tokens siguen siendo 330+55=385... espera:
	// t3 (50+5) ya se contó; t4 truncado NO. Total 385.
	if got := *p2.Samples[0].Tokens; got != 385 {
		t.Fatalf("pasada 2: tokens = %d, want 385 (la truncada NO cuenta, R13d)", got)
	}

	// El harness completa la línea truncada y añade otro turno: la pasada 3
	// continúa DESDE el cursor2 (el delta anterior no se re-cuenta). El
	// completado escribe el resto del JSON al FIN de los bytes truncados
	// (cursor2 + len(truncada)), NO sobre el inicio (cursor2, R13d): la
	// línea queda como JSON válido completo y será re-parseada en la
	// pasada 3 (t4: 999+40).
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
	// Fresh: re-lectura completa del mismo archivo (el resultado debe ser
	// idéntico al acumulado por deltas: el cursor por offset no pierde ni
	// duplica, R13a).
	_, fresh := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if got, want := *p3.Samples[0].Tokens, *fresh.Samples[0].Tokens; got != want {
		t.Fatalf("pasada 3: tokens = %d, want %d (fresh) — el cursor por offset perdió/duplicó datos", got, want)
	}
	// Igualdad NO-trivial (R13d): la línea t4 completada SÍ se cuenta en la
	// pasada 3 (re-parseada desde cursor2). Total esperado:
	// 330 (t1+t2) + 55 (t3) + 1039 (t4: 999+40) + 12 (t5) = 1436.
	const wantTokens = 1436
	if got := *p3.Samples[0].Tokens; got != wantTokens {
		t.Fatalf("pasada 3: tokens = %d, want %d — t4 (la truncada completada) NO se contó en el delta: R13d roto", got, wantTokens)
	}
	if got := *fresh.Samples[0].Tokens; got != wantTokens {
		t.Fatalf("fresh: tokens = %d, want %d — t4 (la truncada completada) NO se contó en la lectura completa", got, wantTokens)
	}
	if _, ok := p3.States[fuente].Usage["t4"]; !ok {
		t.Errorf("pasada 3: t4 no está en el estado dedup del delta (la truncada re-parseada no se contó, R13d)")
	}
	if _, ok := fresh.States[fuente].Usage["t4"]; !ok {
		t.Errorf("fresh: t4 no está en el estado dedup de la lectura completa")
	}
	if int64(numAttr(p3.Samples[0].Attrs, "turns")) != int64(numAttr(fresh.Samples[0].Attrs, "turns")) {
		t.Errorf("turns difieren entre delta acumulado y fresh (H1 con estado entre pasadas)")
	}
	if int64(numAttr(p3.Samples[0].Attrs, "tool_calls")) != int64(numAttr(fresh.Samples[0].Attrs, "tool_calls")) {
		t.Errorf("tool_calls difieren entre delta acumulado y fresh")
	}
	// El delta re-parsea la truncada completada (cursor2 → fin): t4 entra UNA
	// vez en ambas vías; el total acumulado (estado entre pasadas) es igual
	// a la lectura completa (H1 sin doble conteo, R13d).
}

// TestResumeCursorContinua (H5): el RESUME REABRE el mismo archivo con
// timestamps a días de distancia → el cursor por archivo continúa y el rango
// first/last seen abarca días.
func TestResumeCursorContinua(t *testing.T) {
	resumeUUID := "f6a7b8c9-d0e1-4f6a-8b7c-8d9e0a1b2c3d"
	dir := t.TempDir()
	path := filepath.Join(dir, resumeUUID+".jsonl")

	// Día 1 (2026-11-18): segmento inicial del fixture.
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

	// Días después: el resume REABRE el MISMO archivo y appenda (H5).
	writeFile(day2, true)
	_, p2 := jsonlScanDir(t, dir, JSONLScanOptions{
		Cursors: map[string]int64{resumeUUID + ".jsonl": cursor1},
		States:  stateLookup(map[string]*JSONLSourceState{resumeUUID + ".jsonl": state1}),
	}, goldenNowMS)
	s2 := p2.Samples[0]
	if got := *s2.Tokens; got != 268 { // (110+35)+(95+28) — ambos turnos, sin doble conteo
		t.Errorf("resume continuado: tokens = %d, want 268 (cursor por archivo continúa, H5)", got)
	}
	if got := int64(numAttr(s2.Attrs, "turns")); got != 2 {
		t.Errorf("turns = %d, want 2", got)
	}
	ag := p2.Agents[0]
	spanDays := (ag.LastSeen - ag.FirstSeen) / (24 * 3600 * 1000)
	if spanDays < 12 {
		t.Errorf("rango first/last seen = %d días, want ≥ 12 (el resume reabre el archivo: el JSONL abarca días, H5)", spanDays)
	}
	_, fresh := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if *fresh.Samples[0].Tokens != *s2.Tokens {
		t.Errorf("tokens delta-continuado (%d) != fresh (%d)", *s2.Tokens, *fresh.Samples[0].Tokens)
	}
}

// --- D1: canario JSONL (§9.2) ---

// TestD1CanarioJSONL extiende el canario D1 existente a la estrategia JSONL:
// línea malformada CON secreto → el error registra offset+hash del elemento,
// JAMÁS la línea cruda; ningún marcador sembrado sobrevive en la salida del
// parser, el buffer (bytes crudos + volcado) ni el "log" del proceso.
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
		t.Fatal("canario vacuo: pocos marcadores sembrados")
	}

	_, res := jsonlScanDir(t, dir, JSONLScanOptions{}, goldenNowMS)
	if len(res.Samples) == 0 {
		t.Fatal("el canario debe seguir SIENDO útil: cero muestras")
	}
	fr := res.Files[0]
	if len(fr.ParseErrors) != 1 {
		t.Fatalf("el fixture debe tener exactamente 1 línea malformada (D1): hay %d", len(fr.ParseErrors))
	}

	// D1: el error lleva offset + hash del elemento, jamás la línea cruda.
	pe := fr.ParseErrors[0]
	if !strings.Contains(pe, "offset") || !strings.Contains(pe, "elemento") {
		t.Fatalf("D1: el error no registra offset/hash del elemento: %s", pe)
	}
	var logs strings.Builder
	for _, e := range fr.ParseErrors {
		logs.WriteString(e + "\n") // lo que IRÍA al log del proceso (§9.2)
	}
	// Barrido de la SALIDA del parser: samples/attrs, agents, files, cursors.
	for i, s := range res.Samples {
		if err := s.Validate(); err != nil {
			logs.WriteString(err.Error() + "\n")
			t.Fatalf("muestra %d del canario viola el contrato: %v", i, err)
		}
		sweep := fmt.Sprint(s.Model, s.Reason)
		for k, v := range s.Attrs {
			sweep += fmt.Sprintf("|%s=%v", k, v)
		}
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("D1/H6: marcador %q SOBREVIVIÓ en la muestra %d (content/toolUseResult/cwd jamás se extraen, §6.2)", marker, i)
			}
		}
	}
	for _, a := range res.Agents {
		sweep := fmt.Sprint(a.AgentID, a.ProjectHash, a.Version, a.ParentAgentID) // C4: barrido agent_id
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("C4/D1: marcador %q sobrevivió en el agent/project_hash: %s", marker, sweep)
			}
		}
	}
	for _, f := range res.Files {
		sweep := f.Fuente + strings.Join(f.ParseErrors, "|") + strings.Join(f.SpawnedAgents, "|")
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("D1: marcador %q sobrevivió en errores del parser (jamás la línea cruda): %s", marker, sweep)
			}
		}
	}
	for fuente := range res.Cursors { // C4: barrido cursors.fuente
		for _, marker := range planted.Markers {
			if strings.Contains(fuente, marker) {
				t.Fatalf("C4: marcador %q en cursors.fuente %q (sin slug ni cwd en claro, H4)", marker, fuente)
			}
		}
	}

	// Persistir en el buffer real (§5) y barrer bytes crudos + volcado + log.
	dbPath := filepath.Join(t.TempDir(), "buffer.db")
	st, err := store.Open(dbPath, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := persistJSONL(t, st, res); err != nil {
		t.Fatalf("buffer del canario: %v", err)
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
				continue // DELETE journal no genera -wal/-shm
			}
			t.Fatalf("barrido incompleto: falta %s%s (§9.2, D2)", dbPath, suf)
		}
		raws = append(raws, string(b))
	}
	raws = append(raws, dbDump, logs.String())
	for _, marker := range planted.Markers {
		for _, src := range raws {
			if strings.Contains(src, marker) {
				t.Fatalf("FUGA D1: marcador %q aparece en el buffer o en los logs del canario JSONL (§9.2)", marker)
			}
		}
	}
}

// persistJSONL escribe agents/samples/cursors como lo hará el paso 4 (§5).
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

// --- H2: subagentes y ausencia = dato ---

func TestH2Subagentes(t *testing.T) {
	_, res, exp := scanJSONLFixture(t, "h2-subagents", JSONLScanOptions{})
	if len(res.Samples) != len(exp.Sources) {
		t.Fatalf("muestras = %d, golden %d", len(res.Samples), len(exp.Sources))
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
				t.Errorf("subagente %s: parent_agent_id %q no resuelto a un agent_id real (H2: toolUseResult.agentId)", fr.AgentID, fr.ParentAgentID)
			}
			continue
		}
		raices++
		if fr.ParentAgentID != "" {
			t.Errorf("raíz %s con parent_agent_id %q (debe ser vacío, H2/X2)", fr.AgentID, fr.ParentAgentID)
		}
	}
	if raices != 2 || subagentes != 2 {
		t.Fatalf("raíces/subagentes = %d/%d, want 2/2", raices, subagentes)
	}
	// sourceToolAssistantUUID NO es el puntero: los subagentes solo enlazan
	// vía toolUseResult.agentId del PADRE (verificado por el golden: los dos
	// subagentes quedan bajo la raíz A).

	// Ausencia de subagents/ = DATO (H6e): la raíz B no produce error ni
	// fuentes fantasma; base tampoco tiene subagents/.
	_, resBase, _ := scanJSONLFixture(t, "base", JSONLScanOptions{})
	for _, fr := range resBase.Files {
		if fr.Sidechain {
			t.Errorf("base: fuente sidechain inesperada %s (sin subagents/)", fr.Fuente)
		}
	}
	if len(resBase.Files) != 1 {
		t.Errorf("base: files = %d, want 1 (la ausencia de subagents/ no genera fuentes)", len(resBase.Files))
	}
}

// TestH2SessionIdAjeno (Encargo 7): subagente cuyas líneas llevan un
// sessionId DISTINTO al uuid del dir (copias/reanudaciones del transcript).
// La identidad NO usa la línea: sale del LAYOUT H2 (uuid del dir padre) —
// el hallazgo documentado en nativeJSONL, aquí ejercitado y asertado.
// El sessionId mentiroso sigue vivo como DATO redactado en attrs (allowlist
// §6.2) — lo que se aserta es que jamás entra en el AGENT_ID.
func TestH2SessionIdAjeno(t *testing.T) {
	// Constantes del generador (testdata/.../gen/gen.go: h2Mentiroso/
	// h2Ajeno/agentC) — duplicadas aquí porque gen es package main.
	const (
		dirUUID      = "a7b8c9d0-e1f2-4a7b-8c9d-0e1f2a3b4c5d" // uuid del DIR (identidad)
		sessionAjeno = "0a1b2c3d-4e5f-4a6b-8c9d-7e6f5a4b3c2d" // sessionId de las LÍNEAS del subagente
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
		t.Fatalf("raíz %q ausente (fuente del dir): %v", wantRoot, parents)
	}
	parent, ok := parents[wantSub]
	if !ok {
		t.Fatalf("subagente %q ausente: %v (la identidad sale del LAYOUT H2, no de la línea)", wantSub, parents)
	}
	if parent != wantRoot {
		t.Fatalf("parent del subagente = %q, want %q (vínculo H2 conservado)", parent, wantRoot)
	}
	// El sessionId MENTIROSO de las líneas jamás entra en la identidad.
	for id := range parents {
		if strings.Contains(id, sessionAjeno) {
			t.Fatalf("agent_id %q usa el sessionId de la LÍNEA — el contrato (nativeJSONL) sale del uuid del dir", id)
		}
	}
	// Y jamás en la ruta-fuente (fuente-segura = C4, otra cosa distinta).
	for _, fr := range res.Files {
		if strings.Contains(fr.Fuente, sessionAjeno+".jsonl") {
			t.Errorf("fuente %q apunta al uuid mentiroso: el fixture está mal armado (el dir es %s)", fr.Fuente, dirUUID)
		}
	}
}

// --- H6d: non-transcripts tolerados sin alarmar ---

func TestH6dNonTranscriptsTolerados(t *testing.T) {
	_, res, _ := scanJSONLFixture(t, "r13-robustez", JSONLScanOptions{})
	tolerated := map[string]bool{}
	for _, name := range res.Tolerated {
		tolerated[name] = true
	}
	for _, want := range []string{"notes.txt", "debug-log.jsonl"} {
		if !tolerated[want] {
			t.Errorf("H6d: %q no quedó registrado como tolerado (debe tolerarse sin alarmar): %v", want, res.Tolerated)
		}
	}
	// Los tolerados NO producen muestras ni afectan el estado del schema.
	if len(res.Samples) != 1 {
		t.Fatalf("muestras = %d, want 1 (solo el transcript nombre-uuid)", len(res.Samples))
	}
	if res.SourceUnreadable || res.SchemaIssue != "" {
		t.Errorf("H6d: los tolerados no deben alarmar (unreadable=%v issue=%v)", res.SourceUnreadable, res.SchemaIssue)
	}
	// Un dir del slug sin ningún transcript (solo non-transcripts): sin
	// muestras, sin errores, tolerado.
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, "readme.md"), []byte("nada"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, resEmpty := jsonlScanDir(t, empty, JSONLScanOptions{}, goldenNowMS)
	if len(resEmpty.Samples) != 0 || resEmpty.SourceUnreadable {
		t.Errorf("dir sin transcripts: samples=%d unreadable=%v (debe ser silencioso, H6d)", len(resEmpty.Samples), resEmpty.SourceUnreadable)
	}
}

// --- R13: robustez completa del caso (BOM/CRLF/gigante/malformada/truncada) ---

func TestR13Robustez(t *testing.T) {
	_, res, _ := scanJSONLFixture(t, "r13-robustez", JSONLScanOptions{})
	fr := res.Files[0]
	// BOM + CRLF (R13b): las líneas se parsean (el golden valida métricas);
	// aquí los contadores de robustez:
	if !fr.Truncated {
		t.Error("R13d: la última línea truncada no se marcó")
	}
	if len(fr.ParseErrors) != 1 {
		t.Errorf("D1: parse errors = %d, want 1 (la línea malformada con secreto)", len(fr.ParseErrors))
	}
	if fr.UnknownLines != 1 {
		t.Errorf("H5: unknown_lines = %d, want 1 (el tipo future-entry-9x NO está en known_discarded)", fr.UnknownLines)
	}
	// La línea gigante (~600 KB) se parseó: parsed = 6 líneas válidas
	// (prompt, msg_r1, tool_result, gigante, unknown, msg_r3); la truncada
	// y la malformada no cuentan.
	if fr.parsed != 6 {
		t.Errorf("líneas parseadas = %d, want 6 (la gigante debe parsearse en streaming, R13a)", fr.parsed)
	}
	// El offset del cursor quedó al INICIO de la línea truncada (< tamaño).
	info, err := os.Stat(filepath.Join(fxDocDir, "r13-robustez", "e5f6a7b8-c9d0-4e5f-8a6b-7c8d9e0a1b2c.jsonl"))
	if err == nil && fr.Offset >= info.Size() {
		t.Errorf("R13d: offset %d >= tamaño %d — la próxima pasada no re-parsearía la línea truncada", fr.Offset, info.Size())
	}
}

// --- A1/§9.5: schema_unverified (honestidad documental) y hash de shape ---

// TestJSONLHonestoUnverified es la NOTA HONESTA del diseño (§9.3, ORD v1.3):
// sin hashes de captura real registrados (nil), TODAS las muestras van
// UNKNOWN con motivo schema_unverified y confidence measured — `doctor`
// lo reportará así hasta capturar claude-code en un host real.
func TestJSONLHonestoUnverified(t *testing.T) {
	for _, casename := range []string{"base", "h1-dedup", "h2-subagents", "resume"} {
		t.Run(casename, func(t *testing.T) {
			_, res := jsonlScanDir(t, filepath.Join(fxDocDir, casename), JSONLScanOptions{}, goldenNowMS)
			if res.SchemaKnown || res.SchemaIssue != model.ReasonSchemaUnverified {
				t.Fatalf("schema_known=%v issue=%v, want false/schema_unverified (fixtures DOCUMENTALES, A1/§9.3)", res.SchemaKnown, res.SchemaIssue)
			}
			if len(res.Samples) == 0 {
				t.Fatal("sin muestras (fixture vacuo)")
			}
			for _, s := range res.Samples {
				if s.Estado != model.EstadoUnknown || s.Reason != string(model.ReasonSchemaUnverified) {
					t.Errorf("sample %s estado = %s/%q, want UNKNOWN/schema_unverified", s.AgentID, s.Estado, s.Reason)
				}
				if s.Confidence != model.ConfidenceMeasured {
					t.Errorf("sample %s confidence = %q (los tokens se leen directamente del transcript)", s.AgentID, s.Confidence)
				}
				if s.Tokens == nil || *s.Tokens == 0 {
					t.Errorf("sample %s sin tokens: lo legible debe seguir viajando aunque el shape no esté verificado (§1.1 p6)", s.AgentID)
				}
			}
		})
	}
}

// TestSchemaHashEstable: el mismo shape produce el mismo hash (dos scans) y
// shapes distintos producen hashes distintos (criterio por hash, C1/A1).
func TestSchemaHashEstable(t *testing.T) {
	_, resBase := jsonlScanDir(t, filepath.Join(fxDocDir, "base"), JSONLScanOptions{}, goldenNowMS)
	_, resBase2 := jsonlScanDir(t, filepath.Join(fxDocDir, "base"), JSONLScanOptions{}, goldenNowMS)
	if resBase.SchemaHash == "" || resBase.SchemaHash != resBase2.SchemaHash {
		t.Fatalf("hash inestable: %q vs %q", resBase.SchemaHash, resBase2.SchemaHash)
	}
	_, resH1 := jsonlScanDir(t, filepath.Join(fxDocDir, "h1-dedup"), JSONLScanOptions{}, goldenNowMS)
	if resH1.SchemaHash == resBase.SchemaHash {
		t.Error("shapes distintos (base vs h1-dedup) produjeron el mismo hash")
	}
}

// --- Validación estricta de params (§3.1) ---

func TestJSONLValidacionParams(t *testing.T) {
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos embebidos: %v %v", err, errs)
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
		m.Params = cloneParams(m.Params) // copia profunda: los params del embebido no se contaminan
		mutate(&m)
		if _, err := NewJSONLScan(m, DefaultThresholds()); err == nil {
			t.Errorf("caso %s: params inválidos ACEPTADOS (validación estricta §3.1)", name)
		}
	}
	// El manifiesto embebido, intacto, SÍ carga.
	if _, err := NewJSONLScan(*ms["claude-code"], DefaultThresholds()); err != nil {
		t.Fatalf("manifiesto embebido de claude-code rechazado: %v", err)
	}
}

// mkUsage construye un objeto usage documental (H3) para líneas de test.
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
// burned ~2 % CPU for a storm the design budgets at < 2 % absolute and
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
