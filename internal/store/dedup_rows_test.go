// Tests for the BY-ROW dedup-state store (§5 v1.5 — Task re-scoped 5):
// batch writing (diff), SQL consolidation of dormant sources (EXACT totals),
// and retention pruning.
package store

import (
	"context"
	"fmt"
	"sort"
	"testing"
)

func dedupLot(source string, ids map[string][2]int64, nextOrd int64) DedupLot {
	lot := DedupLot{Meta: DedupSourceRow{
		Source: source, FirstSeenMS: 1000, LastSeenMS: 2000,
		NextOrd: nextOrd, UpdatedAt: 3000,
	}}
	ord := int64(0)
	// Ords over SORTED KEYS: assigning ord by iterating the map made the
	// batch's FIFO depend on Go's random order (test flaky ~13%).
	keys := make([]string, 0, len(ids))
	for id := range ids {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	for _, id := range keys {
		usage := ids[id]
		lot.Upserts = append(lot.Upserts, DedupUsageRow{
			Source: source, ID: id,
			InputTokens: usage[0], OutputTokens: usage[1], Ord: ord,
		})
		ord++
	}
	return lot
}

// TestDedupRoundTripByRows: the batch (diff) persists and the per-source
// load reconstructs the state (meta + rows ordered by ord = FIFO).
func TestDedupRoundTripByRows(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	if err := s.WriteDedupSources([]DedupLot{dedupLot("f1", map[string][2]int64{
		"msg_1": {10, 4}, "msg_2": {7, 0},
	}, 2)}); err != nil {
		t.Fatal(err)
	}
	meta, rows, ok, err := s.LoadDedupSource("f1")
	if err != nil || !ok {
		t.Fatalf("LoadDedupSource: ok=%v err=%v", ok, err)
	}
	if meta.NextOrd != 2 || meta.FirstSeenMS != 1000 {
		t.Fatalf("meta = %+v", meta)
	}
	if len(rows) != 2 || rows[0].ID != "msg_1" || rows[1].ID != "msg_2" {
		t.Fatalf("rows ordered by ord = %+v, want [msg_1 msg_2] (FIFO front)", rows)
	}
	// Incremental diff: one id changes (last value wins) and another is
	// evicted.
	lot := dedupLot("f1", map[string][2]int64{"msg_2": {70, 7}}, 3)
	lot.Upserts[0].Ord = 2 // the touched id moves to the FIFO end
	lot.Deletes = []string{"msg_1"}
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	_, rows, _, err = s.LoadDedupSource("f1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "msg_2" || rows[0].InputTokens != 70 || rows[0].Ord != 2 {
		t.Fatalf("after the diff = %+v, want [msg_2 70/7 ord=2]", rows)
	}
	if n, err := s.CountDedupRows(ctx); err != nil || n != 1 {
		t.Fatalf("CountDedupRows = %d (err %v), want 1", n, err)
	}
	// Forget: the COMPLETE source disappears (no orphans).
	if err := s.DeleteDedupSource("f1"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := s.LoadDedupSource("f1"); ok {
		t.Fatal("source survived Forget (orphans in dedup_state)")
	}
}

// TestDedupConsolidationInSQL: SQL consolidation of a dormant source sums
// the FIFO front into '__consolidated__' (EXACT, associative totals) and
// moves it to the FIFO end (ord = next_ord).
func TestDedupConsolidationInSQL(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	ids := map[string][2]int64{}
	for i := 0; i < 10; i++ {
		ids[mapKey(i)] = [2]int64{10, 5}
	}
	if err := s.WriteDedupSources([]DedupLot{dedupLot("f1", ids, 10)}); err != nil {
		t.Fatal(err)
	}
	evicted, err := s.ConsolidateDedupSource(ctx, "f1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 6 {
		t.Fatalf("evicted = %d, want 6 (10 → target 4)", evicted)
	}
	_, rows, _, err := s.LoadDedupSource("f1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatalf("rows after consolidation = %d, want 5 (4 real + consolidated, as in the in-memory path)", len(rows))
	}
	var total DedupUsageRow
	for _, r := range rows {
		total.InputTokens += r.InputTokens
		total.OutputTokens += r.OutputTokens
	}
	if total.InputTokens != 100 || total.OutputTokens != 50 {
		t.Fatalf("totals after SQL consolidation = %d/%d, want 100/50 (NOTHING is lost)", total.InputTokens, total.OutputTokens)
	}
	// The consolidated entry is the LAST row (ord = next_ord 10; next_ord 11).
	if rows[len(rows)-1].ID != "__consolidated__" || rows[len(rows)-1].Ord != 10 {
		t.Fatalf("the consolidated entry did not move to the FIFO end: %+v", rows[len(rows)-1])
	}
	meta, _, _, _ := s.LoadDedupSource("f1")
	if meta.NextOrd != 11 {
		t.Fatalf("next_ord = %d, want 11 (FIFO sequence advanced)", meta.NextOrd)
	}
	// Consolidating again with the SAME target evicts ONE more (5 rows >
	// target 4, as in the in-memory path), and the totals remain exact
	// (idempotent in total).
	if evicted, _ := s.ConsolidateDedupSource(ctx, "f1", 4); evicted != 1 {
		t.Fatalf("second consolidation evicted %d, want 1 (5 rows > target 4)", evicted)
	}
	if _, rows, _, _ := s.LoadDedupSource("f1"); len(rows) != 4 {
		t.Fatalf("rows after the second consolidation = %d, want 4 (3 real + consolidated)", len(rows))
	}
}

// TestDedupConsolidationWithConsolidatedAtFront covers regression B3: the
// consolidated entry may be at the FIFO FRONT (legacy/corrupt state or, before
// the load fix, ord=0). The front SELECT must EXCLUDE it — if it selects it,
// the later DELETE removes the row that holds the totals and the dormant
// source loses its accumulated value. After consolidation: EXACT totals and
// exactly `target` rows (the consolidated entry is ONE of them and moves to
// the FIFO end).
func TestDedupConsolidationWithConsolidatedAtFront(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	const source = "f1"
	lot := DedupLot{Meta: DedupSourceRow{
		Source: source, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 7, UpdatedAt: 3000,
	}}
	// Consolidated entry at the front (ord 0) with the source's historical
	// accumulated value.
	lot.Upserts = append(lot.Upserts, DedupUsageRow{
		Source: source, ID: "__consolidated__",
		InputTokens: 50, OutputTokens: 25, Ord: 0,
	})
	for i := 0; i < 6; i++ {
		lot.Upserts = append(lot.Upserts, DedupUsageRow{
			Source: source, ID: fmt.Sprintf("msg_%d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i + 1),
		})
	}
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	before := sumUsageInSQL(t, s, source)
	if before != [2]int64{110, 55} {
		t.Fatalf("totals BEFORE = %v, want [110 55]", before)
	}

	evicted, err := s.ConsolidateDedupSource(ctx, source, 4)
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 3 {
		t.Fatalf("evicted = %d, want 3 (7 rows → target 4, without touching the consolidated entry)", evicted)
	}
	_, rows, _, err := s.LoadDedupSource(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("rows after consolidation = %d, want 4 (the consolidated entry is ONE target row)", len(rows))
	}
	if after := sumUsageInSQL(t, s, source); after != before {
		t.Fatalf("totals AFTER = %v, want %v (the front consolidated entry is NOT lost)", after, before)
	}
	if rows[len(rows)-1].ID != "__consolidated__" {
		t.Fatalf("the consolidated entry did not move to the FIFO end: %+v", rows)
	}
}

// TestDedupConsolidationTargetZeroOnlyConsolidated covers m6: with target 0
// and ONLY the consolidated row, there is no real entry to evict. The return
// value must reflect what was deleted (0), not the theoretical total-target
// deficit (1): the global cap uses the return value to subtract freed rows.
func TestDedupConsolidationTargetZeroOnlyConsolidated(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	const source = "f1"
	lot := DedupLot{Meta: DedupSourceRow{
		Source: source, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 5, UpdatedAt: 3000,
	}}
	lot.Upserts = append(lot.Upserts, DedupUsageRow{
		Source: source, ID: "__consolidated__", InputTokens: 30, OutputTokens: 15, Ord: 0,
	})
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	before := sumUsageInSQL(t, s, source)
	evicted, err := s.ConsolidateDedupSource(ctx, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 0 {
		t.Fatalf("evicted = %d, want 0 (only the consolidated entry; nothing deleted)", evicted)
	}
	if after := sumUsageInSQL(t, s, source); after != before {
		t.Fatalf("totals = %v, want %v (the consolidated entry is untouched)", after, before)
	}
	meta, rows, _, err := s.LoadDedupSource(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "__consolidated__" {
		t.Fatalf("rows = %+v, want only the consolidated entry", rows)
	}
	if meta.NextOrd != 5 {
		t.Fatalf("next_ord = %d, want 5 (no eviction means no advance)", meta.NextOrd)
	}
}

// TestDedupConsolidationSanitizesCorruptNextOrd covers m10: if next_ord is
// corrupt (≤ live ords), the consolidated entry must be born at
// max(MAX(ord)+1, next_ord) — it must not reuse an existing ord (which would
// duplicate the FIFO).
func TestDedupConsolidationSanitizesCorruptNextOrd(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	const source = "f1"
	lot := DedupLot{Meta: DedupSourceRow{
		// Intentionally corrupt: the live ords reach 4.
		Source: source, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 2, UpdatedAt: 3000,
	}}
	for i := 0; i < 5; i++ {
		lot.Upserts = append(lot.Upserts, DedupUsageRow{
			Source: source, ID: fmt.Sprintf("msg_%d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i),
		})
	}
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	evicted, err := s.ConsolidateDedupSource(ctx, source, 3)
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 2 {
		t.Fatalf("evicted = %d, want 2 (5 → target 3)", evicted)
	}
	meta, rows, _, err := s.LoadDedupSource(source)
	if err != nil {
		t.Fatal(err)
	}
	ords := map[int64]bool{}
	var consolidatedOrd int64 = -1
	for _, r := range rows {
		if ords[r.Ord] {
			t.Fatalf("duplicate ord %d after consolidation (corrupt next_ord): %+v", r.Ord, rows)
		}
		ords[r.Ord] = true
		if r.ID == "__consolidated__" {
			consolidatedOrd = r.Ord
		}
	}
	if consolidatedOrd != 5 {
		t.Fatalf("consolidated ord = %d, want 5 (max(MAX(ord)+1, corrupt next_ord))", consolidatedOrd)
	}
	if meta.NextOrd != 6 {
		t.Fatalf("next_ord = %d, want 6", meta.NextOrd)
	}
}

// sumUsageInSQL sums a source's totals IN THE STORE (the truth that the
// global cap sees for a dormant source).
func sumUsageInSQL(t *testing.T, s *Store, source string) [2]int64 {
	t.Helper()
	var in, out int64
	if err := s.DB().QueryRow(`SELECT COALESCE(sum(input_tokens),0), COALESCE(sum(output_tokens),0)
		FROM dedup_state WHERE fuente = ?`, source).Scan(&in, &out); err != nil {
		t.Fatal(err)
	}
	return [2]int64{in, out}
}

// TestDedupPrunedByRetention: sources without a touch since the cutoff are
// pruned (Compact §6.1): the accumulated value already lives in the samples.
func TestDedupPrunedByRetention(t *testing.T) {
	s := openWriter(t)
	lots := []DedupLot{
		dedupLot("live", map[string][2]int64{"m1": {1, 1}}, 1), // updated_at 3000
		dedupLot("dead", map[string][2]int64{"m2": {2, 2}}, 1), // updated_at 3000
	}
	lots[0].Meta.UpdatedAt = 9_000_000_000
	lots[1].Meta.UpdatedAt = 1_000
	if err := s.WriteDedupSources(lots); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneDedupStale(tx, 5_000_000_000)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// 1 usage row + 1 metadata row for the dead source.
	if n != 2 {
		t.Fatalf("pruned = %d rows, want 2 (usage + metadata for the dead source)", n)
	}
	if _, _, ok, _ := s.LoadDedupSource("live"); !ok {
		t.Fatal("the LIVE source was pruned (fresh updated_at)")
	}
	if _, _, ok, _ := s.LoadDedupSource("dead"); ok {
		t.Fatal("the dead source survived pruning (retention orphans)")
	}
}

func mapKey(i int) string {
	return "msg_" + string(rune('a'+i))
}
