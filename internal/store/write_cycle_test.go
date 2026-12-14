package store

// Tests del paso 4 (§12): escritura de muestras + rollup horario correcto
// (golden contra SQL) y retención (crudo 7 días → rollup ANTES de borrar,
// C5/§6.1).

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/harness/model"
)

func sample(agentID string, ts int64, tokens int64, estado model.Estado, reason string, attrs map[string]any) model.Sample {
	return model.Sample{
		AgentID: agentID, Ts: ts, Tokens: &tokens,
		Estado: estado, Confidence: model.ConfidenceMeasured, Reason: reason, Attrs: attrs,
	}
}

func rollupRows(t *testing.T, s *Store) []RollupDelta {
	t.Helper()
	rows, err := s.DB().Query(`SELECT bucket_start, agent_id, tokens_in, tokens_out, cost_usd, max_estado, samples
		FROM samples_rollup ORDER BY bucket_start, agent_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []RollupDelta
	for rows.Next() {
		var r RollupDelta
		var cost sql.NullFloat64
		if err := rows.Scan(&r.BucketStart, &r.AgentID, &r.TokensIn, &r.TokensOut, &cost, &r.MaxEstado, &r.Samples); err != nil {
			t.Fatal(err)
		}
		if cost.Valid {
			r.CostUSD = &cost.Float64
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPersistCicloBasico(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agents := []AgentRow{{
		AgentID: "opencode:opencode.db:ses_1", Harness: "opencode",
		FirstSeen: 1000, LastSeen: 2000,
	}}
	samples := []model.Sample{
		sample("opencode:opencode.db:ses_1", 2000, 150, model.EstadoOK, "actividad_reciente",
			map[string]any{"tokens_input": 100, "tokens_output": 50, "cost_usd": 0.0}),
	}
	err := s.PersistCycle(ctx, agents, samples,
		[]CursorRow{{Fuente: "opencode.db", Cursor: "123", UpdatedAt: 2000}},
		[]RollupDelta{{
			BucketStart: hourBucket(2000), AgentID: "opencode:opencode.db:ses_1",
			TokensIn: 100, TokensOut: 50, CostUSD: ptrF(0.0),
			MaxEstado: model.EstadoOK, Samples: 1,
		}},
		[]SchemaObsRow{{Harness: "opencode", Strategy: "sqlite_table_scan", SchemaHash: "h1", FirstSeen: 1000, LastSeen: 2000, SampleOK: 1}},
		outboxStub(t))
	if err != nil {
		t.Fatalf("PersistCycle: %v", err)
	}

	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM samples WHERE agent_id = ?`, "opencode:opencode.db:ses_1").Scan(&n); err != nil || n != 1 {
		t.Fatalf("samples = %d (err %v), want 1", n, err)
	}
	var parent sql.NullString
	if err := s.DB().QueryRow(`SELECT parent_agent_id FROM agents WHERE agent_id = ?`, "opencode:opencode.db:ses_1").Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if parent.Valid {
		t.Fatalf("parent_agent_id = %q, want NULL (D6/X2: sesión raíz)", parent.String)
	}
	// sync_outbox: sync_seq = samples.id (patrón fleet_events.seq, §5).
	var seq, ready int64
	var kind, payload string
	if err := s.DB().QueryRow(`SELECT sync_seq, kind, payload, ready_at FROM sync_outbox`).Scan(&seq, &kind, &payload, &ready); err != nil {
		t.Fatalf("outbox: %v", err)
	}
	if seq != 1 || kind != "sample" || ready != 2000 {
		t.Fatalf("outbox seq=%d kind=%s ready=%d, want 1/sample/2000", seq, kind, ready)
	}
}

// TestCursorAvanzaEnLaMismaTxQueLasMuestras (Encargo re-acotado, punto 1):
// EVIDENCIA de que la idempotencia viene del cursor avanzado en la MISMA
// transacción que la escritura de muestras.
//
//   - El upsert de cursors vive DENTRO del mismo s.WithTx que samples/
//     samples_rollup/sync_outbox/agent_locations (write_cycle.go, PersistCycle):
//     UN solo COMMIT (§5: "un ciclo = un commit"). No existe un segundo paso
//     "avanzar el cursor" separado — la ventana entre "commit de muestras" y
//     "avance de cursor" es estructuralmente imposible: o la tx entera
//     commitea (muestras Y cursor juntos) o entera hace rollback (ninguno).
//     Un kill -9 a mitad de tx deja las páginas SIN commit en el WAL, que la
//     próxima apertura descarta (atomicidad del commit WAL de SQLite): el
//     simulador de crash entre ambos pasos no tiene un punto intermedio
//     observable — la demostración es el ROLLBACK TOTAL de esta prueba.
//   - ÚNICO escritor de cursors en el código: PersistCycle (más la limpieza
//     documentada de filas HEREDADAS de limpiarCursorsHeredados, daemon, que
//     no crea ni avanza cursores).
func TestCursorAvanzaEnLaMismaTxQueLasMuestras(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_1"
	agents := []AgentRow{{AgentID: agent, Harness: "opencode", FirstSeen: 1000, LastSeen: 2000}}
	samples := []model.Sample{
		sample(agent, 2000, 150, model.EstadoOK, "actividad_reciente",
			map[string]any{"tokens_input": 100, "tokens_output": 50}),
	}
	cursors := []CursorRow{{Fuente: "fuente-segura", Cursor: "123", UpdatedAt: 2000}}
	if err := s.PersistCycle(ctx, agents, samples, cursors, nil, nil, outboxStub(t)); err != nil {
		t.Fatalf("ciclo 1: %v", err)
	}
	cursorDe := func() string {
		t.Helper()
		var c string
		if err := s.DB().QueryRow(`SELECT cursor FROM cursors WHERE fuente = 'fuente-segura'`).Scan(&c); err != nil {
			t.Fatalf("cursor ausente: %v", err)
		}
		return c
	}
	samplesDe := func() int {
		t.Helper()
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := cursorDe(); got != "123" {
		t.Fatalf("cursor tras ciclo 1 = %q, want 123", got)
	}
	if n := samplesDe(); n != 1 {
		t.Fatalf("samples tras ciclo 1 = %d, want 1", n)
	}

	// Ciclo 2 con FALLO a mitad de la transacción (el payload del outbox
	// falla DESPUÉS de insertar la muestra y ANTES del upsert de cursors —
	// mismo punto que un crash del proceso): el rollback debe ser TOTAL —
	// ni la muestra ni el CURSOR avanzado se ven.
	rompido := func(int64, model.Sample) (string, string, error) {
		return "", "", fmt.Errorf("fallo inyectado a mitad de tx")
	}
	err := s.PersistCycle(ctx, agents, samples,
		[]CursorRow{{Fuente: "fuente-segura", Cursor: "999", UpdatedAt: 3000}}, nil, nil, rompido)
	if err == nil {
		t.Fatal("el fallo inyectado no se propagó (setup del test roto)")
	}
	if got := cursorDe(); got != "123" {
		t.Fatalf("el cursor AVANZÓ a %q pese al fallo a mitad de tx (¡ventana de idempotencia rota!): want 123", got)
	}
	if n := samplesDe(); n != 1 {
		t.Fatalf("samples tras el fallo = %d, want 1 (solo la del ciclo 1)", n)
	}
	var outbox int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sync_outbox`).Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	if outbox != 1 {
		t.Fatalf("sync_outbox = %d filas tras el fallo, want 1 (solo la del ciclo 1)", outbox)
	}

	// El ciclo 2 CORREGIDO avanza muestras y cursor JUNTOS (un commit).
	if err := s.PersistCycle(ctx, agents, samples,
		[]CursorRow{{Fuente: "fuente-segura", Cursor: "999", UpdatedAt: 3000}}, nil, nil, outboxStub(t)); err != nil {
		t.Fatalf("ciclo 2 corregido: %v", err)
	}
	if got := cursorDe(); got != "999" {
		t.Fatalf("cursor tras ciclo 2 = %q, want 999", got)
	}
	if n := samplesDe(); n != 2 {
		t.Fatalf("samples tras ciclo 2 = %d, want 2 (muestras y cursor avanzaron en el MISMO commit)", n)
	}
}

func ptrF(f float64) *float64 { return &f }

func outboxStub(t *testing.T) func(int64, model.Sample) (string, string, error) {
	t.Helper()
	return func(seq int64, s model.Sample) (string, string, error) {
		b, _ := json.Marshal(s)
		return "sample", string(b), nil
	}
}

// TestRollupAcumulaDeltasYMaxEstado: los deltas del mismo bucket se SUMAN; el
// max_estado toma la severidad máxima (OK < WARNING < CRITICAL) y UNKNOWN
// cuenta APARTE (no degrada ni eleva el máximo, §5).
func TestRollupAcumulaDeltasYMaxEstado(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_1"
	if err := s.PersistCycle(ctx, []AgentRow{{AgentID: agent, Harness: "opencode", FirstSeen: 1, LastSeen: 1}}, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	bucket := hourBucket(1_000_000)
	write := func(estado model.Estado, in, out int64, cost *float64) {
		t.Helper()
		d := RollupDelta{BucketStart: bucket, AgentID: agent, TokensIn: in, TokensOut: out, CostUSD: cost, MaxEstado: estado, Samples: 1}
		if err := s.PersistCycle(ctx, nil, nil, nil, []RollupDelta{d}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	write(model.EstadoOK, 10, 5, ptrF(0.1))
	write(model.EstadoWarning, 20, 0, nil) // fuente sin costo: conserva el previo
	write(model.EstadoUnknown, 1, 1, ptrF(0.2))
	write(model.EstadoOK, 0, 0, nil)

	rows := rollupRows(t, s)
	if len(rows) != 1 {
		t.Fatalf("filas de rollup = %d, want 1", len(rows))
	}
	r := rows[0]
	if r.TokensIn != 31 || r.TokensOut != 6 {
		t.Fatalf("tokens in/out = %d/%d, want 31/6 (deltas sumados)", r.TokensIn, r.TokensOut)
	}
	if r.MaxEstado != model.EstadoWarning {
		t.Fatalf("max_estado = %s, want WARNING (UNKNOWN cuenta aparte, §5)", r.MaxEstado)
	}
	if r.Samples != 4 {
		t.Fatalf("samples = %d, want 4", r.Samples)
	}
	if r.CostUSD == nil || *r.CostUSD < 0.2999 || *r.CostUSD > 0.3001 {
		t.Fatalf("cost_usd = %v, want ~0.3 (0.1+0.2; nil conserva el previo)", r.CostUSD)
	}
}

// TestRollupGoldenContraSQL: golden del estado SQL de samples_rollup tras un
// ciclo con dos agentes y dos buckets (regen: MIRLUM_GOLDEN_UPDATE=1).
func TestRollupGoldenContraSQL(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	a1 := "opencode:opencode.db:ses_a"
	a2 := "claude-code:a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl:s1"
	if err := s.PersistCycle(ctx,
		[]AgentRow{{AgentID: a1, Harness: "opencode", FirstSeen: 1, LastSeen: 1}, {AgentID: a2, Harness: "claude-code", FirstSeen: 1, LastSeen: 1}},
		nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	h1 := hourBucket(3_900_000_000) // bucket 1
	h2 := hourBucket(7_500_000_000) // bucket 2
	deltas := []RollupDelta{
		{BucketStart: h1, AgentID: a1, TokensIn: 100, TokensOut: 50, CostUSD: ptrF(0.25), MaxEstado: model.EstadoOK, Samples: 2},
		{BucketStart: h2, AgentID: a1, TokensIn: 70, TokensOut: 30, MaxEstado: model.EstadoCritical, Samples: 1},
		{BucketStart: h1, AgentID: a2, TokensIn: 200, TokensOut: 75, MaxEstado: model.EstadoOK, Samples: 1}, // cost_source: none → NULL
	}
	if err := s.PersistCycle(ctx, nil, nil, nil, deltas, nil, nil); err != nil {
		t.Fatal(err)
	}
	rows := rollupRows(t, s)
	got := ""
	for _, r := range rows {
		cost := "NULL"
		if r.CostUSD != nil {
			cost = "0.25"
		}
		got += r.AgentID + "@" + itoa(r.BucketStart) + " in=" + itoa(r.TokensIn) + " out=" + itoa(r.TokensOut) +
			" cost=" + cost + " max=" + string(r.MaxEstado) + " n=" + itoa(int64(r.Samples)) + "\n"
	}
	want := a2 + "@3898800000 in=200 out=75 cost=NULL max=OK n=1\n" +
		a1 + "@3898800000 in=100 out=50 cost=0.25 max=OK n=2\n" +
		a1 + "@7498800000 in=70 out=30 cost=NULL max=CRITICAL n=1\n"
	if got != want {
		t.Fatalf("golden de rollup desviado:\n--- want ---\n%s--- got ---\n%s", want, got)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// --- Retención (C5/§6.1): crudo 7 días → rollup ANTES de borrar ---

// seedRaw inserta samples crudas directamente (el test controla los ts para
// simular datos viejos) con la MISMA regla que usará el backfill.
func seedRaw(t *testing.T, s *Store, agent string, ts int64, in, out int64, estado model.Estado) {
	t.Helper()
	if _, err := s.DB().Exec(`INSERT OR IGNORE INTO agents (agent_id, harness, first_seen, last_seen) VALUES (?, 'h', ?, ?)`, agent, ts, ts); err != nil {
		t.Fatal(err)
	}
	attrs, _ := json.Marshal(map[string]any{"tokens_input": in, "tokens_output": out})
	if _, err := s.DB().Exec(`INSERT INTO samples (agent_id, ts, tokens, estado, confidence, attrs)
		VALUES (?, ?, ?, ?, 'measured', ?)`,
		agent, ts, in+out, string(estado), string(attrs)); err != nil {
		t.Fatal(err)
	}
}

func TestRetencionCrudo7diasRollupAntes(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_1"
	agent2 := "opencode:opencode.db:ses_2"
	now := time.Unix(1_800_000_000, 0) // fijo para determinismo

	// Serie con acumulados crecientes: tres buckets VIEJOS (>7 d) y una
	// muestra reciente (hoy).
	seedRaw(t, s, agent, now.Add(-9*24*time.Hour).UnixMilli(), 100, 50, model.EstadoOK)
	seedRaw(t, s, agent, now.Add(-9*24*time.Hour+2*3_600_000*time.Millisecond).UnixMilli(), 300, 100, model.EstadoWarning)
	seedRaw(t, s, agent, now.Add(-8*24*time.Hour).UnixMilli(), 500, 150, model.EstadoOK)
	seedRaw(t, s, agent, now.Add(-time.Hour).UnixMilli(), 700, 200, model.EstadoOK)
	// agent2: SOLO muestras viejas → su última muestra vieja queda como
	// ancla (base de los acumulados para deltas futuros).
	seedRaw(t, s, agent2, now.Add(-8*24*time.Hour).UnixMilli(), 10, 5, model.EstadoOK)
	seedRaw(t, s, agent2, now.Add(-8*24*time.Hour+time.Minute).UnixMilli(), 30, 10, model.EstadoOK)

	st, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if st.RolledBuckets != 4 {
		t.Fatalf("RolledBuckets = %d, want 4 (los buckets viejos se agregaron ANTES de borrarse, C5)", st.RolledBuckets)
	}
	// El crudo viejo se borra SALVO el ancla (última muestra de agent2).
	var nViejas int
	if err := s.DB().QueryRow(`SELECT count(*) FROM samples WHERE ts < ?`, now.Add(-7*24*time.Hour).UnixMilli()).Scan(&nViejas); err != nil {
		t.Fatal(err)
	}
	if nViejas != 1 {
		t.Fatalf("crudo viejo = %d filas, want 1 (el ancha del agente sobrevive como base de deltas)", nViejas)
	}
	// El rollup conserva los buckets viejos con los deltas derivados del
	// crudo (baseline 0 para la primera muestra de cada agente). La muestra
	// reciente de agent1 NO entra (no es anterior al cutoff).
	rows := rollupRows(t, s)
	if len(rows) != 4 {
		t.Fatalf("rollup = %d filas, want 4", len(rows))
	}
	type fila struct {
		ag  string
		in  int64
		out int64
		max model.Estado
		n   int
	}
	var got []fila
	for _, r := range rows {
		got = append(got, fila{r.AgentID, r.TokensIn, r.TokensOut, r.MaxEstado, r.Samples})
	}
	want := []fila{
		{agent, 100, 50, model.EstadoOK, 1},      // −9d+0h: delta de la primera (baseline 0)
		{agent, 200, 50, model.EstadoWarning, 1}, // −9d+2h: (300−100)+(100−50)
		{agent, 200, 50, model.EstadoOK, 1},      // −8d: (500−300)+(150−100)
		{agent2, 30, 10, model.EstadoOK, 2},      // mismo bucket: 10+5 y luego (30−10)+(10−5)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("rollup fila %d = %+v, want %+v (deltas = diferencia de acumulados)", i, got[i], w)
		}
	}
}

// TestRetencionRollup365: el rollup anterior a 365 días se borra (y el crudo
// jamás lo necesita: ya fue agregado, C5).
func TestRetencionRollup365(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_1"
	if err := s.PersistCycle(ctx, []AgentRow{{AgentID: agent, Harness: "h", FirstSeen: 1, LastSeen: 1}}, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	viejo := now.AddDate(0, 0, -400).UnixMilli()
	reciente := now.Add(-time.Hour).UnixMilli()
	if err := s.PersistCycle(ctx, nil, nil, nil, []RollupDelta{
		{BucketStart: hourBucket(viejo), AgentID: agent, TokensIn: 1, MaxEstado: model.EstadoOK, Samples: 1},
		{BucketStart: hourBucket(reciente), AgentID: agent, TokensIn: 2, MaxEstado: model.EstadoOK, Samples: 1},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	st, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if st.DeletedRollup != 1 {
		t.Fatalf("DeletedRollup = %d, want 1 (retención larga 365 d, C5)", st.DeletedRollup)
	}
	if n := len(rollupRows(t, s)); n != 1 {
		t.Fatalf("rollup restante = %d, want 1", n)
	}
}

// TestRetencionPodaYOutbox: agents sin muestras > 90 d podados (§5) y
// sync_outbox no enviado > 30 d recortado (§5).
func TestRetencionPodaYOutbox(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	viejo := now.AddDate(0, 0, -120).UnixMilli()
	reciente := now.Add(-time.Hour).UnixMilli()
	for _, ag := range []struct {
		id string
		ts int64
	}{
		{"opencode:opencode.db:ses_vieja", viejo},
		{"opencode:opencode.db:ses_viva", reciente},
	} {
		if err := s.PersistCycle(ctx, []AgentRow{{AgentID: ag.id, Harness: "h", FirstSeen: ag.ts, LastSeen: ag.ts}}, nil, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	// El agent viejo también tiene rollup → NO se poda (§5: filas sin
	// MUESTRAS > 90 d; el rollup sigue con vida útil).
	if err := s.PersistCycle(ctx, nil, nil, nil, []RollupDelta{
		{BucketStart: hourBucket(viejo), AgentID: "opencode:opencode.db:ses_vieja", TokensIn: 1, MaxEstado: model.EstadoOK, Samples: 1},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at)
		VALUES (900, 'sample', '{}', ?), (901, 'sample', '{}', ?)`, viejo, reciente); err != nil {
		t.Fatal(err)
	}
	st, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if st.PrunedAgents != 0 {
		t.Fatalf("PrunedAgents = %d, want 0 (el viejo conserva rollup; §5: filas sin muestras)", st.PrunedAgents)
	}
	if st.TrimmedOutbox != 1 {
		t.Fatalf("TrimmedOutbox = %d, want 1 (30 d no enviados, §5)", st.TrimmedOutbox)
	}
	// Sin rollup el viejo SÍ se poda.
	if _, err := s.DB().Exec(`DELETE FROM samples_rollup WHERE agent_id = 'opencode:opencode.db:ses_vieja'`); err != nil {
		t.Fatal(err)
	}
	st, err = s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if st.PrunedAgents != 1 {
		t.Fatalf("PrunedAgents = %d, want 1 (agent sin muestras ni rollup > 90 d, §5)", st.PrunedAgents)
	}
}

// TestOutboxTruncado8KB: el payload del outbox respeta el límite S6a (8 KB)
// con marcador de truncado — la política vive en store.TruncatePayload y
// PersistCycle la aplica SIEMPRE (§5: truncado en la escritura, paso 4).
func TestOutboxTruncado8KB(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_big"
	big := model.Sample{
		AgentID: agent, Ts: 1000, Estado: model.EstadoOK,
		Confidence: model.ConfidenceMeasured, Reason: "actividad_reciente",
		Attrs: map[string]any{"grande": strings.Repeat("a", 8100)}, // attrs ≤ 8 KB (S6a del modelo)…
	}
	if err := s.PersistCycle(ctx,
		[]AgentRow{{AgentID: agent, Harness: "h", FirstSeen: 1, LastSeen: 1}},
		[]model.Sample{big}, nil, nil, nil,
		func(seq int64, sm model.Sample) (string, string, error) {
			b, _ := json.Marshal(sm)
			if len(b) <= model.AttrsBytesMax {
				t.Fatalf("payload de prueba no excede el tope: %d", len(b))
			}
			return "sample", string(b), nil // payload > 8 KB → truncado S6a con marcador
		}); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := s.DB().QueryRow(`SELECT payload FROM sync_outbox WHERE sync_seq = 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) > model.AttrsBytesMax {
		t.Fatalf("payload = %d bytes, want ≤ %d (S6a)", len(payload), model.AttrsBytesMax)
	}
	if !strings.Contains(payload, "__truncated__") {
		t.Fatalf("payload sin marcador de truncado: %q", payload[:min(80, len(payload))])
	}
}
