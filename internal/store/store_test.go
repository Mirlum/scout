package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func openWriter(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "buffer.db"), ModeWriter)
	if err != nil {
		t.Fatalf("Open(writer): %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenChecksSchemaVersion(t *testing.T) {
	s := openWriter(t)
	v, err := s.GetMeta("schema_version")
	if err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Fatalf("schema_version = %q, want %q (§5)", v, SchemaVersion)
	}
}

// TestSchemaGolden pins the EXACT §5 DDL: if someone changes the DDL without
// changing the design, the golden fails. Regenerate: SCOUT_GOLDEN_UPDATE=1.
func TestSchemaGolden(t *testing.T) {
	s := openWriter(t)
	rows, err := s.DB().Query(`SELECT name, sql FROM sqlite_master WHERE name IN ('meta','agents','samples','samples_rollup','cursors','commands','sync_outbox','outbox_gaps','task_inbox','schema_observations','agent_locations','idx_agents_harness','idx_samples_agent_ts','idx_samples_estado','idx_outbox_pending','idx_outbox_sync_seq','idx_outbox_gaps_unacked','idx_task_inbox_runnable','idx_task_inbox_upload') ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var name, ddlText string
		if err := rows.Scan(&name, &ddlText); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "=== %s\n%s\n", name, normalizeSQL(ddlText))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	got := b.String()

	goldenPath := filepath.Join("testdata", "ddl.golden.sql")
	if os.Getenv("SCOUT_GOLDEN_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("DDL golden missing (regenerate it with SCOUT_GOLDEN_UPDATE=1): %v", err)
	}
	if string(want) != got {
		t.Fatalf("DDL differs from §5 (golden %s):\n--- want ---\n%s\n--- got ---\n%s", goldenPath, want, got)
	}
}

var ws = regexp.MustCompile(`\s+`)

func normalizeSQL(s string) string { return ws.ReplaceAllString(strings.TrimSpace(s), " ") }

func TestContractTablesPresent(t *testing.T) {
	s := openWriter(t)
	for _, table := range ContractTables {
		var name string
		err := s.DB().QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, table).Scan(&name)
		if err != nil {
			t.Fatalf("table %s absent (§5): %v", table, err)
		}
	}
}

func TestPRAGMAsBuffer(t *testing.T) {
	s := openWriter(t)
	var mode string
	if err := s.DB().QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("journal_mode = %s, want WAL (§5, D5)", mode)
	}
	var av int
	if err := s.DB().QueryRow(`PRAGMA auto_vacuum`).Scan(&av); err != nil {
		t.Fatal(err)
	}
	if av != 2 { // 2 = SQLITE_AUTOVACUUM_INCREMENTAL (§5)
		t.Fatalf("auto_vacuum = %d, want 2 (incremental, §5)", av)
	}
}

func TestConfidenceNotNull(t *testing.T) {
	s := openWriter(t)
	mustExec(t, s, `INSERT INTO agents (agent_id, harness, first_seen, last_seen) VALUES ('a', 'h', 1, 1)`)
	// samples.confidence is NOT NULL (§5): inserting without confidence must
	// fail.
	_, err := s.DB().Exec(`INSERT INTO samples (agent_id, ts, estado) VALUES ('a', 1, 'OK')`)
	if err == nil {
		t.Fatal("INSERT into samples without confidence accepted (§5: confidence NOT NULL)")
	}
	// estado is NOT NULL too.
	_, err = s.DB().Exec(`INSERT INTO samples (agent_id, ts, confidence) VALUES ('a', 1, 'measured')`)
	if err == nil {
		t.Fatal("INSERT into samples without estado accepted (§5: estado NOT NULL)")
	}
}

func TestFKAgents(t *testing.T) {
	s := openWriter(t)
	// foreign_keys(ON): a sample without an existing agent must be rejected.
	_, err := s.DB().Exec(`INSERT INTO samples (agent_id, ts, estado, confidence) VALUES ('fantasma', 1, 'OK', 'measured')`)
	if err == nil {
		t.Fatal("sample with a ghost agent_id accepted (foreign_keys must be ON)")
	}
}

func TestOpenReadOnly(t *testing.T) {
	// The writer creates the buffer with data, then a mode=ro reader.
	writerPath := filepath.Join(t.TempDir(), "buffer.db")
	w, err := Open(writerPath, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	mustExec(t, w, `INSERT INTO agents (agent_id, harness, first_seen, last_seen) VALUES ('a', 'h', 1, 1)`)

	r, err := Open(writerPath, ModeReadOnly)
	if err != nil {
		t.Fatalf("Open(readonly): %v", err)
	}
	defer r.Close()
	var n int
	if err := r.DB().QueryRow(`SELECT count(*) FROM agents`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("read-only read: %d rows, want 1", n)
	}

	// Writing through read-only → ErrReadOnly (through WithTx) or a driver
	// error.
	if err := r.SetMeta("x", "y"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("SetMeta in read-only mode: err = %v, want ErrReadOnly", err)
	}
	_, err = r.DB().Exec(`INSERT INTO agents (agent_id, harness, first_seen, last_seen) VALUES ('b', 'h', 1, 1)`)
	if err == nil {
		t.Fatal("INSERT through a read-only connection accepted (D5)")
	}

	// Nonexistent path in read-only mode: a clear error in Open, not silence.
	if _, err := Open(filepath.Join(t.TempDir(), "missing.db"), ModeReadOnly); err == nil {
		t.Fatal("read-only Open on a nonexistent database did not fail")
	}
}

func TestSchemaVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "buffer.db")
	w, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.DB().Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate a buffer from another version by changing meta directly.
	{
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`UPDATE meta SET value = '9.9' WHERE key = 'schema_version'`); err != nil {
			t.Fatal(err)
		}
	}
	// The writer must fail with a clear error that cites both versions (§5).
	_, err = Open(path, ModeWriter)
	if err == nil {
		t.Fatal("writer Open accepted a buffer from another version")
	}
	for _, frag := range []string{"9.9", SchemaVersion} {
		if !strings.Contains(err.Error(), frag) {
			t.Fatalf("mismatch error lacks %q: %v", frag, err)
		}
	}
	// The reader must also fail (honest CLI, D5).
	_, err = Open(path, ModeReadOnly)
	if err == nil || !strings.Contains(fmt.Sprint(err), "9.9") {
		t.Fatalf("read-only Open accepted a buffer from another version, or the error lacks details: %v", err)
	}
}

func TestOrphanBufferWithoutVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "buffer.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE samples (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	// Contract tables present but no schema_version: a buffer from an
	// unrecognized version → clear error, not a false initialization (§5).
	_, err = Open(path, ModeWriter)
	if err == nil || !strings.Contains(err.Error(), "unrecognized") {
		t.Fatalf("Open accepted an orphan buffer without schema_version: %v", err)
	}
}

func TestWithTx(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()

	// Atomic commit.
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('k1', 'v1')`); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s.GetMeta("k1"); err != nil || v != "v1" {
		t.Fatalf("GetMeta k1 = %q, %v", v, err)
	}

	// Error → complete rollback.
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('k2', 'v2')`); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err == nil {
		t.Fatal("WithTx did not fail when fn returned an error")
	}
	if _, err := s.GetMeta("k2"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rollback was not applied: k2 = %q, err %v", "possible", err)
	}

	// Meta upsert by key (§5: key TEXT PRIMARY KEY).
	if err := s.SetMeta("k1", "v1-edited"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.GetMeta("k1"); err != nil || v != "v1-edited" {
		t.Fatalf("SetMeta upsert is broken: k1 = %q, %v", v, err)
	}
}

func TestSetMetaFailsReadOnly(t *testing.T) {
	w := openWriter(t)
	path := w.Path()
	r, err := Open(path, ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.SetMeta("k", "v"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("SetMeta read-only: %v, want ErrReadOnly", err)
	}
}

func mustExec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().Exec(q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}
