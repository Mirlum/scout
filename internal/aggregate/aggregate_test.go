package aggregate

// Tests del paso 4: intervalos/deltas, truncado 8 KB (S6a, vía store) y cap
// del estado de dedup (H1) con consolidación.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"agentwatch/internal/harness/model"
	"agentwatch/internal/harness/parse"
)

func mkSample(agentID string, ts int64, in, out int64, cost float64, hasCost bool) model.Sample {
	attrs := map[string]any{}
	if in != 0 || out != 0 {
		// float64: los attrs viajan por JSON (como en samples.attrs, §5) —
		// CumulativeOf extrae con el mismo shape que la DB.
		attrs["tokens_input"] = float64(in)
		attrs["tokens_output"] = float64(out)
	}
	if hasCost {
		attrs["cost_usd"] = float64(cost)
	}
	var tok *int64
	if in != 0 || out != 0 {
		t := in + out
		tok = &t
	}
	return model.Sample{
		AgentID: agentID, Ts: ts, Tokens: tok,
		Estado: model.EstadoOK, Confidence: model.ConfidenceMeasured,
		Reason: "actividad_reciente", Attrs: attrs,
	}
}

// TestDeltasContraAcumulados: los parsers emiten ACUMULADOS por sesión (R14
// session_v2_columns / H1 sumUsage); el rollup necesita el consumo DEL
// PERIODO: delta = cum(muestra) − cum(muestra anterior del agente).
func TestDeltasContraAcumulados(t *testing.T) {
	agent := "opencode:opencode.db:ses_1"
	t1 := int64(3_900_000_000)
	t2 := t1 + 1000
	t3 := int64(7_500_000_000)

	var prev Cumulative
	// Primera muestra: baseline 0 → delta = acumulado completo (consumo
	// histórico atribuido al primer bucket del agente).
	d1 := DeltaOf(prev, mkSample(agent, t1, 100, 50, 0.25, true))
	if d1.TokensIn != 100 || d1.TokensOut != 50 || d1.Cost != 0.25 {
		t.Fatalf("delta1 = %+v, want in=100 out=50 cost=0.25", d1)
	}
	if d1.BucketStart != HourBucket(t1) {
		t.Fatalf("bucket1 = %d, want %d (alineación horaria)", d1.BucketStart, HourBucket(t1))
	}
	prev = CumulativeOf(mkSample(agent, t1, 100, 50, 0.25, true))
	// Segunda muestra (mismo bucket, más consumo): delta del periodo.
	d2 := DeltaOf(prev, mkSample(agent, t2, 300, 100, 0.75, true))
	if d2.TokensIn != 200 || d2.TokensOut != 50 || d2.Cost != 0.5 {
		t.Fatalf("delta2 = %+v, want in=200 out=50 cost=0.5", d2)
	}
	prev = CumulativeOf(mkSample(agent, t2, 300, 100, 0.75, true))
	// Tercera en OTRO bucket: delta propio, bucket propio.
	d3 := DeltaOf(prev, mkSample(agent, t3, 310, 100, 0.75, true))
	if d3.TokensIn != 10 || d3.TokensOut != 0 || d3.BucketStart != HourBucket(t3) {
		t.Fatalf("delta3 = %+v, want in=10 out=0 bucket=%d", d3, HourBucket(t3))
	}
}

// TestDeltaNegativoClamp: un estado reiniciado (transcript reescrito bajo el
// cursor, R13) hace RETROCEDER el acumulado — el delta se clampa a 0: esos
// tokens ya fueron contados bajo la serie anterior.
func TestDeltaNegativoClamp(t *testing.T) {
	agent := "claude-code:s1.jsonl:s1"
	prev := Cumulative{In: 500, Out: 200}
	d := DeltaOf(prev, mkSample(agent, 1000, 100, 50, 0, false))
	if d.TokensIn != 0 || d.TokensOut != 0 {
		t.Fatalf("delta negativo = in=%d out=%d, want 0/0 (clamp)", d.TokensIn, d.TokensOut)
	}
}

// TestDeltaSinDesgloseTotalEnIn: sin desglose en attrs, el total va a
// tokens_in (§5 rollup: "desglose si la fuente lo provee (attrs); si no,
// total en tokens_in").
func TestDeltaSinDesgloseTotalEnIn(t *testing.T) {
	s := model.Sample{
		AgentID: "x", Ts: 1000, Estado: model.EstadoOK, Confidence: model.ConfidenceMeasured,
		Reason: "actividad_reciente",
	}
	tok := int64(777)
	s.Tokens = &tok
	d := DeltaOf(Cumulative{}, s)
	if d.TokensIn != 777 || d.TokensOut != 0 {
		t.Fatalf("delta sin desglose = %+v, want in=777 out=0", d)
	}
}

// TestSinCostoNoAparece: cost_source: none (H3) → sin costo en el delta.
func TestSinCostoNoAparece(t *testing.T) {
	d := DeltaOf(Cumulative{}, mkSample("x", 1000, 10, 5, 0, false))
	if d.HasCost {
		t.Fatalf("delta con costo sin fuente: %+v (cost_source none, H3)", d)
	}
}

// TestOutboxKinds: kind por estado (§5); los UNKNOWN de schema son 'drift';
// stale/daemon_not_running JAMÁS se persisten (C1: evaluación en lectura).
func TestOutboxKinds(t *testing.T) {
	cases := []struct {
		estado model.Estado
		reason string
		want   string
	}{
		{model.EstadoOK, "actividad_reciente", "sample"},
		{model.EstadoWarning, "running_sin_avance", "warning"},
		{model.EstadoCritical, "agent_turn_failed", "critical"},
		{model.EstadoUnknown, string(model.ReasonSchemaDrift), "drift"},
		{model.EstadoUnknown, string(model.ReasonSchemaUnverified), "drift"},
		{model.EstadoUnknown, string(model.ReasonSourceUnreadable), "sample"},
	}
	for _, tc := range cases {
		s := model.Sample{AgentID: "x", Estado: tc.estado, Reason: tc.reason, Confidence: model.ConfidenceMeasured}
		if got := OutboxKind(s); got != tc.want {
			t.Errorf("OutboxKind(%s/%s) = %s, want %s", tc.estado, tc.reason, got, tc.want)
		}
	}
}

// TestBudgetEval: WARNING por consumo sobre umbral y CRITICAL por
// presupuesto agotado (§1.5); SOLO eleva — el CRITICAL por fallo de agente
// (E1) no se baja.
func TestBudgetEval(t *testing.T) {
	b := Budget{WindowMS: 24 * 3_600_000, WarningTokens: 100, CriticalTokens: 1000, WarningCost: 1.0, CriticalCost: 10.0}
	peque := mkSample("x", 1000, 50, 0, 0, false) // 50 tokens
	if estado, reason := BudgetEval(peque, 0, 0, b); estado != "" {
		t.Fatalf("50 < warning(100): %s/%s", estado, reason)
	}
	s := mkSample("x", 1000, 500, 0, 0, false) // 500 tokens en la muestra
	if estado, reason := BudgetEval(s, 400, 0, b); estado != model.EstadoWarning || reason != "presupuesto_warning" {
		t.Fatalf("400 rollup + 500 muestra = 900 ≥ 100 warning: %s/%s", estado, reason)
	}
	if estado, reason := BudgetEval(s, 1000, 0, b); estado != model.EstadoCritical || reason != "presupuesto_agotado" {
		t.Fatalf("1000 rollup + 500 muestra = 1500 ≥ 1000 critical: %s/%s", estado, reason)
	}
	// Por costo.
	if estado, reason := BudgetEval(mkSample("x", 1000, 0, 0, 0, false), 0, 11.0, b); estado != model.EstadoCritical || reason != "presupuesto_agotado" {
		t.Fatalf("costo 11 ≥ 10: %s/%s", estado, reason)
	}
	// Desactivado (WindowMS 0) y sin umbrales.
	if estado, _ := BudgetEval(s, 0, 0, Budget{}); estado != "" {
		t.Fatalf("budget desactivado elevó el estado: %s", estado)
	}
}

func mkState(fuente string, prefix string, turns int) *parse.JSONLSourceState {
	st := &parse.JSONLSourceState{
		Fuente: fuente,
		Usage:  map[string]parse.JSONLUsage{},
	}
	for i := 0; i < turns; i++ {
		id := fmt.Sprintf("%s_%03d", prefix, i) // lexicográfico = orden de la pasada
		st.Usage[id] = parse.JSONLUsage{InputTokens: 10, OutputTokens: 5}
	}
	return st
}

// TestCapDelEstadoDedupConsolidacion: con cap, las entradas más viejas se
// CONSOLIDAN (no se pierden): los totales acumulados quedan EXACTOS y la
// memoria queda acotada a O(cap).
func TestCapDelEstadoDedupConsolidacion(t *testing.T) {
	dir := t.TempDir()
	d := NewDedupStateStore(filepath.Join(dir, "parser_state.json"), 8)

	// La fuente devuelta por Ingest es la clave del mapa de states: usar la
	// MISMA clave (fuente-segura, C4).
	fuente := "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl"
	res := &parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		fuente: mkState(fuente, "old", 12),
	}}
	d.Ingest(res, nil)

	st, _ := d.State(fuente)
	if st == nil {
		t.Fatal("estado no registrado")
	}
	if len(st.Usage) > 8 {
		t.Fatalf("usage = %d entradas, want ≤ cap 8 (memoria acotada)", len(st.Usage))
	}
	// Totales EXACTOS: consolidación = suma asociativa, nada se pierde.
	total := parse.JSONLUsage{}
	for _, u := range st.Usage {
		total = total.Add(u)
	}
	if total.InputTokens != 120 || total.OutputTokens != 60 {
		t.Fatalf("totales tras consolidación = %+v, want 120/60 (la consolidación NO pierde métricas)", total)
	}
	// La entrada consolidada existe.
	if _, ok := st.Usage[ConsolidatedKey]; !ok {
		t.Fatal("falta la entrada consolidada (los evictados deben sumarse, no desaparecer)")
	}
}

// TestEstadoDedupPersisteSinCWD: el estado se persiste SIN el CWD en claro
// (§6.2: "viaja solo por redact") y se recarga funcional.
func TestEstadoDedupPersisteSinCWD(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "parser_state.json")
	d := NewDedupStateStore(path, 512)
	st := &parse.JSONLSourceState{
		Fuente: "f1", Usage: map[string]parse.JSONLUsage{"msg_1": {InputTokens: 10}},
		CWD: "C:/Users/dev/CLIENTES/acme-corp", // jamás en el JSON persistido
	}
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{"f1": st}}, nil)
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if contains(string(raw), "CLIENTES") || contains(string(raw), "acme-corp") || contains(string(raw), "/Users/dev") {
		t.Fatalf("CWD en claro en el estado persistido (§6.2): %s", raw)
	}
	// Recarga: el estado vuelve sin CWD; el daemon lo re-inyecta de memoria
	// vía cwdCache.
	d2 := NewDedupStateStore(path, 512)
	if err := d2.Load(); err != nil {
		t.Fatal(err)
	}
	loaded, cwd := d2.State("f1")
	if loaded == nil || len(loaded.Usage) != 1 {
		t.Fatalf("estado recargado: %+v", loaded)
	}
	if cwd != "" {
		t.Fatalf("CWD no debió persistirse: %q (tras reinicio se restaura con la próxima línea cwd)", cwd)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}

func keysOf(m map[string]parse.JSONLUsage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestDedupFIFOEvictaViejos: el cap sale por el FRENTE del orden — las
// pasadas VIEJAS se consolidan antes que la pasada reciente (los ids de la
// última pasada son los que pueden seguir deduplicando un turno repartido
// entre dos pasadas, H1). El test simula el flujo REAL del parser: pasada 1
// (12 turnos) → el estado consolidado vuelve como prior del parser → pasada
// 2 (4 turnos nuevos, fusión último-valor-gana) → Ingest.
func TestDedupFIFOEvictaViejos(t *testing.T) {
	d := NewDedupStateStore("", 8)
	f1 := "f1"

	// Pasada 1: 12 turnos en la fuente.
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		f1: mkState(f1, "old", 12),
	}}, nil)

	// Fusión del parser (mergeStates, H1): prior consolidado + 4 turnos
	// nuevos — último valor gana por id.
	prior, _ := d.State(f1)
	fusion := mkState(f1, "new", 4)
	for id, u := range prior.Usage {
		fusion.Usage[id] = u // el prior vive dentro del estado fusionado
	}
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f1: fusion}}, nil)

	st, _ := d.State(f1)
	if len(st.Usage) > 8 {
		t.Fatalf("usage = %d entradas, want ≤ cap 8 (el cap SIEMPRE se cumple)", len(st.Usage))
	}
	// Todos los ids de la pasada vieja quedaron consolidados (el frente del
	// FIFO sale primero).
	for id := range mkState(f1, "old", 12).Usage {
		if _, ok := st.Usage[id]; ok {
			t.Fatalf("id viejo %s sobrevivió (el cap consolida las pasadas viejas primero)", id)
		}
	}
	// Totales EXACTOS: 16 turnos × 10/5 (la consolidación es asociativa).
	total := parse.JSONLUsage{}
	for _, u := range st.Usage {
		total = total.Add(u)
	}
	if total.InputTokens != 160 || total.OutputTokens != 80 {
		t.Fatalf("totales = %+v, want 160/80 (exactos pese al cap)", total)
	}
	if _, ok := st.Usage[ConsolidatedKey]; !ok {
		t.Fatal("falta la entrada consolidada (los evictados se SUMAN, no desaparecen)")
	}
}
