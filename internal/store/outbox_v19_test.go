package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testSamplePayload = `{"agent_id":"opencode:proj:sess","ts":1767225540000,"estado":"OK","confidence":"measured","reason":"ok","attrs":{"x":1}}`

func insertOutboxRow(t *testing.T, s *Store, syncSeq int64, kind, payload string, readyAt int64) {
	t.Helper()
	if _, err := s.DB().Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at) VALUES (?, ?, ?, ?)`,
		syncSeq, kind, payload, readyAt); err != nil {
		t.Fatalf("insert outbox row: %v", err)
	}
}

func TestFreshBufferV19InstanceAndOutboxIDs(t *testing.T) {
	s := openWriter(t)
	v, err := s.GetMeta("schema_version")
	if err != nil || v != SchemaVersion {
		t.Fatalf("schema_version = %q (%v), want SchemaVersion", v, err)
	}
	id, err := s.InstanceID()
	if err != nil || !isInstanceID(id) {
		t.Fatalf("InstanceID() = %q, %v; want 32 lowercase hex", id, err)
	}
	// Stable across reads.
	id2, err := s.InstanceID()
	if err != nil || id2 != id {
		t.Fatalf("instance_id changed: %q vs %q", id, id2)
	}

	insertOutboxRow(t, s, 10, "sample", testSamplePayload, 1000)
	insertOutboxRow(t, s, 11, "sample", testSamplePayload, 2000)
	ctx := context.Background()
	rows, err := s.OutboxBatch(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].OutboxID != 1 || rows[1].OutboxID != 2 {
		t.Fatalf("outbox ids = %+v, want 1,2", rows)
	}
	if rows[0].SyncSeq == nil || *rows[0].SyncSeq != 10 || rows[1].SyncSeq == nil || *rows[1].SyncSeq != 11 {
		t.Fatalf("sync_seq references lost: %+v", rows)
	}

	// Deleting every row must not reuse ids (AUTOINCREMENT sequence survives).
	if _, err := s.DB().Exec(`DELETE FROM sync_outbox`); err != nil {
		t.Fatal(err)
	}
	insertOutboxRow(t, s, 12, "sample", testSamplePayload, 3000)
	rows, err = s.OutboxBatch(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].OutboxID != 3 {
		t.Fatalf("outbox id after delete = %+v, want 3 (never reused)", rows)
	}
	sum, err := s.OutboxSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.PendingCount != 1 || sum.OldestPendingID == nil || *sum.OldestPendingID != 3 ||
		sum.NewestAssignedID == nil || *sum.NewestAssignedID != 3 {
		t.Fatalf("summary = %+v, want pending 1 oldest/newest 3", sum)
	}
}

func TestOutboxAckLifecycleAndWatermarkInputs(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		insertOutboxRow(t, s, int64(i), "sample", testSamplePayload, int64(i*1000))
	}
	rows, err := s.OutboxBatch(ctx, 2)
	if err != nil || len(rows) != 2 || rows[0].OutboxID != 1 || rows[1].OutboxID != 2 {
		t.Fatalf("OutboxBatch(2) = %+v (%v), want ids 1,2", rows, err)
	}
	// id 1 accepted, id 2 permanent rejection; a retryable id 3 is not passed.
	if err := s.ApplyOutboxResults(ctx, 5000, []OutboxResult{
		{OutboxID: 1, Terminal: true, Status: "accepted"},
		{OutboxID: 2, Terminal: true, Status: "rejected_permanent"},
	}); err != nil {
		t.Fatal(err)
	}
	sum, err := s.OutboxSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.PendingCount != 1 || sum.OldestPendingID == nil || *sum.OldestPendingID != 3 ||
		sum.NewestAssignedID == nil || *sum.NewestAssignedID != 3 {
		t.Fatalf("summary after acks = %+v, want pending 1 oldest 3 newest 3", sum)
	}
	rows, err = s.OutboxBatch(ctx, 10)
	if err != nil || len(rows) != 1 || rows[0].OutboxID != 3 {
		t.Fatalf("pending rows = %+v (%v), want only id 3", rows, err)
	}
	var ackedAt sql.NullInt64
	var status sql.NullString
	if err := s.DB().QueryRow(`SELECT acked_at, ack_status FROM sync_outbox WHERE outbox_id = 1`).Scan(&ackedAt, &status); err != nil {
		t.Fatal(err)
	}
	if !ackedAt.Valid || ackedAt.Int64 != 5000 || status.String != "accepted" {
		t.Fatalf("id 1 acked_at/status = %v/%v, want 5000/accepted", ackedAt, status)
	}
}

func TestDiscardStaleOutboxRecordsAndAcknowledgesGaps(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	const now = int64(1_800_000_000_000)
	for i := 1; i <= 10; i++ {
		insertOutboxRow(t, s, int64(i), "sample", testSamplePayload, now-10_000)
	}
	// Fresh row must survive.
	insertOutboxRow(t, s, 11, "sample", testSamplePayload, now-1_000)

	discarded, err := s.DiscardStaleOutbox(ctx, now, 5_000)
	if err != nil {
		t.Fatal(err)
	}
	if discarded != 10 {
		t.Fatalf("discarded = %d, want 10", discarded)
	}
	sum, err := s.OutboxSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.PendingCount != 1 || len(sum.Discarded) != 1 {
		t.Fatalf("summary = %+v, want 1 pending and 1 discarded range", sum)
	}
	g := sum.Discarded[0]
	if g.From != 1 || g.To != 10 || g.Reason != DiscardReasonRetention || g.DiscardedAt != now {
		t.Fatalf("gap = %+v, want [1,10] retention at now", g)
	}

	// Partial ack splits the range; the remainder stays visible.
	if err := s.AckDiscardedRanges(ctx, now, []OutboxGapAck{{From: 3, To: 5, Reason: DiscardReasonRetention}}); err != nil {
		t.Fatal(err)
	}
	sum, _ = s.OutboxSummary(ctx)
	if len(sum.Discarded) != 2 || sum.Discarded[0].From != 1 || sum.Discarded[0].To != 2 ||
		sum.Discarded[1].From != 6 || sum.Discarded[1].To != 10 {
		t.Fatalf("after partial ack: %+v, want [1,2] and [6,10]", sum.Discarded)
	}
	if err := s.AckDiscardedRanges(ctx, now, []OutboxGapAck{
		{From: 1, To: 2, Reason: DiscardReasonRetention},
		{From: 6, To: 10, Reason: DiscardReasonRetention},
	}); err != nil {
		t.Fatal(err)
	}
	sum, _ = s.OutboxSummary(ctx)
	if len(sum.Discarded) != 0 {
		t.Fatalf("after full ack: %+v, want no unacked gaps", sum.Discarded)
	}

	// The fresh row is still pending and gets a gap when discarded again; the
	// new gap merges nothing with the already-acked ranges.
	discarded, err = s.DiscardStaleOutbox(ctx, now+1000, 500)
	if err != nil || discarded != 1 {
		t.Fatalf("second discard = %d (%v), want 1", discarded, err)
	}
	sum, _ = s.OutboxSummary(ctx)
	if len(sum.Discarded) != 1 || sum.Discarded[0].From != 11 || sum.Discarded[0].To != 11 {
		t.Fatalf("second gap = %+v, want [11,11]", sum.Discarded)
	}
}

func TestCompactRecordsRetentionGap(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	old := now.AddDate(0, 0, -40).UnixMilli()
	recent := now.AddDate(0, 0, -1).UnixMilli()

	insertOutboxRow(t, s, 1, "sample", testSamplePayload, old) // unacked old -> gap
	insertOutboxRow(t, s, 2, "sample", testSamplePayload, old) // acked old -> deleted, no gap
	insertOutboxRow(t, s, 3, "sample", testSamplePayload, recent)
	if err := s.ApplyOutboxResults(ctx, old, []OutboxResult{{OutboxID: 2, Terminal: true, Status: "accepted"}}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200_000, DiskCapMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if st.TrimmedOutbox != 2 {
		t.Fatalf("TrimmedOutbox = %d, want 2 (one acked + one unacked old)", st.TrimmedOutbox)
	}
	sum, err := s.OutboxSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.PendingCount != 1 || sum.NewestAssignedID == nil || *sum.NewestAssignedID != 3 {
		t.Fatalf("summary after compact = %+v, want 1 pending (id 3) newest 3", sum)
	}
	if len(sum.Discarded) != 1 || sum.Discarded[0].From != 1 || sum.Discarded[0].To != 1 || sum.Discarded[0].Reason != DiscardReasonRetention {
		t.Fatalf("gaps after compact = %+v, want [1,1] retention", sum.Discarded)
	}
	// The acked old row was deleted without creating a gap for id 2.
	rows, _ := s.OutboxBatch(ctx, 10)
	if len(rows) != 1 || rows[0].OutboxID != 3 {
		t.Fatalf("remaining pending = %+v, want only id 3", rows)
	}
}

func TestLegacy18BufferMigratesToV19(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "buffer.db")
	s, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	// Replace the 1.9 outbox with the old 1.8 shape and seed rows.
	if _, err := s.DB().Exec(`DROP TABLE sync_outbox`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`CREATE TABLE sync_outbox (
		sync_seq INTEGER PRIMARY KEY,
		kind TEXT NOT NULL,
		payload TEXT NOT NULL,
		ready_at INTEGER NOT NULL,
		sent_at INTEGER
	)`); err != nil {
		t.Fatal(err)
	}
	legacyMixed := `{"agent_id":"opencode:proj:sess","ts":1767225540000,"estado":"OK","confidence":"measured","reason":"ok","attrs_truncated":true,"__truncated__":true}`
	if _, err := s.DB().Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at, sent_at) VALUES
		(5, 'sample', ?, 1000, NULL),
		(9, 'warning', ?, 2000, NULL),
		(12, 'sample', ?, 3000, 3500)`, testSamplePayload, legacyMixed, testSamplePayload); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE meta SET value = '1.8' WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`DELETE FROM meta WHERE key = 'instance_id'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen as writer: migration 1.8 -> 1.9 runs.
	s, err = Open(path, ModeWriter)
	if err != nil {
		t.Fatalf("Open writer after 1.8: %v", err)
	}
	ctx := context.Background()
	v, _ := s.GetMeta("schema_version")
	if v != SchemaVersion {
		t.Fatalf("schema_version after migration = %q, want SchemaVersion", v)
	}
	iid, err := s.InstanceID()
	if err != nil || !isInstanceID(iid) {
		t.Fatalf("instance_id after migration = %q (%v)", iid, err)
	}
	var count int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sync_outbox`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("rows after migration = %d (%v), want 3", count, err)
	}
	rows, err := s.OutboxBatch(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("pending after migration = %d, want 2 (sent_at NULL; acked row terminal)", len(rows))
	}
	if rows[0].OutboxID != 1 || rows[0].SyncSeq == nil || *rows[0].SyncSeq != 5 ||
		rows[1].OutboxID != 2 || rows[1].SyncSeq == nil || *rows[1].SyncSeq != 9 {
		t.Fatalf("migrated order/ids = %+v, want pending outbox_id 1,2 for sync_seq 5,9", rows)
	}
	var normalized string
	if err := s.DB().QueryRow(`SELECT payload FROM sync_outbox WHERE sync_seq = 9`).Scan(&normalized); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(normalized, `"__truncated__"`) || !strings.Contains(normalized, `"attrs_truncated":true`) {
		t.Fatalf("legacy mixed payload not normalized: %s", normalized)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(normalized), &parsed); err != nil {
		t.Fatalf("normalized payload is not valid JSON: %v", err)
	}
	if _, has := parsed["bytes"]; has {
		t.Fatalf("normalized payload must not carry bytes: %s", normalized)
	}
	// Legacy sent_at became a terminal ack.
	var ackedAt sql.NullInt64
	var status sql.NullString
	if err := s.DB().QueryRow(`SELECT acked_at, ack_status FROM sync_outbox WHERE sync_seq = 12`).Scan(&ackedAt, &status); err != nil {
		t.Fatal(err)
	}
	if !ackedAt.Valid || ackedAt.Int64 != 3500 || status.String != "accepted" {
		t.Fatalf("sent_at migration: acked_at=%v status=%v, want 3500/accepted", ackedAt, status)
	}
	// Next inserted row continues after the migrated ids.
	insertOutboxRow(t, s, 20, "sample", testSamplePayload, 4000)
	rows, err = s.OutboxBatch(ctx, 10)
	if err != nil || len(rows) != 3 || rows[2].OutboxID != 4 {
		t.Fatalf("next outbox_id after migration = %+v (%v), want pending id 4", rows, err)
	}
	// Running init/migration again is idempotent (already 1.9).
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path, ModeWriter)
	if err != nil {
		t.Fatalf("reopen 1.9: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
