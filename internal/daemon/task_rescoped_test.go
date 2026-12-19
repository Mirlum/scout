// Task re-scoped 5 (points 1 and 6): the safety of the cycle with the
// BY ROWS dedup store.
//
//   - Point 1 (idempotence by cursor): the window between the COMMIT of
//     the samples/cursor (PersistCycle, ONE tx) and the dedup batch (per
//     target) is SAFE — the cursor governs the re-read: simulate the total
//     loss of the batch (a crash between both commits) and check that the
//     restart does NOT duplicate nor lose tokens.
//   - Point 6 (rotation/truncation/file-id): with the new store, the reset
//     (H1: rewritten smaller than the cursor) and the file-id change
//     (Windows) leave the dedup rows CLEAN — no orphans.
package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/aggregate"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
)

// writeTranscript writes a synthetic claude-code transcript: ONE line
// assistant per turn with a UNIQUE message.id and a fixed usage 10/5.
func writeTranscript(t *testing.T, path string, ids []string) {
	t.Helper()
	var b strings.Builder
	for i, id := range ids {
		ts := fmt.Sprintf("2026-12-04T10:%02d:00.000Z", i)
		fmt.Fprintf(&b, `{"type":"assistant","sessionId":"s-rot","isSidechain":false,"cwd":"C:/Users/dev/project","timestamp":%q,`+
			`"message":{"role":"assistant","model":"claude-sonnet-4-5","id":%q,`+
			`"content":[{"type":"text","text":"turn"}],`+
			`"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`+"\n",
			ts, id)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// testDaemon builds the in-proc Daemon over a temporary buffer (the
// TestRekeyDedupStateSurvivesPass pattern).
func testDaemon(t *testing.T, dir string) (*Daemon, *store.Store) {
	t.Helper()
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("the claude-code manifest is missing")
	}
	key, err := redact.LoadOrCreate(filepath.Join(dir, "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := parse.NewJSONLScan(*m, parse.Thresholds{})
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	def := config.Defaults()
	dedup := aggregate.NewDedupStateStore(st, "", def.Aggregate.DedupStateCap, def.Aggregate.DedupStateTotalCap)
	d := &Daemon{
		store: st, key: key, dedup: dedup,
		baselines: map[string]aggregate.Cumulative{},
		host:      "test-host",
	}
	hp := &harnessPipeline{man: m, redactor: redactor, jsonl: scan, installed: true}
	d.pipelines = []*harnessPipeline{hp}
	return d, st
}

// rollupTokens returns the tokens of the rollup table.
func rollupTokens(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var tok int64
	if err := st.DB().QueryRow(`SELECT COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	return tok
}

// dedupIDs lists the row ids of a source in the store.
func dedupIDs(t *testing.T, st *store.Store, source string) map[string]bool {
	t.Helper()
	rows, err := st.DB().Query(`SELECT id FROM dedup_state WHERE fuente = ?`, source)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// assertNoOrphans: the rows table and the sources table are mirrors of
// each other (every row belongs to a registered source and every source
// has rows).
func assertNoOrphans(t *testing.T, st *store.Store) {
	t.Helper()
	var orphans int
	if err := st.DB().QueryRow(`SELECT count(*) FROM dedup_state d
		WHERE NOT EXISTS (SELECT 1 FROM dedup_sources s WHERE s.fuente = d.fuente)`).Scan(&orphans); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 {
		t.Fatalf("%d dedup rows with a non-existent source (orphans)", orphans)
	}
	var empty int
	if err := st.DB().QueryRow(`SELECT count(*) FROM dedup_sources s
		WHERE NOT EXISTS (SELECT 1 FROM dedup_state d WHERE d.fuente = s.fuente)`).Scan(&empty); err != nil {
		t.Fatal(err)
	}
	if empty != 0 {
		t.Fatalf("%d sources without dedup rows (orphan metadata)", empty)
	}
}

// TestCrashBetweenCommitAndIngestIsIdempotent (point 1): the cursor advances
// in the SAME tx as the samples (evidence in store/write_cycle_test.go);
// the dedup batch goes AFTER, per target — the window between both commits
// is safe: when the complete batch is lost (a simulated crash), the restart
// with the cursor already advanced does NOT re-read (the cursor rules), does
// NOT duplicate and does NOT lose.
func TestCrashBetweenCommitAndIngestIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	slugDir := filepath.Join(dir, "p1")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceRel := "11111111-2222-4333-8444-555555555555.jsonl"
	writeTranscript(t, filepath.Join(slugDir, sourceRel),
		[]string{"msg-a", "msg-b", "msg-c", "msg-d"})
	d, st := testDaemon(t, dir)
	ctx := context.Background()
	now := time.Now()

	// PASS 1: the samples+cursor committed; the dedup batch landed.
	if _, err := d.jsonlTargetCycle(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	tok1 := rollupTokens(t, st) // 4 turns × 15 = 60
	if tok1 != 60 {
		t.Fatalf("rollup after pass 1 = %d, want 60", tok1)
	}

	// SIMULATED CRASH between both commits: the dedup batch is lost COMPLETELY
	// (the SQL goes back to the state before the pass — as a rollback/crash
	// of that tx leaves it; the samples and the cursor stay).
	source := safeSource(d.key, "p1") + "/" + sourceRel
	for _, q := range []string{
		`DELETE FROM dedup_state WHERE fuente = ?`,
		`DELETE FROM dedup_sources WHERE fuente = ?`,
	} {
		if _, err := st.DB().Exec(q, source); err != nil {
			t.Fatal(err)
		}
	}

	// RESTART (a new instance = a cold-start daemon: the on-demand load finds
	// the store WITHOUT the source) + PASS 2 without new lines: the cursor is
	// at the end → nothing is re-read → delta 0 → the rollup does NOT grow
	// (no duplicates).
	d.dedup = aggregate.NewDedupStateStore(st, "",
		config.Defaults().Aggregate.DedupStateCap, config.Defaults().Aggregate.DedupStateTotalCap)
	if n, err := d.jsonlTargetCycle(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	} else if n != 1 {
		t.Fatalf("pass 2 produced %d samples, want 1 (one per session per pass)", n)
	}
	if tok := rollupTokens(t, st); tok != tok1 {
		t.Fatalf("the rollup grew after the crash+restart: %d → %d (duplicates! the cursor must govern the re-read)", tok1, tok)
	}

	// PASS 3 with NEW lines: only the new consumption enters the rollup
	// (the 4 old turns already counted are NOT re-attributed): 60 + 2×15 = 90.
	writeTranscript(t, filepath.Join(slugDir, sourceRel),
		[]string{"msg-a", "msg-b", "msg-c", "msg-d", "msg-e", "msg-f"})
	if _, err := d.jsonlTargetCycle(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	if tok := rollupTokens(t, st); tok != 90 {
		t.Fatalf("rollup after the new activity = %d, want 90 (60 already counted + 30 new; no gaps nor duplicates)", tok)
	}
	assertNoOrphans(t, st)
}

// TestRotationAndFileIDCleanRows (point 6): the reset by a rewrite below
// the cursor (H1) and the file-id change (Windows: delete+recreate) leave
// the BY ROWS store CLEAN — the rows of the ids that no longer exist are
// deleted by the diff (no accumulated orphan entries).
func TestRotationAndFileIDCleanRows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the NTFS file-id and the cursor re-derivation after delete+recreate are Windows-specific")
	}
	dir := t.TempDir()
	slugDir := filepath.Join(dir, "p1")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "11111111-2222-4333-8444-555555555555.jsonl"
	filePath := filepath.Join(slugDir, name)
	writeTranscript(t, filePath, []string{"msg-a", "msg-b", "msg-c", "msg-d"})
	d, st := testDaemon(t, dir)
	ctx := context.Background()
	now := time.Now()

	// PASS 1: 4 ids in the store.
	if _, err := d.jsonlTargetCycle(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	source := safeSource(d.key, "p1") + "/" + name
	if ids := dedupIDs(t, st, source); len(ids) != 4 {
		t.Fatalf("dedup rows after pass 1 = %d, want 4", len(ids))
	}
	stR1, _ := d.dedup.State(source)
	if stR1 == nil || len(stR1.Usage) != 4 {
		t.Fatalf("state after pass 1: %+v", stR1)
	}
	var inode1 string
	if err := st.DB().QueryRow(`SELECT COALESCE(inode,'') FROM cursors WHERE fuente = ?`, source).Scan(&inode1); err != nil {
		t.Fatal(err)
	}

	// ROTATION (H1): the transcript is REWRITTEN smaller than the cursor →
	// the state is reset → the diff deletes the rows of the ids that are gone.
	writeTranscript(t, filePath, []string{"msg-a", "msg-b"})
	if _, err := d.jsonlTargetCycle(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	stR2, _ := d.dedup.State(source)
	if stR2 == nil || len(stR2.Usage) != 2 {
		t.Fatalf("state after the reset = %+v, want 2 ids (a fresh state, without the inherited consolidation)", stR2)
	}
	ids := dedupIDs(t, st, source)
	if len(ids) != 2 || ids["msg-c"] || ids["msg-d"] {
		t.Fatalf("orphan rows after the reset: %v (the ids of the previous state must be deleted by the diff)", ids)
	}
	assertNoOrphans(t, st)

	// FILE-ID (Windows): delete + recreate → a new NTFS file-id; the cursor
	// is re-derived (a full re-parse) and the store stays clean.
	if err := os.Remove(filePath); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, filePath, []string{"msg-x", "msg-y", "msg-z"})
	if _, err := d.jsonlTargetCycle(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	stR3, _ := d.dedup.State(source)
	if stR3 == nil || len(stR3.Usage) != 3 {
		t.Fatalf("state after the new file-id = %+v, want 3 ids", stR3)
	}
	ids = dedupIDs(t, st, source)
	if len(ids) != 3 || ids["msg-a"] || ids["msg-b"] {
		t.Fatalf("orphan rows after the file-id change: %v", ids)
	}
	var inode2 string
	if err := st.DB().QueryRow(`SELECT COALESCE(inode,'') FROM cursors WHERE fuente = ?`, source).Scan(&inode2); err != nil {
		t.Fatal(err)
	}
	if inode1 != "" && inode2 != "" && inode1 == inode2 {
		t.Fatalf("the file-id did NOT change after delete+recreate (%s) — on %s the native file-id must be re-derived", inode1, runtime.GOOS)
	}
	assertNoOrphans(t, st)
}
