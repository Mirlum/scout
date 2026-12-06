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

func TestOpenVerificaSchemaVersion(t *testing.T) {
	s := openWriter(t)
	v, err := s.GetMeta("schema_version")
	if err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Fatalf("schema_version = %q, want %q (§5)", v, SchemaVersion)
	}
}

// TestSchemaGolden fija el DDL EXACTO de §5: si alguien toca el DDL sin tocar
// el diseño, el golden salta. Regenerar: AGENTWATCH_GOLDEN_UPDATE=1.
func TestSchemaGolden(t *testing.T) {
	s := openWriter(t)
	rows, err := s.DB().Query(`SELECT name, sql FROM sqlite_master WHERE name IN ('meta','agents','samples','samples_rollup','cursors','commands','sync_outbox','schema_observations','agent_locations','idx_agents_harness','idx_samples_agent_ts','idx_samples_estado') ORDER BY name`)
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
	if os.Getenv("AGENTWATCH_GOLDEN_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("golden del DDL ausente (regenéralo con AGENTWATCH_GOLDEN_UPDATE=1): %v", err)
	}
	if string(want) != got {
		t.Fatalf("DDL desviado del §5 (golden %s):\n--- want ---\n%s\n--- got ---\n%s", goldenPath, want, got)
	}
}

var ws = regexp.MustCompile(`\s+`)

func normalizeSQL(s string) string { return ws.ReplaceAllString(strings.TrimSpace(s), " ") }

func TestTablasDeContratoPresentes(t *testing.T) {
	s := openWriter(t)
	for _, table := range ContractTables {
		var name string
		err := s.DB().QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, table).Scan(&name)
		if err != nil {
			t.Fatalf("tabla %s ausente (§5): %v", table, err)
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
	// samples.confidence es NOT NULL (§5): insertar sin confidence debe fallar.
	_, err := s.DB().Exec(`INSERT INTO samples (agent_id, ts, estado) VALUES ('a', 1, 'OK')`)
	if err == nil {
		t.Fatal("INSERT en samples sin confidence aceptado (§5: confidence NOT NULL)")
	}
	// estado NOT NULL también.
	_, err = s.DB().Exec(`INSERT INTO samples (agent_id, ts, confidence) VALUES ('a', 1, 'measured')`)
	if err == nil {
		t.Fatal("INSERT en samples sin estado aceptado (§5: estado NOT NULL)")
	}
}

func TestFKAgents(t *testing.T) {
	s := openWriter(t)
	// foreign_keys(ON): una sample sin agent existente debe rechazarse.
	_, err := s.DB().Exec(`INSERT INTO samples (agent_id, ts, estado, confidence) VALUES ('fantasma', 1, 'OK', 'measured')`)
	if err == nil {
		t.Fatal("sample con agent_id fantasma aceptada (foreign_keys debe estar ON)")
	}
}

func TestOpenReadOnly(t *testing.T) {
	// Escritor crea el buffer con datos, luego un lector mode=ro.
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
		t.Fatalf("lectura readonly: %d filas, want 1", n)
	}

	// Escribir por readonly → ErrReadOnly (vía WithTx) o error del driver.
	if err := r.SetMeta("x", "y"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("SetMeta en readonly: err = %v, want ErrReadOnly", err)
	}
	_, err = r.DB().Exec(`INSERT INTO agents (agent_id, harness, first_seen, last_seen) VALUES ('b', 'h', 1, 1)`)
	if err == nil {
		t.Fatal("INSERT en conexión ro aceptado (D5)")
	}

	// Ruta inexistente en modo ro: error claro en Open, no silencio.
	if _, err := Open(filepath.Join(t.TempDir(), "nada.db"), ModeReadOnly); err == nil {
		t.Fatal("Open readonly sobre BD inexistente no falló")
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
	// Simular un buffer de otra versión tocando meta directamente.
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
	// El escritor debe fallar con error claro que cite ambas versiones (§5).
	_, err = Open(path, ModeWriter)
	if err == nil {
		t.Fatal("Open writer aceptó un buffer de otra versión")
	}
	for _, frag := range []string{"9.9", SchemaVersion} {
		if !strings.Contains(err.Error(), frag) {
			t.Fatalf("error de desajuste sin %q: %v", frag, err)
		}
	}
	// El lector también debe fallar (CLI honesta, D5).
	_, err = Open(path, ModeReadOnly)
	if err == nil || !strings.Contains(fmt.Sprint(err), "9.9") {
		t.Fatalf("Open ro aceptó buffer de otra versión o error sin detalle: %v", err)
	}
}

func TestBufferHuerfanoSinVersion(t *testing.T) {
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
	// Tablas de contrato presentes pero sin schema_version: buffer de una
	// versión no reconocida → error claro, no init en falso (§5).
	_, err = Open(path, ModeWriter)
	if err == nil || !strings.Contains(err.Error(), "no reconocida") {
		t.Fatalf("Open aceptó buffer huérfano sin schema_version: %v", err)
	}
}

func TestWithTx(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()

	// Commit atómico.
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

	// Error → rollback completo.
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('k2', 'v2')`); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err == nil {
		t.Fatal("WithTx con error de fn no falló")
	}
	if _, err := s.GetMeta("k2"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rollback no aplicado: k2 = %q, err %v", "posible", err)
	}

	// Upsert de meta por clave (§5: key TEXT PRIMARY KEY).
	if err := s.SetMeta("k1", "v1-editada"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.GetMeta("k1"); err != nil || v != "v1-editada" {
		t.Fatalf("SetMeta upsert roto: k1 = %q, %v", v, err)
	}
}

func TestSetMetaEnReadOnlyFalla(t *testing.T) {
	w := openWriter(t)
	path := w.Path()
	r, err := Open(path, ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.SetMeta("k", "v"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("SetMeta readonly: %v, want ErrReadOnly", err)
	}
}

func mustExec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().Exec(q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}
