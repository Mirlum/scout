package cli

// Tests de `mirlum export` (paso 5, §7/A3): histórico completo con
// --json/--csv, filtros (harness/agente/rango de fechas), redact respetado
// (project_hash como hash, jamás rutas; attrs solo-métricas; cursors jamás)
// y permisos de error (buffer inexistente, versión futura).

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
)

// buildExportBuffer construye un buffer con 2 harnesses, raíces/hijas,
// samples viejas y rollup (C5) para los volcados.
func buildExportBuffer(t *testing.T, ps paths.PathSet) {
	t.Helper()
	now := time.Now()
	vieja := now.Add(-5 * 24 * time.Hour).UnixMilli() // fuera de la ventana activa de status (A3: histórico → export)
	fresca := now.Add(-time.Minute).UnixMilli()
	st := writeBuffer(t, ps,
		[]store.AgentRow{
			agentRow("opencode:aa11:sesA", "opencode", "", vieja),
			agentRow("opencode:aa11:sesAchild", "opencode", "opencode:aa11:sesA", vieja),
			agentRow("claude-code:bb22:uuidB", "claude-code", "", fresca),
		},
		[]model.Sample{
			sampleOf("opencode:aa11:sesA", vieja, model.EstadoOK, "actividad", 500, map[string]any{"directory_hash": "d1", "project_id_hash": "p1", "status_reason": "actividad"}),
			sampleOf("opencode:aa11:sesAchild", vieja, model.EstadoWarning, "presupuesto_warning", 60, nil),
			sampleOf("claude-code:bb22:uuidB", fresca, model.EstadoOK, "actividad", 7, nil),
		})
	// Rollup viejo (la serie larga que sobrevive a la poda del crudo, C5).
	bucket := vieja - vieja%3_600_000
	if err := st.PersistCycle(context.Background(), nil, nil, nil,
		[]store.RollupDelta{{BucketStart: bucket, AgentID: "opencode:aa11:sesA", TokensIn: 300, TokensOut: 200, CostUSD: ptrFloat(0.4), MaxEstado: model.EstadoOK, Samples: 3}},
		nil, nil); err != nil {
		t.Fatalf("rollup: %v", err)
	}
}

func exportRun(t *testing.T, ps paths.PathSet, opts ExportOptions) (string, error) {
	t.Helper()
	var out, errw bytes.Buffer
	err := runExport(context.Background(), ps, defaultCfg(), opts, &out, &errw)
	return out.String(), err
}

func TestExportJSONLEstructura(t *testing.T) {
	ps := tmpPathSet(t)
	buildExportBuffer(t, ps)
	out, err := exportRun(t, ps, ExportOptions{Format: "jsonl"})
	if err != nil {
		t.Fatalf("export jsonl: %v", err)
	}
	var kinds []string
	var agents, samples, rollups int
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var rec exportRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("línea no JSONL: %v\n%s", err, line)
		}
		kinds = append(kinds, rec.Kind)
		switch rec.Kind {
		case "agent":
			agents++
			if rec.ParentAgentID == "" && rec.AgentID == "opencode:aa11:sesAchild" {
				t.Fatalf("la fila agent de la hija sin parent_agent_id (D6/X2): %+v", rec)
			}
		case "sample":
			samples++
			if rec.Estado == "" || rec.Confidence == "" {
				t.Fatalf("sample sin estado/confidence (§1.5): %+v", rec)
			}
			if rec.Ts == "" {
				t.Fatalf("sample sin ts RFC3339: %+v", rec)
			}
		case "rollup":
			rollups++
			if rec.TokensIn+rec.TokensOut != 500 || rec.CostUSD == nil || *rec.CostUSD < 0.39 {
				t.Fatalf("rollup mal: %+v", rec)
			}
		}
	}
	if agents != 3 || samples != 3 || rollups != 1 {
		t.Fatalf("conteos agents=%d samples=%d rollups=%d, want 3/3/1", agents, samples, rollups)
	}
	if len(kinds) == 0 || kinds[0] != "export" {
		t.Fatalf("la primera línea no es la cabecera kind=export: %v", kinds)
	}
}

func TestExportCSVEstructura(t *testing.T) {
	ps := tmpPathSet(t)
	buildExportBuffer(t, ps)
	out, err := exportRun(t, ps, ExportOptions{Format: "csv"})
	if err != nil {
		t.Fatalf("export csv: %v", err)
	}
	r := csv.NewReader(strings.NewReader(out))
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("csv inválido: %v", err)
	}
	if len(rows) == 0 || len(rows[0]) != len(csvColumns) {
		t.Fatalf("cabecera csv %d columnas, want %d", len(rows[0]), len(csvColumns))
	}
	kinds := map[string]int{}
	for _, row := range rows[1:] {
		kinds[row[0]]++
	}
	if kinds["agent"] != 3 || kinds["sample"] != 3 || kinds["rollup"] != 1 {
		t.Fatalf("kinds csv = %v, want agent:3 sample:3 rollup:1", kinds)
	}
}

func TestExportFiltros(t *testing.T) {
	ps := tmpPathSet(t)
	buildExportBuffer(t, ps)

	// Filtro por harness exacto.
	out, err := exportRun(t, ps, ExportOptions{Format: "jsonl", Harness: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "claude-code") {
		t.Fatalf("el filtro harness no excluyó a claude-code:\n%s", out)
	}

	// Filtro por substring de agent_id.
	out, err = exportRun(t, ps, ExportOptions{Format: "jsonl", Agent: "sesAchild"})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var rec exportRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("línea no JSONL: %v", err)
		}
		if rec.AgentID != "" {
			ids[rec.AgentID] = true
		}
	}
	for id := range ids {
		if id != "opencode:aa11:sesAchild" {
			t.Fatalf("el filtro agent dejó pasar %q (want solo sesAchild)", id)
		}
	}
	if len(ids) == 0 {
		t.Fatal("el filtro agent excluyó TODO")
	}

	// Rango de fechas (--since duración): solo lo fresco (claude-code).
	out, err = exportRun(t, ps, ExportOptions{Format: "jsonl", Since: "24h"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "sesA") {
		t.Fatalf("--since 24h incluyó muestras de hace 5 días:\n%s", out)
	}
	if !strings.Contains(out, "uuidB") {
		t.Fatalf("--since 24h excluyó lo fresco:\n%s", out)
	}
}

// TestExportRedactRespetado (§6.2): lo que sale ya salió redactado en la
// ESCRITURA — los project_hash/directory_hash van COMO HASH (jamás se
// resuelven), attrs solo-métricas y los cursors internos (C4) no aparecen.
func TestExportRedactRespetado(t *testing.T) {
	ps := tmpPathSet(t)
	buildExportBuffer(t, ps)
	out, err := exportRun(t, ps, ExportOptions{Format: "jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	// El fixture de redacción: ninguna ruta/slug en claro en la salida.
	for _, prohibido := range []string{"C:\\", "/home/", "users", "projects"} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(prohibido)) {
			t.Fatalf("ruta en claro %q en el volcado (§6.2):\n%s", prohibido, out)
		}
	}
	if !strings.Contains(out, "directory_hash") {
		t.Fatal("el hash de directory no viaja (la correlación local se pierde en el export)")
	}
	if strings.Contains(out, `"fuente"`) || strings.Contains(out, "cursors") {
		t.Fatal("cursors (internos, C4) no deben exportarse")
	}
}

// TestExportSinBufferMensajeClaro: sin buffer → mensaje claro (nunca
// stacktrace); export NO escanea (solo status tiene camino frío).
func TestExportSinBufferMensajeClaro(t *testing.T) {
	ps := tmpPathSet(t)
	_, err := exportRun(t, ps, ExportOptions{Format: "jsonl"})
	if err == nil {
		t.Fatal("export sin buffer no falló")
	}
	if !strings.Contains(err.Error(), "no hay buffer") || !strings.Contains(err.Error(), "watch") {
		t.Fatalf("sin el mensaje claro de permisos: %v", err)
	}
}

// TestExportVersionFutura: mensaje claro del store.
func TestExportVersionFutura(t *testing.T) {
	ps := tmpPathSet(t)
	writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:v", "opencode", "", timeNowMS())},
		[]model.Sample{sampleOf("a:root:v", timeNowMS(), model.EstadoOK, "actividad", 1, nil)})
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta("schema_version", "9.9.9"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	_, err = exportRun(t, ps, ExportOptions{Format: "jsonl"})
	if err == nil || !strings.Contains(err.Error(), "schema_version desajustado") {
		t.Fatalf("sin el mensaje claro del store (§5): %v", err)
	}
}

// TestParseRangeExport: --since/--until aceptan duración y RFC3339; basura →
// error claro (exit 2 del §7 vía cobra).
func TestParseRangeExport(t *testing.T) {
	now := time.Now()
	s, u, err := parseRange(now, "24h", "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatalf("parseRange válidos: %v", err)
	}
	if s != now.Add(-24*time.Hour).UnixMilli() {
		t.Fatalf("since=%d", s)
	}
	if u != 1767225600000 { // 2026-01-01T00:00:00Z en epoch ms
		t.Fatalf("until=%d", u)
	}
	if _, _, err := parseRange(now, "ayer", ""); err == nil {
		t.Fatal("--since basura aceptada (§7: uso incorrecto → error claro)")
	}
}
