package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// migrateOutboxV19 upgrades a pre-1.9 sync_outbox (sync_seq primary key,
// sent_at) to the 1.9 layout BEFORE the new DDL runs (the DDL creates indexes
// on columns that old tables lack). It is idempotent: a table that already has
// outbox_id is left untouched.
//
// Existing rows get dense outbox_id values in ascending sync_seq order (they
// were never sent, so there are no real holes to preserve). sync_seq is kept
// as a plain reference column. A legacy sent_at becomes acked_at/accepted.
// Legacy truncated payloads that carried both attrs_truncated and
// __truncated__ (the old step-2 shape) are normalized to the canonical
// attrs_truncated form accepted by the wire contract.
func migrateOutboxV19(db *sql.DB) error {
	var name string
	if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'sync_outbox'`).Scan(&name); err != nil {
		if err == sql.ErrNoRows {
			return nil // very old/minimal buffer: the DDL will create the new table
		}
		return fmt.Errorf("store: checking sync_outbox existence: %w", err)
	}
	has, err := tableHasColumn(db, "sync_outbox", "outbox_id")
	if err != nil {
		return err
	}
	if has {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("store: beginning outbox migration: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if _, err := tx.Exec(`
CREATE TABLE sync_outbox_v19 (
  outbox_id  INTEGER PRIMARY KEY AUTOINCREMENT,
  sync_seq   INTEGER,
  kind       TEXT NOT NULL,
  payload    TEXT NOT NULL,
  ready_at   INTEGER NOT NULL,
  acked_at   INTEGER,
  ack_status TEXT
)`); err != nil {
		return fmt.Errorf("store: creating sync_outbox_v19: %w", err)
	}
	if _, err := tx.Exec(`
INSERT INTO sync_outbox_v19 (outbox_id, sync_seq, kind, payload, ready_at, acked_at, ack_status)
SELECT row_number() OVER (ORDER BY sync_seq), sync_seq, kind, payload, ready_at, sent_at,
       CASE WHEN sent_at IS NOT NULL THEN 'accepted' ELSE NULL END
FROM sync_outbox`); err != nil {
		return fmt.Errorf("store: copying sync_outbox rows: %w", err)
	}
	if err := normalizeLegacyTruncatedRows(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE sync_outbox`); err != nil {
		return fmt.Errorf("store: dropping old sync_outbox: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE sync_outbox_v19 RENAME TO sync_outbox`); err != nil {
		return fmt.Errorf("store: renaming sync_outbox_v19: %w", err)
	}
	// Seed sqlite_sequence so the next outbox_id continues after the migrated
	// maximum (AUTOINCREMENT otherwise initialises from max(), which equals the
	// same value here, but an explicit seed keeps the counter independent of
	// future row deletions).
	var maxID int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(outbox_id), 0) FROM sync_outbox`).Scan(&maxID); err != nil {
		return fmt.Errorf("store: reading max outbox_id: %w", err)
	}
	if maxID > 0 {
		res, err := tx.Exec(`UPDATE sqlite_sequence SET seq = ? WHERE name = 'sync_outbox'`, maxID)
		if err != nil {
			return fmt.Errorf("store: seeding sqlite_sequence: %w", err)
		}
		if n := affectedRows(res); n == 0 {
			if _, err := tx.Exec(`INSERT INTO sqlite_sequence (name, seq) VALUES ('sync_outbox', ?)`, maxID); err != nil {
				return fmt.Errorf("store: inserting sqlite_sequence: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: committing outbox migration: %w", err)
	}
	committed = true
	return nil
}

func tableHasColumn(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, fmt.Errorf("store: PRAGMA table_info(%s): %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// normalizeLegacyTruncatedRows rewrites old step-2 payloads that carried both
// attrs_truncated:true and __truncated__:true (no bytes) to the canonical
// attrs_truncated-only shape. Only rows matching both markers are read.
func normalizeLegacyTruncatedRows(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT outbox_id, payload FROM sync_outbox_v19
		WHERE payload LIKE '%"attrs_truncated"%' AND payload LIKE '%"__truncated__"%'`)
	if err != nil {
		return fmt.Errorf("store: scanning legacy truncated rows: %w", err)
	}
	type fix struct {
		id      int64
		payload string
	}
	var fixes []fix
	for rows.Next() {
		var id int64
		var payload string
		if err := rows.Scan(&id, &payload); err != nil {
			rows.Close()
			return err
		}
		if np := NormalizeLegacyOutboxPayload(payload); np != payload {
			fixes = append(fixes, fix{id: id, payload: np})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, f := range fixes {
		if _, err := tx.Exec(`UPDATE sync_outbox_v19 SET payload = ? WHERE outbox_id = ?`, f.payload, f.id); err != nil {
			return fmt.Errorf("store: normalizing legacy outbox payload %d: %w", f.id, err)
		}
	}
	return nil
}

// NormalizeLegacyOutboxPayload converts the old step-2 truncation shape
// (attrs_truncated:true together with __truncated__:true, without bytes) into
// the canonical attrs_truncated-only shape accepted by the wire contract.
// Payloads in any other shape are returned unchanged.
func NormalizeLegacyOutboxPayload(payload string) string {
	if !strings.Contains(payload, `"attrs_truncated"`) || !strings.Contains(payload, `"__truncated__"`) {
		return payload
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		return payload
	}
	at, ok := m["attrs_truncated"]
	if !ok || strings.TrimSpace(string(at)) != "true" {
		return payload
	}
	// The canonical truncated-via-attrs shape carries neither __truncated__
	// nor bytes, and no attrs object.
	if _, hasAttrs := m["attrs"]; hasAttrs {
		return payload
	}
	delete(m, "__truncated__")
	delete(m, "bytes")
	b, err := json.Marshal(m)
	if err != nil {
		return payload
	}
	return string(b)
}

// ensureInstanceID creates meta.instance_id once per buffer. It is called on
// fresh buffers and after migrations; an existing valid value is never
// rewritten.
func ensureInstanceID(db *sql.DB) error {
	var v string
	err := db.QueryRow(`SELECT value FROM meta WHERE key = 'instance_id'`).Scan(&v)
	if err == nil && isInstanceID(v) {
		return nil
	}
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("store: reading meta.instance_id: %w", err)
	}
	id, err := newInstanceID()
	if err != nil {
		return err
	}
	if _, err := db.Exec(`INSERT INTO meta (key, value) VALUES ('instance_id', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, id); err != nil {
		return fmt.Errorf("store: writing meta.instance_id: %w", err)
	}
	return nil
}

func newInstanceID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("store: generating instance_id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func isInstanceID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// InstanceID returns the stable per-buffer instance_id stored in meta.
func (s *Store) InstanceID() (string, error) {
	v, err := s.GetMeta("instance_id")
	if err != nil {
		return "", fmt.Errorf("store: reading meta.instance_id: %w", err)
	}
	if !isInstanceID(v) {
		return "", fmt.Errorf("store: meta.instance_id is invalid")
	}
	return v, nil
}
