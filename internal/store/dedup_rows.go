// dedup_sources / dedup_state (§5, schema v1.5 — Task re-scoped 5): the
// BY-ROW store for the H1 dedup state in the SQLite buffer, replacing the
// parser_state.json JSON document.
//
//   - WHY (source, id) and not source: H1 dedup is by message.id WITHIN a
//     source ("last value wins" is by id); the FIFO cap consolidation
//     (internal/aggregate) evicts by id — one row per id permits incremental
//     upserts/deletes without touching the rest of the source and keeps FIFO
//     order as a column (ord). A source's scalar properties (first/last_seen,
//     model, version, session_id, tool_calls, spawned, next_ord) live in ONE
//     dedup_sources row: one source row + N id rows, without nested JSON
//     (only `spawned`, a small array of allowlisted native ids).
//   - LOCAL-ONLY (like agent_locations): outside the sync contract — never
//     in samples/attrs/sync_outbox/cursors/export. The §9.2 canary sweeps
//     these tables for SECRETS (message.id and counters are allowlisted data;
//     there is never content or paths here: the state's CWD is NOT persisted,
//     §6.2).
//   - INCREMENTAL writing (one batch per source = the pass's diff against
//     the previous state): upserts of new/changed ids + deletes of evicted
//     ids — the full tree is NEVER materialized (inherits the guarantee of
//     the streaming Save it replaces).
//   - Per-source loading on demand (internal/aggregate): O(active state),
//     not O(history).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// DedupSourceRow is a dedup_sources row: scalar metadata for ONE dedup-state
// source.
type DedupSourceRow struct {
	Source        string
	FirstSeenMS   int64
	LastSeenMS    int64
	LastTimestamp string
	Model         string
	Version       string
	SessionID     string
	SpawnedAgents []string // JSON in the spawned column (native ids, H2)
	ToolCalls     int64
	NextOrd       int64 // per-source FIFO sequence (ord of the next entry)
	UpdatedAt     int64 // epoch ms of the latest touch (retention pruning)
}

// DedupUsageRow is a dedup_state row: the deduplicated usage for ONE
// message.id (H1) within a source.
type DedupUsageRow struct {
	Source        string
	ID            string // message.id (H1) or '__consolidated__'
	InputTokens   int64
	OutputTokens  int64
	CacheRead     int64
	CacheCreation int64
	Ord           int64 // FIFO order within the source
}

// DedupSourceStat summarizes one source for the GLOBAL cap
// (internal/aggregate): usage row count + activity.
type DedupSourceStat struct {
	Source     string
	Rows       int64
	LastSeenMS int64
}

const consolidatedKeySQL = "'__consolidated__'"

// LoadDedupSource loads ONE source's persisted state (metadata + usage rows
// ordered by ord ASC = FIFO front first). ok=false if the source does not
// exist (first pass).
func (s *Store) LoadDedupSource(source string) (DedupSourceRow, []DedupUsageRow, bool, error) {
	var meta DedupSourceRow
	var spawned sql.NullString
	err := s.db.QueryRow(`SELECT fuente, first_seen_ms, last_seen_ms,
			COALESCE(last_timestamp, ''), COALESCE(model, ''), COALESCE(version, ''),
			COALESCE(session_id, ''), COALESCE(spawned, ''), tool_calls, next_ord, updated_at
		FROM dedup_sources WHERE fuente = ?`, source).
		Scan(&meta.Source, &meta.FirstSeenMS, &meta.LastSeenMS, &meta.LastTimestamp,
			&meta.Model, &meta.Version, &meta.SessionID, &spawned, &meta.ToolCalls,
			&meta.NextOrd, &meta.UpdatedAt)
	if err == sql.ErrNoRows {
		return DedupSourceRow{}, nil, false, nil
	}
	if err != nil {
		return DedupSourceRow{}, nil, false, fmt.Errorf("store: dedup metadata for the source: %w", err)
	}
	if spawned.Valid && spawned.String != "" {
		if err := json.Unmarshal([]byte(spawned.String), &meta.SpawnedAgents); err != nil {
			return DedupSourceRow{}, nil, false, fmt.Errorf("store: dedup spawned agents (source): %w", err)
		}
	}
	rows, err := s.db.Query(`SELECT id, input_tokens, output_tokens,
			cache_read_tokens, cache_creation_tokens, ord
		FROM dedup_state WHERE fuente = ? ORDER BY ord ASC`, source)
	if err != nil {
		return DedupSourceRow{}, nil, false, fmt.Errorf("store: dedup rows for the source: %w", err)
	}
	defer rows.Close()
	var out []DedupUsageRow
	for rows.Next() {
		var r DedupUsageRow
		if err := rows.Scan(&r.ID, &r.InputTokens, &r.OutputTokens, &r.CacheRead, &r.CacheCreation, &r.Ord); err != nil {
			return DedupSourceRow{}, nil, false, fmt.Errorf("store: scanning dedup_state: %w", err)
		}
		r.Source = source
		out = append(out, r)
	}
	return meta, out, true, rows.Err()
}

// DedupLot is the write batch for ONE source: metadata + deletes of evicted
// ids + upserts of new/changed ids (a pass's incremental diff; produced by
// internal/aggregate).
type DedupLot struct {
	Meta    DedupSourceRow
	Upserts []DedupUsageRow
	Deletes []string
}

// WriteDedupSources writes source batches in ONE transaction (one pipeline
// cycle batch — internal/aggregate): deletes first, upserts after (an id may
// be in both — the upsert wins because it is the final state), and the
// metadata row last. A source is NEVER rewritten in full: the batch is the
// pass's diff.
func (s *Store) WriteDedupSources(lots []DedupLot) error {
	if len(lots) == 0 {
		return nil
	}
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		for _, lot := range lots {
			if lot.Meta.Source == "" {
				return fmt.Errorf("store: dedup batch without a source")
			}
			f := lot.Meta.Source
			for _, id := range lot.Deletes {
				if _, err := tx.Exec(`DELETE FROM dedup_state WHERE fuente = ? AND id = ?`, f, id); err != nil {
					return fmt.Errorf("store: deleting dedup_state %s: %w", id, err)
				}
			}
			if len(lot.Upserts) > 0 {
				stmt, err := tx.Prepare(`INSERT INTO dedup_state
					(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
					VALUES (?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(fuente, id) DO UPDATE SET
						input_tokens = excluded.input_tokens,
						output_tokens = excluded.output_tokens,
						cache_read_tokens = excluded.cache_read_tokens,
						cache_creation_tokens = excluded.cache_creation_tokens,
						ord = excluded.ord`)
				if err != nil {
					return fmt.Errorf("store: preparing dedup_state upsert: %w", err)
				}
				for _, r := range lot.Upserts {
					if r.Source != f {
						stmt.Close()
						return fmt.Errorf("store: dedup_state row has a source different from the batch's source")
					}
					if _, err := stmt.Exec(f, r.ID, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheCreation, r.Ord); err != nil {
						stmt.Close()
						return fmt.Errorf("store: upserting dedup_state %s: %w", r.ID, err)
					}
				}
				stmt.Close()
			}
			spawned := ""
			if len(lot.Meta.SpawnedAgents) > 0 {
				b, err := json.Marshal(lot.Meta.SpawnedAgents)
				if err != nil {
					return fmt.Errorf("store: dedup spawned agents are not serializable: %w", err)
				}
				spawned = string(b)
			}
			if _, err := tx.Exec(`INSERT INTO dedup_sources
				(fuente, first_seen_ms, last_seen_ms, last_timestamp, model, version,
				 session_id, spawned, tool_calls, next_ord, updated_at)
				VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?)
				ON CONFLICT(fuente) DO UPDATE SET
					first_seen_ms = excluded.first_seen_ms,
					last_seen_ms = excluded.last_seen_ms,
					last_timestamp = excluded.last_timestamp,
					model = excluded.model,
					version = excluded.version,
					session_id = excluded.session_id,
					spawned = excluded.spawned,
					tool_calls = excluded.tool_calls,
					next_ord = excluded.next_ord,
					updated_at = excluded.updated_at`,
				f, lot.Meta.FirstSeenMS, lot.Meta.LastSeenMS, lot.Meta.LastTimestamp,
				lot.Meta.Model, lot.Meta.Version, lot.Meta.SessionID, spawned,
				lot.Meta.ToolCalls, lot.Meta.NextOrd, lot.Meta.UpdatedAt); err != nil {
				return fmt.Errorf("store: upserting dedup_sources: %w", err)
			}
		}
		return nil
	})
}

// DeleteDedupSource deletes the COMPLETE source from the store (Forget:
// reset cursor, removed source — its cumulative value already lives in the
// samples).
func (s *Store) DeleteDedupSource(source string) error {
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM dedup_state WHERE fuente = ?`, source); err != nil {
			return fmt.Errorf("store: deleting the source's dedup_state rows: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM dedup_sources WHERE fuente = ?`, source); err != nil {
			return fmt.Errorf("store: deleting dedup_sources: %w", err)
		}
		return nil
	})
}

// ImportDedupSources imports N complete sources in ONE transaction (legacy
// parser_state.json migration — atomic: the migration does not lose state
// entries halfway).
func (s *Store) ImportDedupSources(lots []DedupLot) error {
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		stmtMeta, err := tx.Prepare(`INSERT INTO dedup_sources
			(fuente, first_seen_ms, last_seen_ms, last_timestamp, model, version,
			 session_id, spawned, tool_calls, next_ord, updated_at)
			VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("store: preparing dedup_sources import: %w", err)
		}
		defer stmtMeta.Close()
		stmtRow, err := tx.Prepare(`INSERT INTO dedup_state
			(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
			VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("store: preparing dedup_state import: %w", err)
		}
		defer stmtRow.Close()
		for _, lot := range lots {
			meta := lot.Meta
			spawned := ""
			if len(meta.SpawnedAgents) > 0 {
				b, err := json.Marshal(meta.SpawnedAgents)
				if err != nil {
					return fmt.Errorf("store: dedup spawned agents are not serializable: %w", err)
				}
				spawned = string(b)
			}
			if _, err := stmtMeta.Exec(meta.Source, meta.FirstSeenMS, meta.LastSeenMS,
				meta.LastTimestamp, meta.Model, meta.Version, meta.SessionID, spawned,
				meta.ToolCalls, meta.NextOrd, meta.UpdatedAt); err != nil {
				return fmt.Errorf("store: importing dedup_sources: %w", err)
			}
			for _, r := range lot.Upserts {
				if _, err := stmtRow.Exec(r.Source, r.ID, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheCreation, r.Ord); err != nil {
					return fmt.Errorf("store: importing dedup_state %s: %w", r.ID, err)
				}
			}
		}
		return nil
	})
}

// CountDedupRows returns the total number of usage rows in the store (all
// sources; GLOBAL cap invariant — internal/aggregate).
func (s *Store) CountDedupRows(ctx context.Context) (int64, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM dedup_state`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: counting dedup_state rows: %w", err)
	}
	return n, nil
}

// CountDedupSources returns the number of sources in the store (diagnostics).
func (s *Store) CountDedupSources(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM dedup_sources`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: counting dedup_sources rows: %w", err)
	}
	return n, nil
}

// DedupSourcesByActivity lists sources by LEAST activity (last_seen ASC;
// ties → alphabetical, deterministic between passes) with their row counts:
// the GLOBAL cap's consolidation order (internal/aggregate).
func (s *Store) DedupSourcesByActivity(ctx context.Context) ([]DedupSourceStat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ds.fuente,
			COALESCE((SELECT count(*) FROM dedup_state d WHERE d.fuente = ds.fuente), 0) AS n,
			ds.last_seen_ms
		FROM dedup_sources ds ORDER BY ds.last_seen_ms ASC, ds.fuente ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: dedup sources by activity: %w", err)
	}
	defer rows.Close()
	var out []DedupSourceStat
	for rows.Next() {
		var st DedupSourceStat
		if err := rows.Scan(&st.Source, &st.Rows, &st.LastSeenMS); err != nil {
			return nil, fmt.Errorf("store: scanning dedup sources: %w", err)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ConsolidateDedupSource consolidates the oldest entries (ord ASC) IN SQL for
// a source that exists ONLY in the store (without an in-memory state): it
// sums them into '__consolidated__' (associative: EXACT totals) and deletes
// them. It returns the number of evicted entries (0 if already at the
// target). The consolidated entry's new ord = max(MAX(ord)+1, next_ord) for
// the source (sanitized: a corrupt next_ord, ≤ live ords, does not reuse
// ords); the metadata row's next_ord advances to the result.
func (s *Store) ConsolidateDedupSource(ctx context.Context, source string, target int) (int, error) {
	if target < 0 {
		return 0, fmt.Errorf("store: negative consolidation target")
	}
	evict := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var total int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM dedup_state WHERE fuente = ?`, source).Scan(&total); err != nil {
			return fmt.Errorf("store: counting the source's dedup_state rows: %w", err)
		}
		evict = int(total) - target
		if evict <= 0 {
			return nil
		}
		// The consolidated entry is NOT an eviction candidate: it is the row
		// that HOLDS the source's totals. It is excluded from the front and
		// rewritten (upserted) at the end; because it already counts toward
		// `total`, deleting `evict` real rows leaves exactly `target` rows
		// (the consolidated entry is ONE of them). Without the exclusion, a
		// consolidated entry at the front was selected and the subsequent
		// DELETE removed the newly written cumulative value (total loss of
		// the dormant source's totals).
		rows, err := tx.QueryContext(ctx, `SELECT id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens
			FROM dedup_state WHERE fuente = ? AND id <> '__consolidated__'
			ORDER BY ord ASC LIMIT ?`, source, evict)
		if err != nil {
			return fmt.Errorf("store: selecting the source's FIFO front: %w", err)
		}
		var (
			ids                                       []string
			sumInput, sumOutput, sumRead, sumCreation int64
		)
		for rows.Next() {
			var id string
			var in, out, cr, cc int64
			if err := rows.Scan(&id, &in, &out, &cr, &cc); err != nil {
				rows.Close()
				return fmt.Errorf("store: scanning the FIFO front: %w", err)
			}
			ids = append(ids, id)
			sumInput += in
			sumOutput += out
			sumRead += cr
			sumCreation += cc
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 {
			// No real entry to evict (e.g. target 0 with ONLY the
			// consolidated entry): evict must reflect what was DELETED, not
			// the theoretical total-target deficit; returning 1 here would
			// make the global cap believe it freed a row that remains.
			evict = 0
			return nil
		}
		// The consolidated entry goes to the END of the FIFO (ord = the
		// source's next_ord, like the aggregator's in-memory path:
		// touched/new goes to the tail); next_ord advances.
		var nextOrd int64
		if err := tx.QueryRowContext(ctx, `SELECT next_ord FROM dedup_sources WHERE fuente = ?`, source).Scan(&nextOrd); err != nil {
			return fmt.Errorf("store: the source's next_ord: %w", err)
		}
		// Sanitization: the persisted next_ord may be corrupt (≤ live ords).
		// The consolidated entry is ALWAYS born at the end of the FIFO:
		// max(MAX(ord)+1, next_ord). Without this, duplicate ords would
		// reappear.
		var maxOrd int64
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(ord)+1, 0) FROM dedup_state WHERE fuente = ?`, source).Scan(&maxOrd); err != nil {
			return fmt.Errorf("store: the source's maximum ord: %w", err)
		}
		ord := max(maxOrd, nextOrd)
		if _, err := tx.ExecContext(ctx, `INSERT INTO dedup_state
			(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
			VALUES (?, `+consolidatedKeySQL+`, ?, ?, ?, ?, ?)
			ON CONFLICT(fuente, id) DO UPDATE SET
				input_tokens = input_tokens + excluded.input_tokens,
				output_tokens = output_tokens + excluded.output_tokens,
				cache_read_tokens = cache_read_tokens + excluded.cache_read_tokens,
				cache_creation_tokens = cache_creation_tokens + excluded.cache_creation_tokens,
				ord = excluded.ord`,
			source, sumInput, sumOutput, sumRead, sumCreation, ord); err != nil {
			return fmt.Errorf("store: upserting the source's consolidated entry: %w", err)
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM dedup_state WHERE fuente = ? AND id = ?`, source, id); err != nil {
				return fmt.Errorf("store: deleting an evicted source entry: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE dedup_sources SET next_ord = ? WHERE fuente = ?`, ord+1, source); err != nil {
			return fmt.Errorf("store: the source's next_ord after consolidation: %w", err)
		}
		evict = len(ids)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return evict, nil
}

// PruneDedupStale prunes store sources not touched since the cutoff (the
// Compact step, §6.1): a dedup-state source is touched on every pass that
// scans it — a row without a prolonged refresh belongs to a dead source
// (deleted transcript); its cumulative value already lives in the samples and
// its detail is unnecessary ("last value wins" only applies to ids that
// reappear, and a dead source never reappears). It returns the number of
// deleted rows.
func (s *Store) PruneDedupStale(tx *sql.Tx, cutoff int64) (int64, error) {
	res, err := tx.Exec(`DELETE FROM dedup_state WHERE fuente IN
		(SELECT fuente FROM dedup_sources WHERE updated_at < ?)`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("store: pruning dormant dedup_state rows: %w", err)
	}
	n := affectedRows(res)
	res, err = tx.Exec(`DELETE FROM dedup_sources WHERE updated_at < ?`, cutoff)
	if err != nil {
		return n, fmt.Errorf("store: pruning dormant dedup_sources rows: %w", err)
	}
	return n + affectedRows(res), nil
}
