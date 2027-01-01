package store

// Tests for step 4 (§12): sample writing + a correct hourly rollup (golden
// against SQL) and retention (raw 7 days → rollup BEFORE deletion, C5/§6.1).

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/harness/model"
)

func sample(agentID string, ts int64, tokens int64, state model.Estado, reason string, attrs map[string]any) model.Sample {
	return model.Sample{
		AgentID: agentID, Ts: ts, Tokens: &tokens,
		Estado: state, Confidence: model.ConfidenceMeasured, Reason: reason, Attrs: attrs,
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

func TestPersistCycleBasic(t *testing.T) {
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
		t.Fatalf("parent_agent_id = %q, want NULL (D6/X2: root session)", parent.String)
	}
	// sync_outbox: sync_seq = samples.id (fleet_events.seq pattern, §5).
	var seq, ready int64
	var kind, payload string
	if err := s.DB().QueryRow(`SELECT sync_seq, kind, payload, ready_at FROM sync_outbox`).Scan(&seq, &kind, &payload, &ready); err != nil {
		t.Fatalf("outbox: %v", err)
	}
	if seq != 1 || kind != "sample" || ready != 2000 {
		t.Fatalf("outbox seq=%d kind=%s ready=%d, want 1/sample/2000", seq, kind, ready)
	}
}

// TestCursorAdvancesInSameTransactionAsSamples (Task re-scoped, point 1):
// EVIDENCE that idempotence comes from the cursor advancing in the SAME
// transaction as the sample writes.
//
//   - The cursors upsert lives INSIDE the same s.WithTx as
//     samples/samples_rollup/sync_outbox/agent_locations (write_cycle.go,
//     PersistCycle): ONE COMMIT (§5: "one cycle = one commit"). There is no
//     separate "advance the cursor" step — the window between "commit
//     samples" and "advance the cursor" is structurally impossible: either
//     the whole transaction commits (samples AND cursor together) or the
//     whole transaction rolls back (neither). A kill -9 midway through the
//     transaction leaves the pages UNCOMMITTED in the WAL, which the next
//     open discards (SQLite's WAL commit atomicity): the crash simulator
//     between the steps has no observable intermediate state — the
//     demonstration is this test's TOTAL ROLLBACK.
//   - The ONLY writer of cursors in the code: PersistCycle (plus the
//     documented cleanup of INHERITED rows in daemon.limpiarCursorsHeredados,
//     which creates and advances no cursors).
func TestCursorAdvancesInSameTransactionAsSamples(t *testing.T) {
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
		t.Fatalf("cycle 1: %v", err)
	}
	cursorValue := func() string {
		t.Helper()
		var c string
		if err := s.DB().QueryRow(`SELECT cursor FROM cursors WHERE fuente = 'fuente-segura'`).Scan(&c); err != nil {
			t.Fatalf("cursor absent: %v", err)
		}
		return c
	}
	sampleCount := func() int {
		t.Helper()
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := cursorValue(); got != "123" {
		t.Fatalf("cursor after cycle 1 = %q, want 123", got)
	}
	if n := sampleCount(); n != 1 {
		t.Fatalf("samples after cycle 1 = %d, want 1", n)
	}

	// Cycle 2 with a FAILURE midway through the transaction (the outbox
	// payload fails AFTER inserting the sample and BEFORE the cursors
	// upsert — the same point as a process crash): the rollback must be
	// TOTAL — neither the sample nor the advanced CURSOR is visible.
	broken := func(int64, model.Sample) (string, string, error) {
		return "", "", fmt.Errorf("injected failure midway through the transaction")
	}
	err := s.PersistCycle(ctx, agents, samples,
		[]CursorRow{{Fuente: "fuente-segura", Cursor: "999", UpdatedAt: 3000}}, nil, nil, broken)
	if err == nil {
		t.Fatal("the injected failure did not propagate (broken test setup)")
	}
	if got := cursorValue(); got != "123" {
		t.Fatalf("the cursor ADVANCED to %q despite the midway transaction failure (idempotence window broken!): want 123", got)
	}
	if n := sampleCount(); n != 1 {
		t.Fatalf("samples after the failure = %d, want 1 (only the one from cycle 1)", n)
	}
	var outbox int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sync_outbox`).Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	if outbox != 1 {
		t.Fatalf("sync_outbox = %d rows after the failure, want 1 (only the one from cycle 1)", outbox)
	}

	// The CORRECTED cycle 2 advances samples and cursor TOGETHER (one
	// commit).
	if err := s.PersistCycle(ctx, agents, samples,
		[]CursorRow{{Fuente: "fuente-segura", Cursor: "999", UpdatedAt: 3000}}, nil, nil, outboxStub(t)); err != nil {
		t.Fatalf("corrected cycle 2: %v", err)
	}
	if got := cursorValue(); got != "999" {
		t.Fatalf("cursor after cycle 2 = %q, want 999", got)
	}
	if n := sampleCount(); n != 2 {
		t.Fatalf("samples after cycle 2 = %d, want 2 (samples and cursor advanced in the SAME commit)", n)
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

// TestRollupAccumulatesDeltasAndMaxState: deltas in the same bucket are
// SUMMED; max_estado takes the maximum severity (OK < WARNING < CRITICAL)
// and UNKNOWN is counted SEPARATELY (it neither degrades nor raises the
// maximum, §5).
func TestRollupAccumulatesDeltasAndMaxState(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_1"
	if err := s.PersistCycle(ctx, []AgentRow{{AgentID: agent, Harness: "opencode", FirstSeen: 1, LastSeen: 1}}, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	bucket := hourBucket(1_000_000)
	write := func(state model.Estado, in, out int64, cost *float64) {
		t.Helper()
		d := RollupDelta{BucketStart: bucket, AgentID: agent, TokensIn: in, TokensOut: out, CostUSD: cost, MaxEstado: state, Samples: 1}
		if err := s.PersistCycle(ctx, nil, nil, nil, []RollupDelta{d}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	write(model.EstadoOK, 10, 5, ptrF(0.1))
	// Source without cost: preserves the previous value.
	write(model.EstadoWarning, 20, 0, nil)
	write(model.EstadoUnknown, 1, 1, ptrF(0.2))
	write(model.EstadoOK, 0, 0, nil)

	rows := rollupRows(t, s)
	if len(rows) != 1 {
		t.Fatalf("rollup rows = %d, want 1", len(rows))
	}
	r := rows[0]
	if r.TokensIn != 31 || r.TokensOut != 6 {
		t.Fatalf("tokens in/out = %d/%d, want 31/6 (summed deltas)", r.TokensIn, r.TokensOut)
	}
	if r.MaxEstado != model.EstadoWarning {
		t.Fatalf("max_estado = %s, want WARNING (UNKNOWN is counted separately, §5)", r.MaxEstado)
	}
	if r.Samples != 4 {
		t.Fatalf("samples = %d, want 4", r.Samples)
	}
	if r.CostUSD == nil || *r.CostUSD < 0.2999 || *r.CostUSD > 0.3001 {
		t.Fatalf("cost_usd = %v, want ~0.3 (0.1+0.2; nil preserves the previous value)", r.CostUSD)
	}
}

// TestRollupGoldenAgainstSQL: golden of the SQL state of samples_rollup after
// one cycle with two agents and two buckets (regenerate:
// SCOUT_GOLDEN_UPDATE=1).
func TestRollupGoldenAgainstSQL(t *testing.T) {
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
		// cost_source: none → NULL.
		{BucketStart: h1, AgentID: a2, TokensIn: 200, TokensOut: 75, MaxEstado: model.EstadoOK, Samples: 1},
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
		t.Fatalf("rollup golden differs:\n--- want ---\n%s--- got ---\n%s", want, got)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// --- Retention (C5/§6.1): raw 7 days → rollup BEFORE deletion ---

// seedRaw inserts raw samples directly (the test controls the ts to simulate
// old data) with the SAME rule that the backfill will use.
func seedRaw(t *testing.T, s *Store, agent string, ts int64, in, out int64, state model.Estado) {
	t.Helper()
	if _, err := s.DB().Exec(`INSERT OR IGNORE INTO agents (agent_id, harness, first_seen, last_seen) VALUES (?, 'h', ?, ?)`, agent, ts, ts); err != nil {
		t.Fatal(err)
	}
	attrs, _ := json.Marshal(map[string]any{"tokens_input": in, "tokens_output": out})
	if _, err := s.DB().Exec(`INSERT INTO samples (agent_id, ts, tokens, estado, confidence, attrs)
		VALUES (?, ?, ?, ?, 'measured', ?)`,
		agent, ts, in+out, string(state), string(attrs)); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionRaw7DaysRollupBeforeDeletion(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_1"
	agent2 := "opencode:opencode.db:ses_2"
	now := time.Unix(1_800_000_000, 0) // fixed for determinism

	// Series with increasing cumulative values: three OLD buckets (>7 days)
	// and one recent sample (today).
	seedRaw(t, s, agent, now.Add(-9*24*time.Hour).UnixMilli(), 100, 50, model.EstadoOK)
	seedRaw(t, s, agent, now.Add(-9*24*time.Hour+2*3_600_000*time.Millisecond).UnixMilli(), 300, 100, model.EstadoWarning)
	seedRaw(t, s, agent, now.Add(-8*24*time.Hour).UnixMilli(), 500, 150, model.EstadoOK)
	seedRaw(t, s, agent, now.Add(-time.Hour).UnixMilli(), 700, 200, model.EstadoOK)
	// agent2: ONLY old samples → its latest old sample remains as the anchor
	// (the base for future cumulative deltas).
	seedRaw(t, s, agent2, now.Add(-8*24*time.Hour).UnixMilli(), 10, 5, model.EstadoOK)
	seedRaw(t, s, agent2, now.Add(-8*24*time.Hour+time.Minute).UnixMilli(), 30, 10, model.EstadoOK)

	st, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if st.RolledBuckets != 4 {
		t.Fatalf("RolledBuckets = %d, want 4 (old buckets were aggregated BEFORE deletion, C5)", st.RolledBuckets)
	}
	// Old raw data is deleted EXCEPT the anchor (agent2's latest sample).
	var oldCount int
	if err := s.DB().QueryRow(`SELECT count(*) FROM samples WHERE ts < ?`, now.Add(-7*24*time.Hour).UnixMilli()).Scan(&oldCount); err != nil {
		t.Fatal(err)
	}
	if oldCount != 1 {
		t.Fatalf("old raw rows = %d, want 1 (the agent's anchor survives as the delta base)", oldCount)
	}
	// The rollup retains the old buckets with deltas derived from raw data
	// (baseline 0 for each agent's first sample). agent1's recent sample does
	// NOT enter (it is not before the cutoff).
	rows := rollupRows(t, s)
	if len(rows) != 4 {
		t.Fatalf("rollup = %d rows, want 4", len(rows))
	}
	type row struct {
		ag  string
		in  int64
		out int64
		max model.Estado
		n   int
	}
	var got []row
	for _, r := range rows {
		got = append(got, row{r.AgentID, r.TokensIn, r.TokensOut, r.MaxEstado, r.Samples})
	}
	want := []row{
		// −9d+0h: first sample's delta (baseline 0).
		{agent, 100, 50, model.EstadoOK, 1},
		// −9d+2h: (300−100)+(100−50).
		{agent, 200, 50, model.EstadoWarning, 1},
		// −8d: (500−300)+(150−100).
		{agent, 200, 50, model.EstadoOK, 1},
		// Same bucket: 10+5 and then (30−10)+(10−5).
		{agent2, 30, 10, model.EstadoOK, 2},
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("rollup row %d = %+v, want %+v (deltas = difference of cumulative values)", i, got[i], w)
		}
	}
}

// TestRetentionRollup365: rollup older than 365 days is deleted (and raw
// data never needs it: it was already aggregated, C5).
func TestRetentionRollup365(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_1"
	if err := s.PersistCycle(ctx, []AgentRow{{AgentID: agent, Harness: "h", FirstSeen: 1, LastSeen: 1}}, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	old := now.AddDate(0, 0, -400).UnixMilli()
	recent := now.Add(-time.Hour).UnixMilli()
	if err := s.PersistCycle(ctx, nil, nil, nil, []RollupDelta{
		{BucketStart: hourBucket(old), AgentID: agent, TokensIn: 1, MaxEstado: model.EstadoOK, Samples: 1},
		{BucketStart: hourBucket(recent), AgentID: agent, TokensIn: 2, MaxEstado: model.EstadoOK, Samples: 1},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	st, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if st.DeletedRollup != 1 {
		t.Fatalf("DeletedRollup = %d, want 1 (365-day long retention, C5)", st.DeletedRollup)
	}
	if n := len(rollupRows(t, s)); n != 1 {
		t.Fatalf("remaining rollup = %d, want 1", n)
	}
}

// TestRetentionPrunesAgentsAndTrimsOutbox: agents without samples for >
// 90 days are pruned (§5), and unsent sync_outbox older than 30 days is
// trimmed (§5).
func TestRetentionPrunesAgentsAndTrimsOutbox(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	old := now.AddDate(0, 0, -120).UnixMilli()
	recent := now.Add(-time.Hour).UnixMilli()
	for _, agent := range []struct {
		id string
		ts int64
	}{
		{"opencode:opencode.db:ses_vieja", old},
		{"opencode:opencode.db:ses_viva", recent},
	} {
		if err := s.PersistCycle(ctx, []AgentRow{{AgentID: agent.id, Harness: "h", FirstSeen: agent.ts, LastSeen: agent.ts}}, nil, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	// The old agent also has rollup → it is NOT pruned (§5: rows without
	// SAMPLES > 90 days; the rollup remains useful).
	if err := s.PersistCycle(ctx, nil, nil, nil, []RollupDelta{
		{BucketStart: hourBucket(old), AgentID: "opencode:opencode.db:ses_vieja", TokensIn: 1, MaxEstado: model.EstadoOK, Samples: 1},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at)
		VALUES (900, 'sample', '{}', ?), (901, 'sample', '{}', ?)`, old, recent); err != nil {
		t.Fatal(err)
	}
	st, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if st.PrunedAgents != 0 {
		t.Fatalf("PrunedAgents = %d, want 0 (the old agent retains rollup; §5: rows without samples)", st.PrunedAgents)
	}
	if st.TrimmedOutbox != 1 {
		t.Fatalf("TrimmedOutbox = %d, want 1 (30 days unsent, §5)", st.TrimmedOutbox)
	}
	// Without rollup, the old agent IS pruned.
	if _, err := s.DB().Exec(`DELETE FROM samples_rollup WHERE agent_id = 'opencode:opencode.db:ses_vieja'`); err != nil {
		t.Fatal(err)
	}
	st, err = s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if st.PrunedAgents != 1 {
		t.Fatalf("PrunedAgents = %d, want 1 (agent without samples or rollup > 90 days, §5)", st.PrunedAgents)
	}
}

// TestOutboxTruncated8KB: the outbox payload respects the S6a limit (8 KB)
// with a truncation marker — the policy lives in store.TruncatePayload and
// PersistCycle ALWAYS applies it (§5: truncation on write, step 4).
func TestOutboxTruncated8KB(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:opencode.db:ses_big"
	big := model.Sample{
		AgentID: agent, Ts: 1000, Estado: model.EstadoOK,
		Confidence: model.ConfidenceMeasured, Reason: "actividad_reciente",
		// attrs ≤ 8 KB (model S6a)…
		Attrs: map[string]any{"grande": strings.Repeat("a", 8100)},
	}
	if err := s.PersistCycle(ctx,
		[]AgentRow{{AgentID: agent, Harness: "h", FirstSeen: 1, LastSeen: 1}},
		[]model.Sample{big}, nil, nil, nil,
		func(seq int64, sm model.Sample) (string, string, error) {
			b, _ := json.Marshal(sm)
			if len(b) <= model.AttrsBytesMax {
				t.Fatalf("test payload does not exceed the limit: %d", len(b))
			}
			// Payload > 8 KB → S6a truncation with marker.
			return "sample", string(b), nil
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
	// Dropping attrs is enough here: the canonical shape is the sample with
	// "attrs_truncated": true and NO "__truncated__" marker.
	if !strings.Contains(payload, `"attrs_truncated":true`) {
		t.Fatalf("payload without attrs_truncated marker: %q", payload[:min(80, len(payload))])
	}
	if strings.Contains(payload, `"__truncated__"`) {
		t.Fatalf("attrs-truncated payload must not mix the minimal marker: %q", payload[:min(120, len(payload))])
	}
}
