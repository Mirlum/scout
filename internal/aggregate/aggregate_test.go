package aggregate

// Tests for step 4: intervals/deltas, 8 KB truncation (S6a, through store),
// and the dedup-state cap (H1) with consolidation.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/store"
)

func mkSample(agentID string, ts int64, in, out int64, cost float64, hasCost bool) model.Sample {
	attrs := map[string]any{}
	if in != 0 || out != 0 {
		// float64: attrs travel through JSON (as in samples.attrs, §5) —
		// CumulativeOf extracts the same shape as the database.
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

// TestDeltasAgainstCumulative: parsers emit per-session CUMULATIVE values
// (R14 session_v2_columns / H1 sumUsage); the rollup needs PERIOD
// consumption: delta = cum(sample) − cum(previous sample for the agent).
func TestDeltasAgainstCumulative(t *testing.T) {
	agent := "opencode:opencode.db:ses_1"
	t1 := int64(3_900_000_000)
	t2 := t1 + 1000
	t3 := int64(7_500_000_000)

	var prev Cumulative
	// First sample: baseline 0 → delta = the full cumulative value (historical
	// consumption attributed to the agent's first bucket).
	d1 := DeltaOf(prev, mkSample(agent, t1, 100, 50, 0.25, true))
	if d1.TokensIn != 100 || d1.TokensOut != 50 || d1.Cost != 0.25 {
		t.Fatalf("delta1 = %+v, want in=100 out=50 cost=0.25", d1)
	}
	if d1.BucketStart != HourBucket(t1) {
		t.Fatalf("bucket1 = %d, want %d (hourly alignment)", d1.BucketStart, HourBucket(t1))
	}
	prev = CumulativeOf(mkSample(agent, t1, 100, 50, 0.25, true))
	// Second sample (same bucket, more consumption): the period delta.
	d2 := DeltaOf(prev, mkSample(agent, t2, 300, 100, 0.75, true))
	if d2.TokensIn != 200 || d2.TokensOut != 50 || d2.Cost != 0.5 {
		t.Fatalf("delta2 = %+v, want in=200 out=50 cost=0.5", d2)
	}
	prev = CumulativeOf(mkSample(agent, t2, 300, 100, 0.75, true))
	// Third sample in ANOTHER bucket: its own delta and bucket.
	d3 := DeltaOf(prev, mkSample(agent, t3, 310, 100, 0.75, true))
	if d3.TokensIn != 10 || d3.TokensOut != 0 || d3.BucketStart != HourBucket(t3) {
		t.Fatalf("delta3 = %+v, want in=10 out=0 bucket=%d", d3, HourBucket(t3))
	}
}

// TestNegativeDeltaClamped: a reset state (transcript rewritten under the
// cursor, R13) makes the cumulative value MOVE BACKWARD — the delta is
// clamped to 0: those tokens were already counted in the previous series.
func TestNegativeDeltaClamped(t *testing.T) {
	agent := "claude-code:s1.jsonl:s1"
	prev := Cumulative{In: 500, Out: 200}
	d := DeltaOf(prev, mkSample(agent, 1000, 100, 50, 0, false))
	if d.TokensIn != 0 || d.TokensOut != 0 {
		t.Fatalf("negative delta = in=%d out=%d, want 0/0 (clamped)", d.TokensIn, d.TokensOut)
	}
}

// TestDeltaWithoutBreakdownUsesTotalIn: without a breakdown in attrs, the
// total goes to tokens_in (§5 rollup: "breakdown if the source provides it
// (attrs); otherwise, total in tokens_in").
func TestDeltaWithoutBreakdownUsesTotalIn(t *testing.T) {
	s := model.Sample{
		AgentID: "x", Ts: 1000, Estado: model.EstadoOK, Confidence: model.ConfidenceMeasured,
		Reason: "actividad_reciente",
	}
	tok := int64(777)
	s.Tokens = &tok
	d := DeltaOf(Cumulative{}, s)
	if d.TokensIn != 777 || d.TokensOut != 0 {
		t.Fatalf("delta without breakdown = %+v, want in=777 out=0", d)
	}
}

// TestNoCostIsAbsent: cost_source: none (H3) → no cost in the delta.
func TestNoCostIsAbsent(t *testing.T) {
	d := DeltaOf(Cumulative{}, mkSample("x", 1000, 10, 5, 0, false))
	if d.HasCost {
		t.Fatalf("delta with cost but no source: %+v (cost_source none, H3)", d)
	}
}

// TestOutboxKinds: kind by state (§5); schema UNKNOWN samples are 'drift';
// stale/daemon_not_running are NEVER persisted (C1: evaluated on read).
func TestOutboxKinds(t *testing.T) {
	cases := []struct {
		state  model.Estado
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
		s := model.Sample{AgentID: "x", Estado: tc.state, Reason: tc.reason, Confidence: model.ConfidenceMeasured}
		if got := OutboxKind(s); got != tc.want {
			t.Errorf("OutboxKind(%s/%s) = %s, want %s", tc.state, tc.reason, got, tc.want)
		}
	}
}

// TestBudgetEval: WARNING for consumption above the threshold and CRITICAL for
// exhausted budget (§1.5); it ONLY raises the state — a CRITICAL caused by an
// agent failure (E1) is not lowered. The caller passes PER-WINDOW consumption
// already summed (deltas from samples_rollup inside the window + the delta of
// the current sample): the session cumulative value NEVER enters (it would
// inflate the window with the history).
func TestBudgetEval(t *testing.T) {
	b := Budget{WindowMS: 24 * 3_600_000, WarningTokens: 100, CriticalTokens: 1000, WarningCost: 1.0, CriticalCost: 10.0}
	if pair, ok := BudgetEval(50, 0, b); ok {
		t.Fatalf("50 < warning(100): %s/%s triggered", pair.Estado(), pair.Motivo())
	}
	if pair, ok := BudgetEval(900, 0, b); !ok || pair.Estado() != model.EstadoWarning || pair.Motivo() != "budget_warning" {
		t.Fatalf("900 in window ≥ 100 warning: %s/%s", pair.Estado(), pair.Motivo())
	}
	if pair, ok := BudgetEval(1500, 0, b); !ok || pair.Estado() != model.EstadoCritical || pair.Motivo() != "budget_exhausted" {
		t.Fatalf("1500 in window ≥ 1000 critical: %s/%s", pair.Estado(), pair.Motivo())
	}
	// By cost.
	if pair, ok := BudgetEval(0, 11.0, b); !ok || pair.Estado() != model.EstadoCritical || pair.Motivo() != "budget_exhausted" {
		t.Fatalf("cost 11 ≥ 10: %s/%s", pair.Estado(), pair.Motivo())
	}
	// Disabled (WindowMS 0) and without thresholds.
	if pair, _ := BudgetEval(500, 0, Budget{}); pair.Estado() != "" {
		t.Fatalf("disabled budget raised the state: %s", pair.Estado())
	}
}

func mkState(source string, prefix string, turns int) *parse.JSONLSourceState {
	st := &parse.JSONLSourceState{
		Fuente: source,
		Usage:  map[string]parse.JSONLUsage{},
	}
	for i := 0; i < turns; i++ {
		id := fmt.Sprintf("%s_%03d", prefix, i) // lexicographic = pass order
		st.Usage[id] = parse.JSONLUsage{InputTokens: 10, OutputTokens: 5}
	}
	return st
}

// openDedupStore opens a temporary buffer (the BY-ROW store for the dedup
// state, §5 v1.5) and the state store on top. An empty legacyPath means no
// legacy file.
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

// totalsOf sums a state's usage (the EXACT golden invariant).
func totalsOf(st *parse.JSONLSourceState) parse.JSONLUsage {
	var total parse.JSONLUsage
	for _, u := range st.Usage {
		total = total.Add(u)
	}
	return total
}

// TestDedupStateCapConsolidation: with a cap, the oldest entries are
// CONSOLIDATED (not lost): the cumulative totals remain EXACT and memory is
// bounded by O(cap).
func TestDedupStateCapConsolidation(t *testing.T) {
	dir := t.TempDir()
	_, d := newDedup(t, dir, 8, 0)

	// The source returned by Ingest is the states map key: use the SAME key
	// (safe source, C4).
	source := "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl"
	res := &parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		source: mkState(source, "old", 12),
	}}
	d.Ingest(res, nil)

	st, _ := d.State(source)
	if st == nil {
		t.Fatal("state not recorded")
	}
	if len(st.Usage) > 8 {
		t.Fatalf("usage = %d entries, want ≤ cap 8 (bounded memory)", len(st.Usage))
	}
	// EXACT totals: consolidation is associative addition, nothing is lost.
	if got := totalsOf(st); got.InputTokens != 120 || got.OutputTokens != 60 {
		t.Fatalf("totals after consolidation = %+v, want 120/60 (consolidation does NOT lose metrics)", got)
	}
	// The consolidated entry exists.
	if _, ok := st.Usage[ConsolidatedKey]; !ok {
		t.Fatal("missing consolidated entry (evicted entries must be summed, not disappear)")
	}
	// The BY-ROW store is equally bounded and has exact totals: a restart (a
	// new instance over the SAME buffer) reloads the consolidated state from
	// the rows — nothing is lost between the file and the rows.
	d2 := NewDedupStateStore(storeOf(t, dir), "", 512, 0)
	stReloaded, _ := d2.State(source)
	if stReloaded == nil {
		t.Fatal("state did not survive in the buffer rows")
	}
	if len(stReloaded.Usage) != len(st.Usage) {
		t.Fatalf("reloaded rows = %d, want %d (the store replicates the bounded state)", len(stReloaded.Usage), len(st.Usage))
	}
	if got := totalsOf(stReloaded); got != totalsOf(st) {
		t.Fatalf("row totals = %+v, want %+v", got, totalsOf(st))
	}
}

// storeOf opens the existing buffer in dir as a new instance (simulated
// restart).
func storeOf(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestDedupLoadRecapsNextOrdWithoutDuplicates covers B4: a persisted source
// ABOVE the cap is recapped when loaded. The batch's next_ord must start from
// the PERSISTED value (meta.NextOrd), not an empty in-memory map: previously,
// the consolidated entry was born with ord=0 (at the front) and next_ord
// remained 1, duplicating ords with the rest (1..N) and corrupting the FIFO.
func TestDedupLoadRecapsNextOrdWithoutDuplicates(t *testing.T) {
	dir := t.TempDir()
	s, _ := openDedupStore(t, dir)
	const source = "f1"
	const n = 12
	lot := store.DedupLot{Meta: store.DedupSourceRow{
		Source: source, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: n, UpdatedAt: 3000,
	}}
	for i := 0; i < n; i++ {
		lot.Upserts = append(lot.Upserts, store.DedupUsageRow{
			Source: source, ID: fmt.Sprintf("msg_%02d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i),
		})
	}
	if err := s.WriteDedupSources([]store.DedupLot{lot}); err != nil {
		t.Fatal(err)
	}

	// New instance with cap 8: load recaps 12 → 5 (4 live + consolidated).
	d := NewDedupStateStore(storeOf(t, dir), "", 8, 0)
	st, _ := d.State(source)
	if st == nil {
		t.Fatal("state was not loaded from the store")
	}
	if got := d.nextOrd[source]; got != n+1 {
		t.Fatalf("in-memory next_ord after recapping = %d, want %d (starts from persisted + consolidated)", got, n+1)
	}
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	meta, rows, ok, err := s.LoadDedupSource(source)
	if err != nil || !ok {
		t.Fatalf("LoadDedupSource: ok=%v err=%v", ok, err)
	}
	if meta.NextOrd != n+1 {
		t.Fatalf("persisted next_ord = %d, want %d", meta.NextOrd, n+1)
	}
	if len(rows) != 5 {
		t.Fatalf("recapped rows = %d, want 5 (4 live + consolidated, same as the in-memory path)", len(rows))
	}
	ords := map[int64]bool{}
	var ordList []int64
	var totalIn, totalOut int64
	for _, r := range rows {
		if ords[r.Ord] {
			t.Fatalf("duplicate ord %d after recapping (corrupt FIFO): %+v", r.Ord, rows)
		}
		ords[r.Ord] = true
		ordList = append(ordList, r.Ord)
		totalIn += r.InputTokens
		totalOut += r.OutputTokens
	}
	t.Logf("B4 after load/recap: next_ord=%d, ords=%v (consolidated at the end, without duplicates)", meta.NextOrd, ordList)
	if totalIn != n*10 || totalOut != n*5 {
		t.Fatalf("totals = %d/%d, want %d/%d (recapping does not lose metrics)", totalIn, totalOut, n*10, n*5)
	}
	last := rows[len(rows)-1]
	if last.ID != ConsolidatedKey || last.Ord != n {
		t.Fatalf("consolidated entry did not remain at the END of the FIFO with ord=%d: %+v", n, last)
	}
	// The in-memory order does not retain evicted ids (the 0..7 front left).
	for _, id := range d.order[source] {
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
			t.Fatalf("evicted id %s (ord %d) remains in the cache order: %v", id, ord, d.order[source])
		}
	}
}

// TestDedupForgetClearsStore: Forget (wired to the daemon's file-id reset)
// deletes the rows AND the source's metadata row and clears the cache; the
// source is rebuilt from scratch on the next pass.
func TestDedupForgetClearsStore(t *testing.T) {
	dir := t.TempDir()
	s, d := newDedup(t, dir, 512, 0)
	const source = "f1"
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		source: mkState(source, "m", 3),
	}}, nil)
	if _, _, ok, err := s.LoadDedupSource(source); err != nil || !ok {
		t.Fatalf("state before Forget: ok=%v err=%v", ok, err)
	}
	d.Forget(source)
	if _, _, ok, err := s.LoadDedupSource(source); err != nil || ok {
		t.Fatalf("source survived Forget: ok=%v err=%v", ok, err)
	}
	if n, err := s.CountDedupRows(context.Background()); err != nil || n != 0 {
		t.Fatalf("dedup_state after Forget = %d (err %v), want 0", n, err)
	}
	if st, _ := d.State(source); st != nil {
		t.Fatalf("cache survived Forget: %+v", st)
	}
}

// TestDedupForgetPurgesConsolidationBatch covers the re-review gap: `load`
// queued a consolidation batch when the persisted source exceeded the cap.
// If the file-id changes in the SAME cycle, `Forget` + reparse must discard
// THAT batch: the next flush would write the OLD file's __consolidated__ +
// its metadata in the same transaction as the fresh diff; because prior ==
// nil there are no deletes and the old cumulative value survives in the new
// file.
func TestDedupForgetPurgesConsolidationBatch(t *testing.T) {
	dir := t.TempDir()
	s, d := newDedup(t, dir, 4, 0) // cap 4: 10 persisted rows → load consolidates
	const source = "f1"
	lot := store.DedupLot{Meta: store.DedupSourceRow{
		Source: source, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 10, UpdatedAt: 3000,
	}}
	for i := 0; i < 10; i++ {
		lot.Upserts = append(lot.Upserts, store.DedupUsageRow{
			Source: source, ID: fmt.Sprintf("old_%02d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i),
		})
	}
	if err := s.WriteDedupSources([]store.DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	// load recaps (10 → 3) and QUEUES the old file's batch
	// (__consolidated__ = 80/40 from the 8 evicted ids).
	if st, _ := d.State(source); st == nil {
		t.Fatal("old state was not loaded")
	}
	if len(d.directLots) != 1 {
		t.Fatalf("load did not queue the consolidation batch: %d batches", len(d.directLots))
	}
	// The file-id changes: the wiring forgets the source BEFORE the Ingest
	// flush.
	d.Forget(source)
	if len(d.directLots) != 0 {
		t.Errorf("Forget left %d batch(es) pending for the forgotten source: %+v", len(d.directLots), d.directLots)
	}
	// Reparse the NEW file: 3 ids with 10/5 each (30/15).
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		source: mkState(source, "new", 3),
	}}, nil)
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	_, rows, ok, err := s.LoadDedupSource(source)
	if err != nil || !ok {
		t.Fatalf("new file state: ok=%v err=%v", ok, err)
	}
	var totalIn, totalOut int64
	for _, r := range rows {
		if r.ID == ConsolidatedKey {
			t.Fatalf("the old file's __consolidated__ reappeared: %+v", rows)
		}
		totalIn += r.InputTokens
		totalOut += r.OutputTokens
	}
	// Only the new file. Without the fix the totals would be 110/55: the old
	// file's 80/40 consolidated value survives and is added to the new 30/15.
	if totalIn != 30 || totalOut != 15 {
		t.Fatalf("totals = %d/%d, want 30/15 (only the new file; 110/55 = old-value leak)", totalIn, totalOut)
	}
}

// TestDedupStatePersistsWithoutCWD: the state does NOT carry the cleartext
// CWD in the BY-ROW store (§6.2: "it travels only through redaction") — the
// table has no column for it — and it reloads functionally (the daemon
// reinjects the in-memory CWD through cwdCache; after a restart the next line
// with a cwd restores it).
func TestDedupStatePersistsWithoutCWD(t *testing.T) {
	dir := t.TempDir()
	s, d := newDedup(t, dir, 512, 0)
	st := &parse.JSONLSourceState{
		Fuente: "f1", Usage: map[string]parse.JSONLUsage{"msg_1": {InputTokens: 10}},
		CWD: "C:/Users/dev/CLIENTES/acme-corp", // never in the store
	}
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{"f1": st}}, nil)
	// Sweep the new table: the cleartext CWD is in NO row.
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
					t.Fatalf("cleartext CWD in %s (column %s, §6.2): %s", table, cols[i], b)
				}
			}
		}
		rows.Close()
	}
	// Reload (simulated restart): the state returns without the CWD; the
	// daemon reinjects it from memory through cwdCache.
	d2 := NewDedupStateStore(storeOf(t, dir), "", 512, 0)
	loaded, cwd := d2.State("f1")
	if loaded == nil || len(loaded.Usage) != 1 {
		t.Fatalf("reloaded state: %+v", loaded)
	}
	if cwd != "" {
		t.Fatalf("the CWD must not have persisted: %q (after a restart it is restored with the next cwd line)", cwd)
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

// TestDedupFIFOEvictsOldest: the cap exits through the FRONT of the order —
// OLD passes are consolidated before the recent pass (the ids from the latest
// pass are the ones that can continue deduplicating a turn split across two
// passes, H1). The test simulates the parser's REAL flow: pass 1 (12 turns)
// → the consolidated state returns as the parser's prior → pass 2 (4 new
// turns, last-value-wins merge) → Ingest.
func TestDedupFIFOEvictsOldest(t *testing.T) {
	_, d := newDedup(t, t.TempDir(), 8, 0)
	f1 := "f1"

	// Pass 1: 12 turns in the source.
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{
		f1: mkState(f1, "old", 12),
	}}, nil)

	// Parser merge (mergeStates, H1): consolidated prior + 4 new turns —
	// last value wins by id.
	prior, _ := d.State(f1)
	merged := mkState(f1, "new", 4)
	for id, u := range prior.Usage {
		merged.Usage[id] = u // the prior lives inside the merged state
	}
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f1: merged}}, nil)

	st, _ := d.State(f1)
	if len(st.Usage) > 8 {
		t.Fatalf("usage = %d entries, want ≤ cap 8 (the cap is ALWAYS satisfied)", len(st.Usage))
	}
	// Every id from the old pass was consolidated (the FIFO front exits
	// first).
	for id := range mkState(f1, "old", 12).Usage {
		if _, ok := st.Usage[id]; ok {
			t.Fatalf("old id %s survived (the cap consolidates old passes first)", id)
		}
	}
	// EXACT totals: 16 turns × 10/5 (consolidation is associative).
	total := parse.JSONLUsage{}
	for _, u := range st.Usage {
		total = total.Add(u)
	}
	if total.InputTokens != 160 || total.OutputTokens != 80 {
		t.Fatalf("totals = %+v, want 160/80 (exact despite the cap)", total)
	}
	if _, ok := st.Usage[ConsolidatedKey]; !ok {
		t.Fatal("missing consolidated entry (evicted entries are SUMMED, not lost)")
	}
}

// TestGlobalDedupStateCap: the GLOBAL cap at Store scale (v1.5 §9.4) —
// under pressure, the least recently active sources are consolidated down to
// their hot window; the total is bounded and the per-source totals remain
// EXACT (the associative sum of __consolidated__ is the invariant).
func TestGlobalDedupStateCap(t *testing.T) {
	_, d := newDedup(t, t.TempDir(), 512, 24) // per-source cap 512, GLOBAL 24
	const sources = 10
	const turns = 100
	for i := 0; i < sources; i++ {
		f := fmt.Sprintf("hash/f%02d.jsonl", i)
		st := mkState(f, "t", turns)
		st.LastSeenMS = int64(1000 + i) // distinct activity per source
		d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f: st}}, nil)
	}
	// Bounded total (enforceTotalCap) — with the floor swept down to the
	// minimum.
	total := 0
	for _, st := range d.states {
		total += len(st.Usage)
	}
	if total > 24 {
		t.Fatalf("total entries = %d, want ≤ global cap 24 (bounded at Store scale)", total)
	}
	// EXACT totals per source: consolidation is associative, nothing is lost
	// (the golden totals invariant).
	for source, st := range d.states {
		var acc parse.JSONLUsage
		for _, u := range st.Usage {
			acc = acc.Add(u)
		}
		if acc.InputTokens != turns*10 || acc.OutputTokens != turns*5 {
			t.Fatalf("totals for %s = %+v, want %d/%d (the global cap does NOT lose metrics)",
				source, acc, turns*10, turns*5)
		}
		if _, ok := st.Usage[ConsolidatedKey]; !ok {
			t.Fatalf("source %s has no consolidated entry", source)
		}
	}
}

// TestDedupTouchedSurvivesCap: ids whose value CHANGED in the latest pass go
// to the end of the FIFO — an open turn split across passes (last value wins,
// H1) cannot be evicted by newer ids.
func TestDedupTouchedSurvivesCap(t *testing.T) {
	_, d := newDedup(t, t.TempDir(), 8, 0)
	f1 := "f1"
	// Pass 1: 8 turns (cap 8: no consolidation).
	st1 := mkState(f1, "a", 8)
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f1: st1}}, nil)
	// Pass 2: the open id a000 CHANGES value (same turn, final usage line) +
	// 4 new turns → 12 entries > cap 8.
	prior, _ := d.State(f1)
	merged := mkState(f1, "n", 4)
	for id, u := range prior.Usage {
		merged.Usage[id] = u
	}
	// Touched.
	merged.Usage["a_000"] = parse.JSONLUsage{InputTokens: 999, OutputTokens: 1}
	d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f1: merged}}, nil)
	st, _ := d.State(f1)
	if len(st.Usage) > 8 {
		t.Fatalf("usage = %d, want ≤ 8", len(st.Usage))
	}
	u, ok := st.Usage["a_000"]
	if !ok {
		t.Fatal("touched id was evicted (the hot window must cover the open turn)")
	}
	if u.InputTokens != 999 {
		t.Fatalf("touched id value = %+v, want 999/1 (last value wins)", u)
	}
	// EXACT totals: consolidated a_001..a_007 + n_000 (8×(10,5)) +
	// surviving a_000(999,1) + n_001..n_003 (3×(10,5)).
	var acc parse.JSONLUsage
	for _, v := range st.Usage {
		acc = acc.Add(v)
	}
	if acc.InputTokens != 8*10+999+3*10 || acc.OutputTokens != 8*5+1+3*5 {
		t.Fatalf("totals = %+v (exact despite the cap + touched)", acc)
	}
}

// TestDedupLegacyMigrationToRows: the legacy v2 parser_state.json is
// MIGRATED to the buffer rows on the daemon's first startup (one atomic
// transaction) and the file is RETIRED — nothing is lost (exact totals per
// source, reconstructed FIFO order) and a second Load does not reimport.
func TestDedupLegacyMigrationToRows(t *testing.T) {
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
	discarded, err := d.Load()
	if err != nil {
		t.Fatalf("migration: %v", err)
	}
	if discarded {
		t.Fatal("a valid v2 must not be discarded: it is migrated")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the legacy file was NOT retired after migration (stat err=%v)", err)
	}
	// The rows exist: EXACT totals and reconstructed FIFO order.
	st1, _ := d.State("f1")
	if st1 == nil {
		t.Fatal("f1 was not migrated")
	}
	if got := totalsOf(st1); got.InputTokens != 17 || got.OutputTokens != 4 {
		t.Fatalf("migrated totals for f1 = %+v, want 17/4 (nothing is lost during migration)", got)
	}
	if len(d.order["f1"]) != 2 || d.order["f1"][0] != "msg_1" || d.order["f1"][1] != "msg_2" {
		t.Fatalf("migrated FIFO order = %v, want [msg_1 msg_2]", d.order["f1"])
	}
	if len(st1.SpawnedAgents) != 1 {
		t.Fatalf("migrated spawned entry was lost: %+v", st1.SpawnedAgents)
	}
	st2, _ := d.State("f2")
	if st2 == nil || st2.Usage["msg_3"].InputTokens != 99 {
		t.Fatalf("f2 was not migrated: %+v", st2)
	}
	// A second Load (file already retired): it does not reimport or delete.
	d2 := NewDedupStateStore(storeOf(t, dir), path, 512, 32768)
	if discarded, err := d2.Load(); err != nil || discarded {
		t.Fatalf("Load without legacy file: (%v, %v)", discarded, err)
	}
	st2b, _ := d2.State("f2")
	if st2b == nil || st2b.Usage["msg_3"].InputTokens != 99 {
		t.Fatalf("second Load modified the rows: %+v", st2b)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM dedup_state`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("dedup_state = %d rows, want 3 (without reimport or duplicates)", n)
	}
}

// TestDedupLegacyV1MigrationDiscarded: the v1 format (parser-relative keys,
// a step 4 defect — not recoverable) is DISCARDED on load and the file is
// retired (there is no Save that rewrites it: the store is the buffer).
func TestDedupLegacyV1MigrationDiscarded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "parser_state.json")
	v1 := `{"version":1,"sources":{"f1":{"state":{"fuente":"f1","usage":{"msg_1":{"input_tokens":10}},"tool_calls":0},"order":["msg_1"]}}}`
	if err := os.WriteFile(path, []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	_, d := newDedup(t, dir, 512, 32768)
	d.legacy = path
	discarded, err := d.Load()
	if err != nil {
		t.Fatalf("readable v1 without error: %v", err)
	}
	if !discarded {
		t.Fatal("Load did not report the v1 discard (the daemon must log it, WARN)")
	}
	if d.Len() != 0 {
		t.Fatalf("v1 should have been discarded: %d sources remain", d.Len())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the v1 file was NOT retired (stat err=%v)", err)
	}
}

// TestDedupCorruptLegacyMigrationPreservesFile: an unreadable JSON file is
// PRESERVED (resolution fallback) and the error is reported on every startup;
// the state is reconstructed from the cursors.
func TestDedupCorruptLegacyMigrationPreservesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "parser_state.json")
	if err := os.WriteFile(path, []byte(`{"version":2,"sources":`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, d := newDedup(t, dir, 512, 32768)
	d.legacy = path
	if _, err := d.Load(); err == nil {
		t.Fatal("a corrupt JSON file must report an error (reconstruction from cursors)")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the corrupt file was retired — it should have been preserved: %v", err)
	}
}
