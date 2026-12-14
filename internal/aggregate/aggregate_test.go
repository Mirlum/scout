package aggregate

// Tests del paso 4: intervalos/deltas, truncado 8 KB (S6a, vía store) y cap
// del estado de dedup (H1) con consolidación.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/harness/parse"
	"github.com/duvango/mirlum/internal/store"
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
// (E1) no se baja. El caller pasa el consumo POR VENTANA ya sumado (deltas
// de samples_rollup dentro de la ventana + delta de la muestra en curso):
// el acumulado de sesión JAMÁS entra (inflaría la ventana con el histórico).
func TestBudgetEval(t *testing.T) {
	b := Budget{WindowMS: 24 * 3_600_000, WarningTokens: 100, CriticalTokens: 1000, WarningCost: 1.0, CriticalCost: 10.0}
	if par, ok := BudgetEval(50, 0, b); ok {
		t.Fatalf("50 < warning(100): %s/%s disparó", par.Estado(), par.Motivo())
	}
	if par, ok := BudgetEval(900, 0, b); !ok || par.Estado() != model.EstadoWarning || par.Motivo() != "presupuesto_warning" {
		t.Fatalf("900 en ventana ≥ 100 warning: %s/%s", par.Estado(), par.Motivo())
	}
	if par, ok := BudgetEval(1500, 0, b); !ok || par.Estado() != model.EstadoCritical || par.Motivo() != "presupuesto_agotado" {
		t.Fatalf("1500 en ventana ≥ 1000 critical: %s/%s", par.Estado(), par.Motivo())
	}
	// Por costo.
	if par, ok := BudgetEval(0, 11.0, b); !ok || par.Estado() != model.EstadoCritical || par.Motivo() != "presupuesto_agotado" {
		t.Fatalf("costo 11 ≥ 10: %s/%s", par.Estado(), par.Motivo())
	}
	// Desactivado (WindowMS 0) y sin umbrales.
	if par, _ := BudgetEval(500, 0, Budget{}); par.Estado() != "" {
		t.Fatalf("budget desactivado elevó el estado: %s", par.Estado())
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

// openDedupStore abre un buffer temporal (el almacén POR FILAS del estado
// de dedup, §5 v1.5) y el store encima. legacyPath vacío = sin legado.
func openDedupStore(t *testing.T, dir string) (*store.Store, *DedupStateStore) {
	t.Helper()
	s, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, nil
}

func newDedup(t *testing.T, dir string, cap, totalCap int) (*store.Store, *DedupStateStore) {
	t.Helper()
	s, _ := openDedupStore(t, dir)
	return s, NewDedupStateStore(s, "", cap, totalCap)
}

// totalesDe suma el usage de un estado (el invariante EXACTO del golden).
func totalesDe(st *parse.JSONLSourceState) parse.JSONLUsage {
	var total parse.JSONLUsage
	for _, u := range st.Usage {
		total = total.Add(u)
	}
	return total
}

// TestCapDelEstadoDedupConsolidacion: con cap, las entradas más viejas se
// CONSOLIDAN (no se pierden): los totales acumulados quedan EXACTOS y la
// memoria queda acotada a O(cap).
func TestCapDelEstadoDedupConsolidacion(t *testing.T) {
	dir := t.TempDir()
	_, d := newDedup(t, dir, 8, 0)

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
	if got := totalesDe(st); got.InputTokens != 120 || got.OutputTokens != 60 {
		t.Fatalf("totales tras consolidación = %+v, want 120/60 (la consolidación NO pierde métricas)", got)
	}
	// La entrada consolidada existe.
	if _, ok := st.Usage[ConsolidatedKey]; !ok {
		t.Fatal("falta la entrada consolidada (los evictados deben sumarse, no desaparecer)")
	}
	// El ALMACÉN por filas quedó igual de acotado y con totales exactos:
	// un reinicio (nueva instancia sobre el MISMO buffer) recarga el estado
	// consolidado por filas — nada se pierde entre el archivo y las filas.
	d2 := NewDedupStateStore(storeOf(t, dir), "", 512, 0)
	stR, _ := d2.State(fuente)
	if stR == nil {
		t.Fatal("el estado no sobrevivió en las filas del buffer")
	}
	if len(stR.Usage) != len(st.Usage) {
		t.Fatalf("filas recargadas = %d, want %d (el almacén replica el estado acotado)", len(stR.Usage), len(st.Usage))
	}
	if got := totalesDe(stR); got != totalesDe(st) {
		t.Fatalf("totales de las filas = %+v, want %+v", got, totalesDe(st))
	}
}

// storeOf abre el buffer existente de dir como una nueva instancia
// (reinicio simulado).
func storeOf(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestDedupCargarReacotaNextOrdSinDuplicar cubre B4: una fuente persistida
// POR ENCIMA del cap se re-acota al cargarla (cargar). El next_ord del lote
// debe partir del PERSISTIDO (meta.NextOrd), no de un mapa de memoria vacío:
// antes, el consolidado nacía con ord=0 (al frente) y next_ord quedaba en 1,
// duplicando ords con el resto (1..N) y corrompiendo el FIFO.
func TestDedupCargarReacotaNextOrdSinDuplicar(t *testing.T) {
	dir := t.TempDir()
	s, _ := openDedupStore(t, dir)
	const fuente = "f1"
	const n = 12
	lot := store.DedupLot{Meta: store.DedupSourceRow{
		Fuente: fuente, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: n, UpdatedAt: 3000,
	}}
	for i := 0; i < n; i++ {
		lot.Upserts = append(lot.Upserts, store.DedupUsageRow{
			Fuente: fuente, ID: fmt.Sprintf("msg_%02d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i),
		})
	}
	if err := s.WriteDedupSources([]store.DedupLot{lot}); err != nil {
		t.Fatal(err)
	}

	// Nueva instancia con cap 8: cargar re-acota 12 → 5 (4 vivos + consolidado).
	d := NewDedupStateStore(storeOf(t, dir), "", 8, 0)
	st, _ := d.State(fuente)
	if st == nil {
		t.Fatal("el estado no se cargó del almacén")
	}
	if got := d.nextOrd[fuente]; got != n+1 {
		t.Fatalf("next_ord en memoria tras re-acotar = %d, want %d (parte del persistido + el consolidado)", got, n+1)
	}
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	meta, rows, ok, err := s.LoadDedupSource(fuente)
	if err != nil || !ok {
		t.Fatalf("LoadDedupSource: ok=%v err=%v", ok, err)
	}
	if meta.NextOrd != n+1 {
		t.Fatalf("next_ord persistido = %d, want %d", meta.NextOrd, n+1)
	}
	if len(rows) != 5 {
		t.Fatalf("filas re-acotadas = %d, want 5 (4 vivos + consolidado, igual que el camino en memoria)", len(rows))
	}
	ords := map[int64]bool{}
	var ordsList []int64
	var totalIn, totalOut int64
	for _, r := range rows {
		if ords[r.Ord] {
			t.Fatalf("ord duplicado %d tras re-acotar (FIFO corrupta): %+v", r.Ord, rows)
		}
		ords[r.Ord] = true
		ordsList = append(ordsList, r.Ord)
		totalIn += r.InputTokens
		totalOut += r.OutputTokens
	}
	t.Logf("B4 tras cargar/re-acotar: next_ord=%d, ords=%v (consolidado al final, sin duplicados)", meta.NextOrd, ordsList)
	if totalIn != n*10 || totalOut != n*5 {
		t.Fatalf("totales = %d/%d, want %d/%d (la re-acotación no pierde métricas)", totalIn, totalOut, n*10, n*5)
	}
	last := rows[len(rows)-1]
	if last.ID != ConsolidatedKey || last.Ord != n {
		t.Fatalf("el consolidado no quedó al FINAL del FIFO con ord=%d: %+v", n, last)
	}
	// El orden en memoria no conserva ids evictados (el frente 0..7 salió).
	for _, id := range d.order[fuente] {
		if id == "__consolidated__" {
			continue
		}
		var ord int64 = -1
		for _, r := range rows {
			if r.ID == id {
				ord = r.Ord
			}
		}
		if ord < 8 {
			t.Fatalf("id evictado %s (ord %d) sigue en el orden de la cache: %v", id, ord, d.order[fuente])
		}
	}
}

// TestDedupForgetLimpiaAlmacen: Forget (cableado al reset por file-id en el
// daemon) borra filas Y fila-meta de la fuente y limpia la cache; la fuente
// se reconstruye desde cero en la siguiente pasada.
func TestDedupForgetLimpiaAlmacen(t *testing.T) {
	dir := t.TempDir()
	s, d := newDedup(t, dir, 512, 0)
	const fuente = "f1"
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		fuente: mkState(fuente, "m", 3),
	}}, nil)
	if _, _, ok, err := s.LoadDedupSource(fuente); err != nil || !ok {
		t.Fatalf("estado previo al Forget: ok=%v err=%v", ok, err)
	}
	d.Forget(fuente)
	if _, _, ok, err := s.LoadDedupSource(fuente); err != nil || ok {
		t.Fatalf("la fuente sobrevivió al Forget: ok=%v err=%v", ok, err)
	}
	if n, err := s.CountDedupRows(context.Background()); err != nil || n != 0 {
		t.Fatalf("dedup_state tras Forget = %d (err %v), want 0", n, err)
	}
	if st, _ := d.State(fuente); st != nil {
		t.Fatalf("la cache sobrevivió al Forget: %+v", st)
	}
}

// TestDedupForgetPurgarLoteConsolidacion cubre el hueco de la re-revisión:
// `cargar` encola un lote de consolidación cuando la fuente persistida excede
// el cap. Si el file-id cambia en el MISMO ciclo, `Forget` + re-parse deben
// descartar ESE lote: el flush siguiente escribiría el __consolidated__ del
// archivo VIEJO + su meta en la misma tx que la dif fresca; como prior == nil
// no hay deletes y el acumulado viejo sobreviviría en el archivo nuevo.
func TestDedupForgetPurgarLoteConsolidacion(t *testing.T) {
	dir := t.TempDir()
	s, d := newDedup(t, dir, 4, 0) // cap 4: 10 filas persistidas → cargar consolida
	const fuente = "f1"
	lot := store.DedupLot{Meta: store.DedupSourceRow{
		Fuente: fuente, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 10, UpdatedAt: 3000,
	}}
	for i := 0; i < 10; i++ {
		lot.Upserts = append(lot.Upserts, store.DedupUsageRow{
			Fuente: fuente, ID: fmt.Sprintf("old_%02d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i),
		})
	}
	if err := s.WriteDedupSources([]store.DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	// cargar re-acota (10 → 3) y ENCOLA el lote del archivo viejo
	// (__consolidated__ = 80/40 de los 8 evictados).
	if st, _ := d.State(fuente); st == nil {
		t.Fatal("el estado antiguo no se cargó")
	}
	if len(d.directLots) != 1 {
		t.Fatalf("cargar no encoló el lote de consolidación: %d lotes", len(d.directLots))
	}
	// El file-id cambia: el wiring olvida la fuente ANTES del flush del Ingest.
	d.Forget(fuente)
	if len(d.directLots) != 0 {
		t.Errorf("Forget dejó %d lote(s) pendientes de la fuente olvidada: %+v", len(d.directLots), d.directLots)
	}
	// Re-parse del archivo NUEVO: 3 ids con 10/5 cada uno (30/15).
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		fuente: mkState(fuente, "new", 3),
	}}, nil)
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	_, rows, ok, err := s.LoadDedupSource(fuente)
	if err != nil || !ok {
		t.Fatalf("estado del archivo nuevo: ok=%v err=%v", ok, err)
	}
	var totalIn, totalOut int64
	for _, r := range rows {
		if r.ID == ConsolidatedKey {
			t.Fatalf("reapareció el __consolidated__ del archivo viejo: %+v", rows)
		}
		totalIn += r.InputTokens
		totalOut += r.OutputTokens
	}
	// Solo el archivo nuevo. Sin el fix serían 110/55: el consolidado de
	// 80/40 del archivo viejo sobrevive y se suma a los 30/15 nuevos.
	if totalIn != 30 || totalOut != 15 {
		t.Fatalf("totales = %d/%d, want 30/15 (solo el archivo nuevo; 110/55 = fuga del viejo)", totalIn, totalOut)
	}
}

// TestEstadoDedupPersisteSinCWD: el estado NO lleva el CWD en claro en el
// almacén por filas (§6.2: "viaja solo por redact") — la tabla no tiene ni
// siquiera columna para él — y se recarga funcional (el daemon re-inyecta
// el CWD de memoria vía cwdCache; tras reinicio lo restaura la próxima
// línea con cwd).
func TestEstadoDedupPersisteSinCWD(t *testing.T) {
	dir := t.TempDir()
	s, d := newDedup(t, dir, 512, 0)
	st := &parse.JSONLSourceState{
		Fuente: "f1", Usage: map[string]parse.JSONLUsage{"msg_1": {InputTokens: 10}},
		CWD: "C:/Users/dev/CLIENTES/acme-corp", // jamás en el almacén
	}
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{"f1": st}}, nil)
	// Barrido de la tabla nueva: el CWD en claro NO está en NINGUNA fila.
	for _, table := range []string{"dedup_sources", "dedup_state"} {
		rows, err := s.DB().Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			cols, _ := rows.Columns()
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if b, ok := v.([]byte); ok && contains(string(b), "acme-corp") {
					t.Fatalf("CWD en claro en %s (columna %s, §6.2): %s", table, cols[i], b)
				}
			}
		}
		rows.Close()
	}
	// Recarga (reinicio simulado): el estado vuelve sin CWD; el daemon lo
	// re-inyecta de memoria vía cwdCache.
	d2 := NewDedupStateStore(storeOf(t, dir), "", 512, 0)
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
	_, d := newDedup(t, t.TempDir(), 8, 0)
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

// TestCapGlobalDelEstadoDedup: el cap GLOBAL a escala Store (v1.5 §9.4) —
// bajo presión, las fuentes menos recientemente activas se consolidan hasta
// su ventana caliente; el total queda acotado y los totales por fuente
// siguen EXACTOS (la suma asociativa de __consolidated__ es el invariante).
func TestCapGlobalDelEstadoDedup(t *testing.T) {
	_, d := newDedup(t, t.TempDir(), 512, 24) // cap por fuente 512, GLOBAL 24
	const fuentes = 10
	const turnos = 100
	for i := 0; i < fuentes; i++ {
		f := fmt.Sprintf("hash/f%02d.jsonl", i)
		st := mkState(f, "t", turnos)
		st.LastSeenMS = int64(1000 + i) // actividad distinta por fuente
		d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f: st}}, nil)
	}
	// Total acotado (enforceTotalCap) — con floor barrido hasta el mínimo.
	total := 0
	for _, st := range d.states {
		total += len(st.Usage)
	}
	if total > 24 {
		t.Fatalf("total de entradas = %d, want ≤ cap global 24 (escala Store acotada)", total)
	}
	// Totales EXACTOS por fuente: la consolidación es asociativa, nada se
	// pierde (invariante del golden de totales).
	for fuente, st := range d.states {
		var acc parse.JSONLUsage
		for _, u := range st.Usage {
			acc = acc.Add(u)
		}
		if acc.InputTokens != turnos*10 || acc.OutputTokens != turnos*5 {
			t.Fatalf("totales de %s = %+v, want %d/%d (el cap global NO pierde métricas)",
				fuente, acc, turnos*10, turnos*5)
		}
		if _, ok := st.Usage[ConsolidatedKey]; !ok {
			t.Fatalf("fuente %s sin entrada consolidada", fuente)
		}
	}
}

// TestDedupTouchedSobreviveAlCap: los ids con VALOR CAMBIADO en la última
// pasada van al final del FIFO — un turno abierto repartido entre pasadas
// (último valor gana, H1) no puede ser evictado por ids nuevos más viejos.
func TestDedupTouchedSobreviveAlCap(t *testing.T) {
	_, d := newDedup(t, t.TempDir(), 8, 0)
	f1 := "f1"
	// Pasada 1: 8 turnos (cap 8: sin consolidación).
	st1 := mkState(f1, "a", 8)
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f1: st1}}, nil)
	// Pasada 2: el id abierto a000 CAMBIA de valor (mismo turno, línea
	// final del usage) + 4 turnos nuevos → 12 entradas > cap 8.
	prior, _ := d.State(f1)
	fusion := mkState(f1, "n", 4)
	for id, u := range prior.Usage {
		fusion.Usage[id] = u
	}
	fusion.Usage["a_000"] = parse.JSONLUsage{InputTokens: 999, OutputTokens: 1} // tocado
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f1: fusion}}, nil)
	st, _ := d.State(f1)
	if len(st.Usage) > 8 {
		t.Fatalf("usage = %d, want ≤ 8", len(st.Usage))
	}
	u, ok := st.Usage["a_000"]
	if !ok {
		t.Fatal("id tocado evictado (la ventana caliente debe cubrir el turno abierto)")
	}
	if u.InputTokens != 999 {
		t.Fatalf("valor del id tocado = %+v, want 999/1 (último valor gana)", u)
	}
	// Totales EXACTOS: consolidados a_001..a_007 + n_000 (8×(10,5)) +
	// supervivientes a_000(999,1) + n_001..n_003 (3×(10,5)).
	var acc parse.JSONLUsage
	for _, v := range st.Usage {
		acc = acc.Add(v)
	}
	if acc.InputTokens != 8*10+999+3*10 || acc.OutputTokens != 8*5+1+3*5 {
		t.Fatalf("totales = %+v (exactos pese al cap + touched)", acc)
	}
}

// TestDedupMigracionLegadoAOrthoFilas: el parser_state.json v2 legado se
// MIGRA a las filas del buffer en el primer arranque del daemon (una tx
// atómica) y el archivo se RETIRA — nada se pierde (totales exactos por
// fuente, orden FIFO reconstruido) y una segunda Load no re-importa.
func TestDedupMigracionLegadoAFilas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "parser_state.json")
	v2 := `{"version":2,"sources":{` +
		`"f1":{"state":{"fuente":"f1","usage":{"msg_1":{"input_tokens":10,"output_tokens":4},"msg_2":{"input_tokens":7}},"first_seen_ms":100,"last_seen_ms":200,"tool_calls":3,"spawned_agents":{"agent-1":{}}},"order":["msg_1","msg_2"]},` +
		`"f2":{"state":{"fuente":"f2","usage":{"msg_3":{"input_tokens":99}},"tool_calls":0},"order":[]}}}`
	if err := os.WriteFile(path, []byte(v2), 0o600); err != nil {
		t.Fatal(err)
	}
	s, d := newDedup(t, dir, 512, 32768)
	d.legacy = path
	descartado, err := d.Load()
	if err != nil {
		t.Fatalf("migración: %v", err)
	}
	if descartado {
		t.Fatal("un v2 válido no se descarta: se migra")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("el archivo legado NO se retiró tras la migración (stat err=%v)", err)
	}
	// Las filas están: totales EXACTOS y orden FIFO reconstruido.
	st1, _ := d.State("f1")
	if st1 == nil {
		t.Fatal("f1 no migrada")
	}
	if got := totalesDe(st1); got.InputTokens != 17 || got.OutputTokens != 4 {
		t.Fatalf("totales migrados de f1 = %+v, want 17/4 (nada se pierde en la migración)", got)
	}
	if len(d.order["f1"]) != 2 || d.order["f1"][0] != "msg_1" || d.order["f1"][1] != "msg_2" {
		t.Fatalf("orden FIFO migrado = %v, want [msg_1 msg_2]", d.order["f1"])
	}
	if len(st1.SpawnedAgents) != 1 {
		t.Fatalf("spawned migrado perdido: %+v", st1.SpawnedAgents)
	}
	st2, _ := d.State("f2")
	if st2 == nil || st2.Usage["msg_3"].InputTokens != 99 {
		t.Fatalf("f2 no migrada: %+v", st2)
	}
	// Una segunda Load (archivo ya retirado): no re-importa, no borra.
	d2 := NewDedupStateStore(storeOf(t, dir), path, 512, 32768)
	if desc, err := d2.Load(); err != nil || desc {
		t.Fatalf("Load sin legado: (%v, %v)", desc, err)
	}
	st2b, _ := d2.State("f2")
	if st2b == nil || st2b.Usage["msg_3"].InputTokens != 99 {
		t.Fatalf("segunda Load tocó las filas: %+v", st2b)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM dedup_state`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("dedup_state = %d filas, want 3 (sin re-importación ni duplicados)", n)
	}
}

// TestDedupMigracionV1Descarta: el formato v1 (claves rel del parser,
// defecto del paso 4 — no recuperable) se DESCARTA al cargar y el archivo
// se retira (ya no hay Save que lo reescriba: el almacén es el buffer).
func TestDedupMigracionV1Descarta(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "parser_state.json")
	v1 := `{"version":1,"sources":{"f1":{"state":{"fuente":"f1","usage":{"msg_1":{"input_tokens":10}},"tool_calls":0},"order":["msg_1"]}}}`
	if err := os.WriteFile(path, []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	_, d := newDedup(t, dir, 512, 32768)
	d.legacy = path
	descartado, err := d.Load()
	if err != nil {
		t.Fatalf("v1 legible sin error: %v", err)
	}
	if !descartado {
		t.Fatal("Load no reportó el descarte de v1 (el daemon debe loguearlo, WARN)")
	}
	if d.Len() != 0 {
		t.Fatalf("v1 debió descartarse: quedaron %d fuentes", d.Len())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("el archivo v1 NO se retiró (stat err=%v)", err)
	}
}

// TestDedupMigracionCorruptaConservaArchivo: un JSON ilegible se CONSERVA
// (fallback de resolución) y el error se reporta en cada arranque; el
// estado se reconstruye desde los cursores.
func TestDedupMigracionCorruptaConservaArchivo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "parser_state.json")
	if err := os.WriteFile(path, []byte(`{"version":2,"sources":`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, d := newDedup(t, dir, 512, 32768)
	d.legacy = path
	if _, err := d.Load(); err == nil {
		t.Fatal("un JSON corrupto debe reportar error (reconstrucción desde cursores)")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("el archivo corrupto se retiró — debía conservarse: %v", err)
	}
}
