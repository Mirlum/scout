package main

// Generator of DOCUMENTARY claude-code fixtures (§9.1/§9.2 v1.5, §12 step
// 7). The development host does NOT have claude-code installed (ORD v1.3):
// the SHAPES come from the design's documentary analysis (§2.1, H1–H6) and
// from verified public sources of the JSONL transcript format (see each
// case's README). The CONTENT is 100 % synthetic; the secrets are FAKE and
// are planted on purpose for the D1 canary (§9.2).
//
// The fixtures stay marked `schema_unverified` until a real capture:
// `doctor` reports it (§9.3, honest note). The golden
// (manifest-expected.json) is NOT written by this generator: the test
// generates it with SCOUT_GOLDEN_UPDATE=1 (repo pattern).
//
// Cases (§9.1/§9.2):
//   base          full transcript: assistant/user/system + bookkeeping
//                 (known_discarded H5), turns with dedupable usage (H1).
//   h1-dedup      the SAME message.id on N lines with usage that evolves →
//                 LAST value wins (H1, star assertion).
//   h2-subagents  session with subagents/ (2 subagent files, isSidechain
//                 true, toolUseResult.agentId link) + another session WITHOUT
//                 subagents/ (absence = data, H6e).
//   r13-robustez  BOM + CRLF, giant line, malformed line WITH secret
//                 (D1 canary), unknown type (unknown_lines), non-
//                 transcripts tolerated in the slug dir (H6d) and LAST
//                 truncated line (concurrent append, R13d).
//   resume        the SAME session-uuid with timestamps days apart
//                 (H5: resume REOPENS the file; no terminal record).
//   h2-sessionid-ajeno  subagent whose lines carry a sessionId DIFFERENT
//                 from the dir uuid (transcript copies/resumes): the
//                 identity comes from the H2 LAYOUT, never from the line.
//
// Run:  go run testdata/fixtures/claude-code/0.0.0-doc/gen/gen.go

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	docVersion = "0.0.0-doc"

	baseUUID   = "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d"
	h1UUID     = "b2c3d4e5-f6a7-4b2c-9d3e-4f5a6b7c8d9e"
	h2RootA    = "c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a"
	h2RootB    = "d4e5f6a7-b8c9-4d4e-8f5a-6b7c8d9e0a1b"
	r13UUID    = "e5f6a7b8-c9d0-4e5f-8a6b-7c8d9e0a1b2c"
	resumeUUID = "f6a7b8c9-d0e1-4f6a-8b7c-8d9e0a1b2c3d"

	agentA = "7f3a9b01" // subagent agentId (file name, H2)
	agentB = "2c8e4d55"
	agentC = "5e4d3c2b" // agentId of the subagent in the h2-sessionid-ajeno case

	h2Mentiroso = "a7b8c9d0-e1f2-4a7b-8c9d-0e1f2a3b4c5d" // uuid of the root DIR (NATIVE identity, H2)
	h2Ajeno     = "0a1b2c3d-4e5f-4a6b-8c9d-7e6f5a4b3c2d" // LIAR sessionId of the subagent's lines (copy/resume)

	version = "2.1.9" // of the CLI that writes the lines (drift input, H3)
	cwdDemo = "/home/dev/CLIENTES/proyecto-demo"

	// Markers of the D1 canary (§9.2): FAKE secrets planted on purpose;
	// the test asserts they NEVER appear in parser output, buffer or logs.
	markerSK     = "sk-fake-CANARY_Kj8mQ2xZ"
	markerMGF    = "mgf_fake_CANARIO_xR9s"
	markerPass   = "p4ssCANARIO-7k2mQ"
	markerPrompt = "TRANSCRIPT_CANARIO_9f3d"
	markerBearer = "FAKE_CANARIO_TOKEN_lq2m"
	markerMail   = "correo@cliente-interno.com"
	markerCWD    = "/home/dev/CLIENTES/acme-corp"
	markerGit    = "gitfix/CANARIO-branch"
)

var outRoot = filepath.Join("testdata", "fixtures", "claude-code", docVersion)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
	fmt.Println("documentary fixtures generated in", outRoot)
}

func run() error {
	if err := os.MkdirAll(outRoot, 0o755); err != nil {
		return err
	}
	if err := writeBase(); err != nil {
		return err
	}
	if err := writeH1(); err != nil {
		return err
	}
	if err := writeH2(); err != nil {
		return err
	}
	if err := writeH2SessionIdAjeno(); err != nil {
		return err
	}
	if err := writeR13(); err != nil {
		return err
	}
	return writeResume()
}

// --- line constructors (documentary shape, §2.1 H3/H5) ---

func line(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func ctxObj(extra map[string]any) map[string]any {
	o := map[string]any{
		"timestamp":   "2026-11-20T10:00:00.000Z",
		"sessionId":   baseUUID,
		"cwd":         cwdDemo,
		"gitBranch":   "main",
		"version":     version,
		"isSidechain": false,
	}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func assistantObj(extra map[string]any) map[string]any {
	o := map[string]any{
		"type":        "assistant",
		"timestamp":   "2026-11-20T10:00:20.000Z",
		"message":     nil,
		"isSidechain": false,
	}
	msg := map[string]any{
		"role":    "assistant",
		"model":   "claude-sonnet-4-5",
		"content": []any{},
		"usage":   nil,
	}
	o["message"] = msg
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func usageObj(in, out, cacheRead, cacheCreation int64) map[string]any {
	return map[string]any{
		"input_tokens":                in,
		"output_tokens":               out,
		"cache_read_input_tokens":     cacheRead,
		"cache_creation_input_tokens": cacheCreation,
	}
}

func textBlock(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func toolUseBlock(id, name string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{"cmd": "sintetico"}}
}

// writeJSONL writes a transcript: optional BOM at the start, LF or CRLF
// separator, and an optional final truncated fragment (WITHOUT terminator,
// R13d).
func writeJSONL(path string, lines [][]byte, bom, crlf bool, truncatedTail []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	sep := "\n"
	if crlf {
		sep = "\r\n"
	}
	var b strings.Builder
	if bom {
		b.Write([]byte{0xEF, 0xBB, 0xBF})
	}
	for i, ln := range lines {
		if i > 0 {
			b.WriteString(sep)
		}
		b.Write(ln)
	}
	if truncatedTail != nil {
		// Last truncated line: WITHOUT terminator (concurrent append, R13d).
		if len(lines) > 0 {
			b.WriteString(sep)
		}
		b.Write(truncatedTail)
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// --- base case ---

func writeBase() error {
	dir := filepath.Join(outRoot, "base")
	var lines [][]byte
	// Known-but-discarded bookkeeping (H5): does NOT inflate unknown_lines.
	lines = append(lines, line(map[string]any{
		"type": "file-history-snapshot", "timestamp": "2026-11-20T09:59:58.000Z",
		"sessionId": baseUUID, "cwd": cwdDemo, "version": version,
	}))
	lines = append(lines, line(map[string]any{
		"type": "summary", "summary": "Plan del turno demo", "leafUuid": baseUUID,
	}))
	// Human prompt (double user semantics, H5).
	lines = append(lines, line(ctxObj(map[string]any{
		"type": "user", "message": map[string]any{"role": "user", "content": "Corrige el test que falla y explica el cambio"},
	})))
	// Turn msg_01: THREE assistant lines with the SAME usage (real H1: one
	// per stream block) — the dedup counts the usage ONCE.
	for i, block := range []any{
		textBlock("Reviso el test fallido y aplico el fix"),
		toolUseBlock("toolu_01", "Bash"),
		toolUseBlock("toolu_02", "Read"),
	} {
		o := assistantObj(map[string]any{"uuid": fmt.Sprintf("u-assist-01-%d", i)})
		msg := o["message"].(map[string]any)
		msg["id"] = "msg_01_turn_api"
		msg["content"] = []any{block}
		msg["usage"] = usageObj(120, 45, 3000, 1500)
		lines = append(lines, line(o))
	}
	// tool_result (double user semantics, H5): top-level toolUseResult.
	lines = append(lines, line(ctxObj(map[string]any{
		"type": "user",
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_01", "is_error": false, "content": "ok"},
		}},
		"toolUseResult": map[string]any{"stdout": "2 passed", "exitCode": 0},
	})))
	// Turn msg_02: one line, another usage (another message.id → accumulates).
	o := assistantObj(map[string]any{"uuid": "u-assist-02"})
	msg := o["message"].(map[string]any)
	msg["id"] = "msg_02_turn_api"
	msg["content"] = []any{textBlock("Fix aplicado; el test pasa")}
	msg["usage"] = usageObj(80, 30, 100, 50)
	lines = append(lines, line(o))
	// system (structural, no metrics).
	lines = append(lines, line(map[string]any{
		"type": "system", "subtype": "hook", "level": "info", "durationMs": 12,
		"timestamp": "2026-11-20T10:01:30.000Z", "sessionId": baseUUID, "version": version,
	}))
	// Remaining documented bookkeeping (H5).
	for _, t := range []string{"attachment", "ai-title", "custom-title", "agent-name", "permission-mode"} {
		lines = append(lines, line(map[string]any{"type": t, "timestamp": "2026-11-20T10:01:31.000Z", "sessionId": baseUUID}))
	}
	return writeJSONL(filepath.Join(dir, baseUUID+".jsonl"), lines, false, false, nil)
}

// --- case H1: dedup by message.id (last value wins) ---

func writeH1() error {
	dir := filepath.Join(outRoot, "h1-dedup")
	var lines [][]byte
	lines = append(lines, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h1UUID,
		"message": map[string]any{"role": "user", "content": "Dame el estado del build"},
	})))
	// The SAME message.id on 3 assistant lines with usage that EVOLVES
	// (counters are finalized when the turn completes): LAST value wins.
	evolution := []struct{ in, out, cr, cc int64 }{
		{100, 10, 5, 1},
		{200, 20, 6, 2},
		{300, 30, 7, 3},
	}
	for i, u := range evolution {
		o := assistantObj(map[string]any{"uuid": fmt.Sprintf("u-h1-%d", i)})
		msg := o["message"].(map[string]any)
		msg["id"] = "msg_h1_mismo_id"
		msg["content"] = []any{textBlock(fmt.Sprintf("bloque %d", i+1))}
		msg["usage"] = usageObj(u.in, u.out, u.cr, u.cc)
		lines = append(lines, line(o))
		if i < len(evolution)-1 {
			lines = append(lines, line(ctxObj(map[string]any{
				"type": "user", "sessionId": h1UUID,
				"message": map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "toolu_x", "content": "ok"},
				}},
			})))
		}
	}
	// A naive sum would give in=600/out=60: the dedup gives in=300/out=30.
	return writeJSONL(filepath.Join(dir, h1UUID+".jsonl"), lines, false, false, nil)
}

// --- case H2: subagents (+ absence of subagents/ = data) ---

func writeH2() error {
	dir := filepath.Join(outRoot, "h2-subagents")

	// Root A: plants TWO subagents (toolUseResult.agentId link, H2).
	var a [][]byte
	a = append(a, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2RootA,
		"message": map[string]any{"role": "user", "content": "Revisa los dos módulos en paralelo"},
	})))
	o := assistantObj(map[string]any{"uuid": "u-a1"})
	msg := o["message"].(map[string]any)
	msg["id"] = "msg_a1"
	msg["content"] = []any{toolUseBlock("toolu_spawn_a", "Agent")}
	msg["usage"] = usageObj(60, 15, 200, 100)
	a = append(a, line(o))
	a = append(a, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2RootA,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_spawn_a", "content": "subagente terminado"},
		}},
		"toolUseResult": map[string]any{"agentId": agentA, "usage": map[string]any{"total_tokens": 5}},
	})))
	o = assistantObj(map[string]any{"uuid": "u-a2"})
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_a2"
	msg["content"] = []any{toolUseBlock("toolu_spawn_b", "Agent")}
	msg["usage"] = usageObj(60, 15, 200, 100)
	a = append(a, line(o))
	a = append(a, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2RootA,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_spawn_b", "content": "subagente terminado"},
		}},
		"toolUseResult": map[string]any{"agentId": agentB},
	})))
	o = assistantObj(map[string]any{"uuid": "u-a3"})
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_a3"
	msg["content"] = []any{textBlock("Integro los resultados de ambos subagentes")}
	msg["usage"] = usageObj(40, 12, 50, 25)
	a = append(a, line(o))
	if err := writeJSONL(filepath.Join(dir, h2RootA+".jsonl"), a, false, false, nil); err != nil {
		return err
	}

	// Subagent A (isSidechain true; agentId = file name, H2).
	var sa [][]byte
	sa = append(sa, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2RootA, "agentId": agentA, "isSidechain": true, "sourceToolAssistantUUID": nil,
		"message": map[string]any{"role": "user", "content": "Revisa el módulo A"},
	})))
	o = assistantObj(map[string]any{"uuid": "u-sa1", "agentId": agentA, "isSidechain": true})
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_sa1"
	msg["content"] = []any{textBlock("Módulo A revisado")}
	msg["usage"] = usageObj(90, 25, 400, 200)
	sa = append(sa, line(o))
	if err := writeJSONL(filepath.Join(dir, h2RootA, "subagents", "agent-"+agentA+".jsonl"), sa, false, false, nil); err != nil {
		return err
	}

	// Subagent B.
	var sb [][]byte
	o = assistantObj(map[string]any{"uuid": "u-sb1", "agentId": agentB, "isSidechain": true, "sessionId": h2RootA, "cwd": cwdDemo})
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_sb1"
	msg["content"] = []any{textBlock("Módulo B revisado")}
	msg["usage"] = usageObj(70, 18, 300, 150)
	sb = append(sb, line(o))
	if err := writeJSONL(filepath.Join(dir, h2RootA, "subagents", "agent-"+agentB+".jsonl"), sb, false, false, nil); err != nil {
		return err
	}

	// Root B: WITHOUT subagents/ — the absence is DATA (H6e), not an error.
	var b [][]byte
	b = append(b, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2RootB,
		"message": map[string]any{"role": "user", "content": "Sesión sin subagentes"},
	})))
	o = assistantObj(map[string]any{"uuid": "u-b1"})
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_b1"
	msg["content"] = []any{textBlock("Respuesta directa")}
	msg["usage"] = usageObj(55, 20, 120, 60)
	b = append(b, line(o))
	return writeJSONL(filepath.Join(dir, h2RootB+".jsonl"), b, false, false, nil)
}

// --- case H2-sessionId: the subagent lines' sessionId ≠ the dir uuid
// (transcript copies/resumes): the identity comes from the H2 LAYOUT
// (parent dir uuid), NEVER from the line ---

func writeH2SessionIdAjeno() error {
	dir := filepath.Join(outRoot, "h2-sessionid-ajeno")

	// Root: ALL its lines carry sessionId = the file's uuid (the normal
	// case); subagent spawn with the VERIFIED link (toolUseResult.agentId).
	var r [][]byte
	r = append(r, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2Mentiroso,
		"message": map[string]any{"role": "user", "content": "Lanza el subagente"},
	})))
	o := assistantObj(map[string]any{"uuid": "u-ly1", "sessionId": h2Mentiroso})
	msg := o["message"].(map[string]any)
	msg["id"] = "msg_ly1"
	msg["content"] = []any{toolUseBlock("toolu_spawn_c", "Agent")}
	msg["usage"] = usageObj(50, 12, 180, 90)
	r = append(r, line(o))
	r = append(r, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2Mentiroso,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_spawn_c", "content": "subagente terminado"},
		}},
		"toolUseResult": map[string]any{"agentId": agentC},
	})))
	if err := writeJSONL(filepath.Join(dir, h2Mentiroso+".jsonl"), r, false, false, nil); err != nil {
		return err
	}

	// Subagent under the dir <h2Mentiroso>/subagents/: ITS lines carry a
	// sessionId DIFFERENT from the dir uuid (transcript copy/resume).
	// Identity does NOT use it: the native id is '<dir-uuid>/<agentId>'.
	var s [][]byte
	s = append(s, line(ctxObj(map[string]any{
		"type": "user", "sessionId": h2Ajeno, "agentId": agentC, "isSidechain": true, "sourceToolAssistantUUID": nil,
		"message": map[string]any{"role": "user", "content": "Trabajo del subagente"},
	})))
	o = assistantObj(map[string]any{"uuid": "u-ly2", "agentId": agentC, "isSidechain": true, "sessionId": h2Ajeno})
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_ly2"
	msg["content"] = []any{textBlock("Trabajo hecho")}
	msg["usage"] = usageObj(80, 20, 300, 150)
	s = append(s, line(o))
	return writeJSONL(filepath.Join(dir, h2Mentiroso, "subagents", "agent-"+agentC+".jsonl"), s, false, false, nil)
}

// --- case R13: JSONL parser robustness (BOM/CRLF/giant/malformed/
// truncated/unknown/non-transcripts) + D1 canary ---

func writeR13() error {
	dir := filepath.Join(outRoot, "r13-robustez")
	var lines [][]byte

	// 1) Human prompt with markers in the CONTENT (never extracted, §6.2):
	// the canary sweeps that NOTHING survives the pipeline.
	u := ctxObj(map[string]any{
		"type": "user", "sessionId": r13UUID, "cwd": markerCWD, "gitBranch": markerGit,
		"message": map[string]any{"role": "user", "content": "Revisa esto: " + markerPrompt + " y escribe a " + markerMail},
	})
	lines = append(lines, line(u))

	// 2) Turn msg_01 with text containing markers (content — never extracted).
	o := assistantObj(map[string]any{"uuid": "u-r1", "sessionId": r13UUID})
	msg := o["message"].(map[string]any)
	msg["id"] = "msg_r1"
	msg["content"] = []any{textBlock("nota interna con " + markerMGF + " y Bearer " + markerBearer)}
	msg["usage"] = usageObj(150, 40, 800, 300)
	lines = append(lines, line(o))

	// 3) tool_result with a secret in toolUseResult.stdout (never extracted).
	lines = append(lines, line(ctxObj(map[string]any{
		"type": "user", "sessionId": r13UUID,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_r1", "content": "salida"},
		}},
		"toolUseResult": map[string]any{"stdout": "token: " + markerPass, "exitCode": 0},
	})))

	// 4) GIANT LINE (~600 KB with fictional content inside — R13a: the
	// parser NEVER loads the whole file; only the current line).
	giant := assistantObj(map[string]any{"uuid": "u-r2", "sessionId": r13UUID})
	msg = giant["message"].(map[string]any)
	msg["id"] = "msg_r2"
	msg["content"] = []any{textBlock(strings.Repeat("PADDING_GIGANTE_0123456789", 26000))}
	msg["usage"] = usageObj(200, 60, 900, 350)
	lines = append(lines, line(giant))

	// 5) MALFORMED LINE with FAKE SECRETS (D1 canary, §9.2): parsing fails
	// and the error records offset+hash, NEVER the raw line.
	malformed := []byte(`{"type":"user","api_key":"` + markerSK + `","password":"` + markerPass + `","note":"`)
	lines = append(lines, malformed)

	// 6) UNKNOWN entry type (H5: inflate unknown_lines; input to
	// schema_drift — not in known_discarded).
	lines = append(lines, line(map[string]any{
		"type": "future-entry-9x", "timestamp": "2026-11-20T10:02:10.000Z", "sessionId": r13UUID,
	}))

	// 7) Last valid turn (msg_r3).
	o = assistantObj(map[string]any{"uuid": "u-r3", "sessionId": r13UUID})
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_r3"
	msg["content"] = []any{textBlock("turno final")}
	msg["usage"] = usageObj(30, 8, 40, 20)
	lines = append(lines, line(o))

	// 8) LAST TRUNCATED LINE (concurrent append, R13d): WITHOUT terminator.
	tail := []byte(`{"type":"assistant","sessionId":"` + r13UUID + `","message":{"id":"msg_r9","usage":{"input_tokens":999`)

	if err := writeJSONL(filepath.Join(dir, r13UUID+".jsonl"), lines, true, true, tail); err != nil {
		return err
	}

	// 9) Non-transcripts in the slug dir (H6d: tolerated without alarm).
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("notas del proyecto (non-transcript)\n"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "debug-log.jsonl"), []byte("{\"not\":\"un-transcript\"}\n"), 0o644); err != nil {
		return err
	}

	// 10) planted.json of the D1 canary (§9.2): the exact markers that the
	// test sweeps in the parser output, the buffer and the logs.
	planted := map[string]any{
		"doc": "Marcadores falsos sembrados DELIBERADAMENTE en el transcript (§9.2, D1). El canario JSONL barre la salida del parser (samples/attrs/agents/cursors/errores), los bytes crudos del buffer y el log capturado: NINGUNO de estos marcadores puede aparecer. El secreto de la línea malformada jamás se registra (D1: offset+hash, no línea cruda).",
		"markers": []string{
			markerSK, markerMGF, markerPass, markerPrompt,
			markerBearer, markerMail, markerCWD, markerGit,
		},
	}
	b, _ := json.MarshalIndent(planted, "", "  ")
	return os.WriteFile(filepath.Join(dir, "planted.json"), append(b, '\n'), 0o644)
}

// --- case resume: the SAME session-uuid days apart (H5) ---

func writeResume() error {
	dir := filepath.Join(outRoot, "resume")
	var lines [][]byte
	// Day 1 (2026-11-18): turn msg_res1.
	u := ctxObj(map[string]any{
		"type": "user", "sessionId": resumeUUID, "timestamp": "2026-11-18T09:00:00.000Z",
		"message": map[string]any{"role": "user", "content": "Empieza la migración"},
	})
	lines = append(lines, line(u))
	o := assistantObj(map[string]any{"uuid": "u-res1", "sessionId": resumeUUID})
	o["timestamp"] = "2026-11-18T09:02:00.000Z"
	msg := o["message"].(map[string]any)
	msg["id"] = "msg_res1"
	msg["content"] = []any{textBlock("Migración iniciada")}
	msg["usage"] = usageObj(110, 35, 600, 250)
	lines = append(lines, line(o))
	// Day 2 (2026-12-01, seconds before the golden's frozen "now"): the
	// RESUME REOPENS the same file (H5): the JSONL spans DAYS; there is NO
	// "final result" entry (no terminal record: "finished" = mtime). The
	// second segment falls inside the activity threshold → the source
	// derives OK/recent_activity (the other cases are historical).
	u2 := ctxObj(map[string]any{
		"type": "user", "sessionId": resumeUUID, "timestamp": "2026-12-01T01:59:30.000Z",
		"message": map[string]any{"role": "user", "content": "Continúa donde quedó"},
	})
	lines = append(lines, line(u2))
	o = assistantObj(map[string]any{"uuid": "u-res2", "sessionId": resumeUUID})
	o["timestamp"] = "2026-12-01T01:59:55.000Z"
	msg = o["message"].(map[string]any)
	msg["id"] = "msg_res2"
	msg["content"] = []any{textBlock("Continuado")}
	msg["usage"] = usageObj(95, 28, 500, 210)
	lines = append(lines, line(o))
	return writeJSONL(filepath.Join(dir, resumeUUID+".jsonl"), lines, false, false, nil)
}
