// Definition-discovery persistence (v1.18 — spec «descubrimiento de
// definiciones» adopted, Camino 1/paso 2d): the daemon PERSISTS the discovered
// occurrences so the CLI readers (`status --live`, `definitions`) read them from
// the buffer instead of scanning the filesystem every cycle (§9.4 budget).
//
//   - LOCAL-ONLY: path, source_path and project are cleartext (like
//     agent_locations.working_directory) — they NEVER travel (samples, attrs,
//     sync_outbox, default export); the §9.2 canary sanctions them in this table
//     and sweeps it for SECRETS.
//   - The fingerprint is the local HMAC (hash.key): NEVER the content, and NOT
//     comparable across machines (privacy/P7). It is what enables change/move
//     detection across cycles (a later refinement on this persisted history).
//   - The STATE (waiting/in use) is DERIVED at read time, never stored (spec
//     §2.1): the reader links the persisted occurrences against the buffer's
//     sessions. Only the raw occurrences + links are persisted here.
package store

import (
	"context"
	"database/sql"
	"fmt"
)

// DefinitionOccurrenceRow is ONE discovered occurrence to persist / as read.
type DefinitionOccurrenceRow struct {
	Kind        string
	Name        string
	Path        string // LOCAL-ONLY cleartext path
	Harness     string
	Scope       string
	Project     string // LOCAL-ONLY display label (the status sections group by it)
	SourcePath  string // LOCAL-ONLY: the source root it was found under
	Fingerprint string // local HMAC (hash.key)
	SizeBytes   int64
	MtimeMS     int64
	Certainty   string // alta | media | candidato
	ReadStatus  string // ok | unreadable | candidate | too_large
	FirstSeen   int64
	LastSeen    int64
	AbsentSince int64 // 0 = present; >0 = epoch ms when it vanished (retention)
}

// PersistDefinitionOccurrences upserts the discovered occurrences in ONE
// transaction (the daemon calls it on the reconcile with the COMPLETE scan).
// Full-refresh semantics: the occurrences present before this scan but absent
// from it are marked absent_since=now (deleted/moved); the ones in this scan are
// upserted with absent_since=NULL (present). The caller must pass the COMPLETE
// set (all sources) so a transient per-source failure does not mark a whole
// project absent — the daemon persists only on a complete scan.
func (s *Store) PersistDefinitionOccurrences(ctx context.Context, occs []DefinitionOccurrenceRow, now int64) error {
	if s.mode != ModeWriter {
		return ErrReadOnly
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		// Full refresh: everything present becomes absent; the upsert below
		// clears absent_since for the ones still discovered.
		if _, err := tx.Exec(`UPDATE definition_occurrences SET absent_since = ? WHERE absent_since IS NULL`, now); err != nil {
			return fmt.Errorf("store: marking definition occurrences absent: %w", err)
		}
		for _, o := range occs {
			// The logical identity (definitions): first_seen kept on conflict.
			if _, err := tx.Exec(`INSERT INTO definitions (kind, name, first_seen, last_seen)
				VALUES (?, ?, ?, ?)
				ON CONFLICT(kind, name) DO UPDATE SET last_seen = excluded.last_seen`,
				o.Kind, o.Name, o.FirstSeen, o.LastSeen); err != nil {
				return fmt.Errorf("store: upserting definition %s/%s: %w", o.Kind, o.Name, err)
			}
			// The occurrence (physical copy): upsert by (kind, name, path).
			if _, err := tx.Exec(`INSERT INTO definition_occurrences
				(kind, name, path, harness, scope, project, source_path, fingerprint, size_bytes, mtime_ms, certainty, read_status, first_seen, last_seen, absent_since)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
				ON CONFLICT(kind, name, path) DO UPDATE SET
					harness = excluded.harness, scope = excluded.scope, project = excluded.project,
					source_path = excluded.source_path, fingerprint = excluded.fingerprint,
					size_bytes = excluded.size_bytes, mtime_ms = excluded.mtime_ms,
					certainty = excluded.certainty, read_status = excluded.read_status,
					last_seen = excluded.last_seen, absent_since = NULL`,
				o.Kind, o.Name, o.Path, o.Harness, o.Scope, o.Project, o.SourcePath,
				o.Fingerprint, o.SizeBytes, o.MtimeMS, o.Certainty, o.ReadStatus, o.FirstSeen, o.LastSeen); err != nil {
				return fmt.Errorf("store: upserting definition occurrence: %w", err)
			}
		}
		return nil
	})
}

// DefinitionMove is a detected MOVE (spec §6.1: "si una ocurrencia cambia de
// ruta pero conserva la huella, se registra como movimiento, no como borrado y
// alta"): the SAME definition (kind, name, fingerprint) appeared at a NEW path
// after the OLD one disappeared. Paths are LOCAL-ONLY (they never travel).
type DefinitionMove struct {
	Kind     string
	Name     string
	FromPath string // LOCAL-ONLY: where it was
	ToPath   string // LOCAL-ONLY: where it is now
}

// LoadDefinitionMoves derives the moves from the PERSISTED history — no new
// scan, no schema: the full-refresh of PersistDefinitionOccurrences MARKS the
// disappeared occurrences (absent_since) instead of deleting them, so the old
// path keeps its fingerprint. A move is an ABSENT occurrence whose fingerprint
// matches a PRESENT one at a DIFFERENT path (the self-join below). Retention
// prunes the absent rows after a configurable period, so moves are detected
// within that window (spec §7).
func (s *Store) LoadDefinitionMoves(ctx context.Context) ([]DefinitionMove, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='definition_occurrences'`).Scan(&n); err != nil {
		return nil, fmt.Errorf("store: inspecting sqlite_master: %w", err)
	}
	if n == 0 {
		return nil, nil // pre-1.6 buffer: no definition discovery (honest)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT b.kind, b.name, a.path, b.path
		FROM definition_occurrences a
		JOIN definition_occurrences b
		  ON a.kind = b.kind AND a.name = b.name AND a.fingerprint = b.fingerprint
		WHERE a.absent_since IS NOT NULL      -- the OLD path: gone
		  AND b.absent_since IS NULL          -- the NEW path: present
		  AND a.path <> b.path                -- a real move, not the same place
		  -- TIME GUARD (no false positives): the NEW path must have appeared
		  -- WHEN the OLD one disappeared (b.first_seen >= a.absent_since).
		  -- Without it, two projects holding the SAME content (same fingerprint)
		  -- where one is deleted would look like a cross-project "move". A real
		  -- move marks the old absent and inserts the new in the SAME scan.
		  AND b.first_seen >= a.absent_since
		ORDER BY b.kind, b.name, b.path`)
	if err != nil {
		return nil, fmt.Errorf("store: loading definition moves: %w", err)
	}
	defer rows.Close()
	var out []DefinitionMove
	for rows.Next() {
		var m DefinitionMove
		if err := rows.Scan(&m.Kind, &m.Name, &m.FromPath, &m.ToPath); err != nil {
			return nil, fmt.Errorf("store: scanning definition move: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LoadDefinitionOccurrences reads the PRESENT occurrences (absent_since IS NULL
// — the ones still on disk). It tolerates pre-1.6 buffers (the table may not
// exist): an empty slice, never an error (like LoadAgentLocations).
func (s *Store) LoadDefinitionOccurrences(ctx context.Context) ([]DefinitionOccurrenceRow, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='definition_occurrences'`).Scan(&n); err != nil {
		return nil, fmt.Errorf("store: inspecting sqlite_master: %w", err)
	}
	if n == 0 {
		return nil, nil // unmigrated buffer: no definition discovery yet (honest)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT kind, name, COALESCE(path,''), harness, scope, COALESCE(project,''), COALESCE(source_path,''),
		       COALESCE(fingerprint,''), size_bytes, mtime_ms, certainty, read_status, first_seen, last_seen,
		       COALESCE(absent_since, 0)
		FROM definition_occurrences WHERE absent_since IS NULL
		ORDER BY kind, harness, project, name`)
	if err != nil {
		return nil, fmt.Errorf("store: loading definition occurrences: %w", err)
	}
	defer rows.Close()
	var out []DefinitionOccurrenceRow
	for rows.Next() {
		var r DefinitionOccurrenceRow
		if err := rows.Scan(&r.Kind, &r.Name, &r.Path, &r.Harness, &r.Scope, &r.Project, &r.SourcePath,
			&r.Fingerprint, &r.SizeBytes, &r.MtimeMS, &r.Certainty, &r.ReadStatus, &r.FirstSeen, &r.LastSeen, &r.AbsentSince); err != nil {
			return nil, fmt.Errorf("store: scanning definition occurrence: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
