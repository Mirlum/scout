// Sample writing for step 4 (§12, TODO(M1.4)): agents (upsert with
// parent_agent_id D6/X2), samples (the §1.5 contract is already validated by
// model.Sample.Validate), cursors (per source, C4), sync_outbox (payload
// truncated to 8 KB, S6a), samples_rollup (hourly deltas, C5/§6.1), and
// schema_observations (A1). ONE transaction for the unique writer (C2: the
// daemon lock is on daemon.lock, never on SQLite): sample + rollup + outbox
// are committed atomically.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/mirlum/scout/internal/harness/model"
)

// AgentRow is an agents row (§5) — the record emitted by parsers
// (parse.AgentRecord/SQLiteAgentRecord).
type AgentRow struct {
	AgentID       string
	Harness       string
	Version       string
	ProjectHash   string // local HMAC (§6.2); never a cleartext path/slug
	ParentAgentID string // D6/X2: empty = NULL = root session
	FirstSeen     int64  // epoch ms
	LastSeen      int64  // epoch ms
}

// CursorRow is a cursors row (§5): safe source (relative path with a hashed
// slug / root hash, C4), cursor (offset | rowid), and inode/file-id.
type CursorRow struct {
	Fuente    string
	Cursor    string
	Inode     string
	UpdatedAt int64
}

// SchemaObsRow is a shape observation (A1, §5 schema_observations): the
// counters are DELTAS to add (last_seen/first_seen use max/min).
type SchemaObsRow struct {
	Harness       string
	Strategy      string
	SchemaHash    string
	FirstSeen     int64
	LastSeen      int64
	SampleOK      int
	SampleUnknown int
}

// RollupDelta is ONE sample's contribution to the hourly rollup (C5/§6.1):
// the aggregator converts the parsers' per-session CUMULATIVE values into
// period DELTAS (see internal/aggregate: the conversion policy). UNKNOWN does
// not compete in max_estado (model.Estado.Severity: -1) and only adds to the
// count — "UNKNOWN is counted separately" (§5).
type RollupDelta struct {
	BucketStart int64 // epoch ms aligned to one hour
	AgentID     string
	TokensIn    int64
	TokensOut   int64
	// CostUSD is nil when the source does not provide cost (cost_source: none,
	// H3).
	CostUSD   *float64
	MaxEstado model.Estado
	Samples   int
}

// ValidateSample applies the §1.5 contract before persistence (defense in
// depth: the model already validates; the store does not accept invalid
// samples).
func ValidateSample(s model.Sample) error {
	return s.Validate()
}

// PersistCycle writes ONE pipeline cycle atomically: agents (upsert), samples
// (insert), cursors (upsert), rollup (delta upsert), schema_observations
// (delta upsert), sync_outbox (insert with the payload truncated to 8 KB),
// and agent_locations (LOCAL-ONLY upsert, v1.6 — variadic: existing callers do
// not change). attrs is serialized inside the transaction; the outbox payload
// comes from the SAME already persisted sample (sync_seq = samples.id).
func (s *Store) PersistCycle(
	ctx context.Context,
	agents []AgentRow,
	samples []model.Sample,
	cursors []CursorRow,
	rollups []RollupDelta,
	obs []SchemaObsRow,
	outboxPayload func(seq int64, sample model.Sample) (kind string, payload string, err error),
	locations ...AgentLocationRow,
) error {
	if s.mode != ModeWriter {
		return ErrReadOnly
	}
	// Contract validation BEFORE opening the transaction (fail fast without a
	// half-cycle rollback). Also, §5: attrs "includes status_reason" — the
	// reason for the state MUST be recoverable on read (step 5: status/doctor
	// show the state WITH its reason, §1.5); if the parser did not provide it
	// in attrs, the store adds it here (history keeps the complete reason).
	for i := range samples {
		if samples[i].Reason != "" && samples[i].Attrs["status_reason"] == nil {
			augmented := make(map[string]any, len(samples[i].Attrs)+1)
			for k, v := range samples[i].Attrs {
				augmented[k] = v
			}
			augmented["status_reason"] = samples[i].Reason
			samples[i].Attrs = augmented
		}
		if err := samples[i].Validate(); err != nil {
			return fmt.Errorf("store: sample %d violates the §1.5 contract: %w", i, err)
		}
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		// agents: upsert. version/project_hash/parent are updated only when
		// the new value is NOT empty (an empty string from the parser means
		// "not seen in this cycle", not "delete the data": e.g. a dangling
		// parent preserves the previously verified link, D6/X2; project_hash:
		// the cwd arrives per line — a cycle without cwd lines does not lose
		// the previous hash).
		for _, a := range agents {
			if _, err := tx.Exec(`INSERT INTO agents
				(agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen)
				VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?)
				ON CONFLICT(agent_id) DO UPDATE SET
					version = CASE WHEN excluded.version IS NOT NULL THEN excluded.version ELSE agents.version END,
					project_hash = CASE WHEN excluded.project_hash IS NOT NULL THEN excluded.project_hash ELSE agents.project_hash END,
					parent_agent_id = CASE WHEN excluded.parent_agent_id IS NOT NULL THEN excluded.parent_agent_id ELSE agents.parent_agent_id END,
					first_seen = min(agents.first_seen, excluded.first_seen),
					last_seen = max(agents.last_seen, excluded.last_seen)`,
				a.AgentID, a.Harness, a.Version, a.ProjectHash, a.ParentAgentID, a.FirstSeen, a.LastSeen); err != nil {
				return fmt.Errorf("store: upserting agent %s: %w", a.AgentID, err)
			}
		}
		// samples + sync_outbox (the seq is the sample's autoincrement id).
		for _, sm := range samples {
			var attrsJSON any
			if len(sm.Attrs) > 0 {
				b, err := json.Marshal(sm.Attrs)
				if err != nil {
					return fmt.Errorf("store: attrs for %s are not serializable: %w", sm.AgentID, err)
				}
				attrsJSON = string(b)
			}
			var tokens any
			if sm.Tokens != nil {
				tokens = *sm.Tokens
			}
			var modelValue any
			if sm.Model != "" {
				modelValue = sm.Model
			}
			res, err := tx.Exec(`INSERT INTO samples (agent_id, ts, model, tokens, estado, confidence, attrs)
				VALUES (?, ?, ?, ?, ?, ?, ?)`,
				sm.AgentID, sm.Ts, modelValue, tokens, string(sm.Estado), string(sm.Confidence), attrsJSON)
			if err != nil {
				return fmt.Errorf("store: inserting sample for %s: %w", sm.AgentID, err)
			}
			if outboxPayload != nil {
				seq, err := res.LastInsertId()
				if err != nil {
					return fmt.Errorf("store: sync_seq for %s: %w", sm.AgentID, err)
				}
				kind, payload, err := outboxPayload(seq, sm)
				if err != nil {
					return fmt.Errorf("store: outbox payload for %s: %w", sm.AgentID, err)
				}
				// §5/S6a: the outbox payload ALWAYS arrives truncated to 8 KB
				// with a marker (TruncatePayload: valid JSON).
				if _, err := tx.Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at)
					VALUES (?, ?, ?, ?)`, seq, kind, TruncatePayload([]byte(payload), model.AttrsBytesMax), sm.Ts); err != nil {
					return fmt.Errorf("store: inserting outbox seq=%d: %w", seq, err)
				}
			}
		}
		// cursors: upsert per source (§5).
		for _, c := range cursors {
			if _, err := tx.Exec(`INSERT INTO cursors (fuente, cursor, inode, updated_at)
				VALUES (?, ?, NULLIF(?, ''), ?)
				ON CONFLICT(fuente) DO UPDATE SET
					cursor = excluded.cursor,
					inode = CASE WHEN excluded.inode IS NOT NULL THEN excluded.inode ELSE cursors.inode END,
					updated_at = excluded.updated_at`,
				c.Fuente, c.Cursor, c.Inode, c.UpdatedAt); err != nil {
				return fmt.Errorf("store: upserting cursor %s: %w", c.Fuente, err)
			}
		}
		// samples_rollup: DELTA upsert (sum into the bucket; max_estado by
		// severity OK < WARNING < CRITICAL, UNKNOWN counted separately — §5).
		for _, r := range rollups {
			if err := upsertRollup(tx, r); err != nil {
				return err
			}
		}
		// schema_observations: delta upsert (A1, §9.5).
		for _, o := range obs {
			if _, err := tx.Exec(`INSERT INTO schema_observations
				(harness, strategy, schema_hash, first_seen, last_seen, sample_ok, sample_unknown)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(harness, strategy, schema_hash) DO UPDATE SET
					first_seen = min(schema_observations.first_seen, excluded.first_seen),
					last_seen = max(schema_observations.last_seen, excluded.last_seen),
					sample_ok = schema_observations.sample_ok + excluded.sample_ok,
					sample_unknown = schema_observations.sample_unknown + excluded.sample_unknown`,
				o.Harness, o.Strategy, o.SchemaHash, o.FirstSeen, o.LastSeen, o.SampleOK, o.SampleUnknown); err != nil {
				return fmt.Errorf("store: upserting schema_observations %s: %w", o.SchemaHash, err)
			}
		}
		// agent_locations: LOCAL-ONLY upsert (v1.6, point 3) inside the SAME
		// cycle transaction (§5: one cycle = one commit).
		if err := persistLocations(tx, locations); err != nil {
			return err
		}
		return nil
	})
}

// sevExcluded/sevExisting: SQL severity for the rollup's max_estado (OK <
// WARNING < CRITICAL; UNKNOWN is counted separately: it does not raise the
// maximum — §5). The CASE expressions are inline: a `?` cannot reference a
// column.
const (
	sevExcluded = `(CASE excluded.max_estado WHEN 'WARNING' THEN 1 WHEN 'CRITICAL' THEN 2 ELSE 0 END)`
	sevExisting = `(CASE samples_rollup.max_estado WHEN 'WARNING' THEN 1 WHEN 'CRITICAL' THEN 2 ELSE 0 END)`
)

func upsertRollup(tx *sql.Tx, r RollupDelta) error {
	var cost any
	if r.CostUSD != nil {
		cost = *r.CostUSD
	}
	// cost_usd: deltas are SUMMED (cumulative session cost → period);
	// NULL (source without cost) preserves the previous value.
	_, err := tx.Exec(`INSERT INTO samples_rollup
		(bucket_start, agent_id, tokens_in, tokens_out, cost_usd, max_estado, samples)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(bucket_start, agent_id) DO UPDATE SET
			tokens_in = tokens_in + excluded.tokens_in,
			tokens_out = tokens_out + excluded.tokens_out,
			cost_usd = CASE
				WHEN excluded.cost_usd IS NULL THEN samples_rollup.cost_usd
				ELSE COALESCE(samples_rollup.cost_usd, 0) + excluded.cost_usd END,
			max_estado = CASE
				WHEN `+sevExcluded+` > `+sevExisting+` THEN excluded.max_estado
				ELSE samples_rollup.max_estado END,
			samples = samples + excluded.samples`,
		r.BucketStart, r.AgentID, r.TokensIn, r.TokensOut, cost, string(r.MaxEstado), r.Samples)
	if err != nil {
		return fmt.Errorf("store: upserting rollup bucket=%d agent=%s: %w", r.BucketStart, r.AgentID, err)
	}
	return nil
}

// LastSample returns an agent's latest persisted sample (the aggregator uses
// it as the BASE for cumulative values to derive deltas, §6.1: "tokens
// reconstructed by the difference of cumulative values"). attrs travels raw
// (JSON) so aggregate can extract the breakdown without store knowing the
// fields.
func (s *Store) LastSample(ctx context.Context, agentID string) (ts int64, attrsJSON string, tokens sql.NullInt64, found bool, err error) {
	var attrs sql.NullString
	row := s.db.QueryRowContext(ctx, `SELECT ts, COALESCE(attrs, ''), COALESCE(tokens, 0)
		FROM samples WHERE agent_id = ? ORDER BY id DESC LIMIT 1`, agentID)
	if err := row.Scan(&ts, &attrs, &tokens); err != nil {
		if err == sql.ErrNoRows {
			return 0, "", sql.NullInt64{}, false, nil
		}
		return 0, "", sql.NullInt64{}, false, fmt.Errorf("store: latest sample for %s: %w", agentID, err)
	}
	return ts, attrs.String, tokens, true, nil
}

// SumWindow sums an agent's rollup deltas within a window (§1.5:
// WARNING/CRITICAL for consumption above the per-window threshold). It
// returns summed tokens (in+out) and cost.
func (s *Store) SumWindow(ctx context.Context, agentID string, sinceMS int64) (tokens int64, cost float64, hasCost bool, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tokens_in, tokens_out, cost_usd
		FROM samples_rollup WHERE agent_id = ? AND bucket_start >= ?`, agentID, sinceMS)
	if err != nil {
		return 0, 0, false, fmt.Errorf("store: rollup window for %s: %w", agentID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var tin, tout int64
		var c sql.NullFloat64
		if err := rows.Scan(&tin, &tout, &c); err != nil {
			return 0, 0, false, err
		}
		tokens += tin + tout
		if c.Valid {
			cost += c.Float64
			hasCost = true
		}
	}
	return tokens, cost, hasCost, rows.Err()
}

// CountRawSamples counts the raw samples rows (compaction trigger after
// exceeding max_raw_rows, §5).
func (s *Store) CountRawSamples(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM samples`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: counting samples rows: %w", err)
	}
	return n, nil
}

// Retention contains the compaction/retention parameters (§5, defaults in
// internal/config).
type Retention struct {
	RawDays       int // raw: 7 days (C5)
	RollupDays    int // rollup: 365 days (C5)
	OutboxDays    int // unsent sync_outbox: 30 days (§5)
	AgentIdleDays int // agents without samples: 90 days (§5)
	MaxRawRows    int // row-count trigger (§5: 200k)
	DiskCapMB     int // total disk cap (§5: 200 MB) → aggressive compaction
}

// CompactStats reports what the compaction pass did (step 5's doctor displays
// it; Aggressive = the disk cap was exceeded, §5).
type CompactStats struct {
	RolledBuckets   int  // new buckets aggregated into the rollup (C5)
	DeletedRaw      int  // deleted raw rows
	DeletedRollup   int  // deleted rollup rows (365 days)
	PrunedAgents    int  // agents without samples pruned (90 days)
	TrimmedOutbox   int  // sync_outbox rows trimmed (30 days)
	Aggressive      bool // aggressive compaction due to the disk cap (§5)
	DiskCapExceeded bool
}

// Compact runs compaction/retention (§5, C5) in ONE transaction:
//
//  1. Raw data is aggregated into samples_rollup BEFORE deletion (C5): old
//     buckets (before the raw cutoff) without a rollup row are computed from
//     raw data with the SAME delta rule used by the live aggregator
//     (cum(bucket) − cum(previous bucket)) — both paths therefore produce
//     exactly the same series.
//  2. Raw data before the cutoff is deleted, except the LATEST sample for
//     each agent as an anchor (the aggregator uses it as the base for
//     cumulative values: without an anchor, a future delta would attribute
//     the entire history again).
//  3. Rollup older than 365 days is deleted; agents without samples for >
//     90 days are pruned; unsent sync_outbox older than 30 days is trimmed
//     (§5).
//  4. Disk cap: if buffer.db exceeds it, raw data is aggressively deleted
//     (except anchors) and the flag is set for doctor (§5). incremental_vacuum
//     runs at the end.
func (s *Store) Compact(ctx context.Context, now time.Time, r Retention) (CompactStats, error) {
	if s.mode != ModeWriter {
		return CompactStats{}, ErrReadOnly
	}
	stats := CompactStats{}
	rawCutoff := now.AddDate(0, 0, -r.RawDays).UnixMilli()
	rollupCutoff := now.AddDate(0, 0, -r.RollupDays).UnixMilli()
	outboxCutoff := now.AddDate(0, 0, -r.OutboxDays).UnixMilli()
	agentCutoff := now.AddDate(0, 0, -r.AgentIdleDays).UnixMilli()

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// (1) Rollup backfill for old buckets without a row (C5: raw data is
		// aggregated BEFORE deletion). The delta rule is the live
		// aggregator's: for each agent, the last cumulative value in each
		// bucket − the last cumulative value in the previous bucket (baseline
		// 0 for the first).
		rolled, err := backfillRollup(ctx, tx, rawCutoff)
		if err != nil {
			return err
		}
		stats.RolledBuckets = rolled

		// (2) Delete raw data before the cutoff, EXCEPT the anchor (the
		// latest sample per agent, max(id) ≅ max(ts) by insertion order).
		res, err := tx.ExecContext(ctx, `DELETE FROM samples
			WHERE ts < ? AND id NOT IN (SELECT max(id) FROM samples GROUP BY agent_id)`, rawCutoff)
		if err != nil {
			return fmt.Errorf("store: deleting raw data (retention %d days): %w", r.RawDays, err)
		}
		stats.DeletedRaw = int(affectedRows(res))

		// (3a) Rollup before the long retention period.
		res, err = tx.ExecContext(ctx, `DELETE FROM samples_rollup WHERE bucket_start < ?`, rollupCutoff)
		if err != nil {
			return fmt.Errorf("store: deleting rollup (retention %d days): %w", r.RollupDays, err)
		}
		stats.DeletedRollup = int(affectedRows(res))

		// (3b) agents without samples or rollup for more than agent_idle_days.
		res, err = tx.ExecContext(ctx, `DELETE FROM agents
			WHERE last_seen < ?
			  AND NOT EXISTS (SELECT 1 FROM samples WHERE samples.agent_id = agents.agent_id)
			  AND NOT EXISTS (SELECT 1 FROM samples_rollup WHERE samples_rollup.agent_id = agents.agent_id)`, agentCutoff)
		if err != nil {
			return fmt.Errorf("store: pruning agents (>%d days without samples): %w", r.AgentIdleDays, err)
		}
		stats.PrunedAgents = int(affectedRows(res))

		// (3b-locations) agent_locations without a refresh at the same cutoff
		// (v1.6): a live agent refreshes its row on every cycle — an old row
		// belongs to a pruned agent. LOCAL-ONLY: pruning frees ITS disk.
		if lerr := pruneLocations(tx, agentCutoff); lerr != nil {
			return lerr
		}

		// (3b-dedup) dedup-state sources without a touch at the same cutoff
		// (schema v1.5 — Task re-scoped 5): a store source is touched on
		// every pass that scans it — an old row belongs to a dead source
		// (deleted transcript). The FIFO/consolidation policy does not
		// change: this frees the new table's ORPHAN rows with the SAME
		// retention as agents/locations.
		if _, err := s.PruneDedupStale(tx, agentCutoff); err != nil {
			return err
		}

		// (3c) sync_outbox: confirmed rows older than outbox_days are deleted
		// (no gap: they were acknowledged). Unconfirmed rows older than
		// outbox_days are discarded AND recorded as a visible discarded range
		// (reason retention) in the same transaction, so the next heartbeat
		// reports the hole instead of losing it silently.
		trimmed := 0
		res, err = tx.ExecContext(ctx, `DELETE FROM sync_outbox WHERE acked_at IS NOT NULL AND ready_at < ?`, outboxCutoff)
		if err != nil {
			return fmt.Errorf("store: trimming confirmed sync_outbox (>%d days): %w", r.OutboxDays, err)
		}
		trimmed += int(affectedRows(res))
		oldIDs, err := selectOutboxIDsTx(ctx, tx, `WHERE acked_at IS NULL AND ready_at < ? ORDER BY outbox_id`, outboxCutoff)
		if err != nil {
			return fmt.Errorf("store: selecting stale unconfirmed outbox (>%d days): %w", r.OutboxDays, err)
		}
		if len(oldIDs) > 0 {
			if err := recordDiscardedIDsGapTx(ctx, tx, oldIDs, DiscardReasonRetention, now.UnixMilli()); err != nil {
				return err
			}
			n, err := deleteOutboxIDsTx(ctx, tx, oldIDs)
			if err != nil {
				return err
			}
			trimmed += n
		}
		stats.TrimmedOutbox = trimmed
		return nil
	})
	if err != nil {
		return CompactStats{}, err
	}

	// (4) Disk cap (outside the transaction: measures the actual file, D5/§5).
	size := fileSize(s.path)
	if size > 0 && r.DiskCapMB > 0 && size > int64(r.DiskCapMB)*1024*1024 {
		stats.DiskCapExceeded = true
		stats.Aggressive = true
		if err := s.WithTx(ctx, func(tx *sql.Tx) error {
			rawCutoff1d := now.AddDate(0, 0, -1).UnixMilli()
			res, err := tx.ExecContext(ctx, `DELETE FROM samples
				WHERE ts < ? AND id NOT IN (SELECT max(id) FROM samples GROUP BY agent_id)`, rawCutoff1d)
			if err != nil {
				return err
			}
			stats.DeletedRaw += int(affectedRows(res))
			return nil
		}); err != nil {
			return stats, fmt.Errorf("store: aggressive compaction due to the disk cap (§5): %w", err)
		}
	}
	// (4b) If the buffer still exceeds the cap, reclaim outbox space: confirmed
	// rows go first without a gap; unconfirmed rows are discarded oldest-first
	// down to a small budget and recorded as a visible gap (reason disk_cap).
	size = fileSize(s.path)
	if size > 0 && r.DiskCapMB > 0 && size > int64(r.DiskCapMB)*1024*1024 {
		if err := s.WithTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `DELETE FROM sync_outbox WHERE acked_at IS NOT NULL`)
			if err != nil {
				return fmt.Errorf("store: deleting confirmed outbox for disk cap: %w", err)
			}
			stats.TrimmedOutbox += int(affectedRows(res))

			capBytes := int64(r.DiskCapMB) * 1024 * 1024
			keepBudget := capBytes / 4
			if keepBudget > 1<<20 {
				keepBudget = 1 << 20
			}
			var total int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(LENGTH(CAST(payload AS BLOB))), 0) FROM sync_outbox WHERE acked_at IS NULL`).Scan(&total); err != nil {
				return fmt.Errorf("store: measuring pending outbox bytes: %w", err)
			}
			if total <= keepBudget {
				return nil
			}
			rows, err := tx.QueryContext(ctx, `SELECT outbox_id, LENGTH(CAST(payload AS BLOB)) FROM sync_outbox WHERE acked_at IS NULL ORDER BY outbox_id`)
			if err != nil {
				return fmt.Errorf("store: reading pending outbox for disk cap: %w", err)
			}
			remaining := total
			var discard []int64
			for rows.Next() {
				var id, n int64
				if err := rows.Scan(&id, &n); err != nil {
					rows.Close()
					return err
				}
				if remaining <= keepBudget {
					continue
				}
				discard = append(discard, id)
				remaining -= n
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			if len(discard) == 0 {
				return nil
			}
			if err := recordDiscardedIDsGapTx(ctx, tx, discard, DiscardReasonDiskCap, now.UnixMilli()); err != nil {
				return err
			}
			n, err := deleteOutboxIDsTx(ctx, tx, discard)
			if err != nil {
				return err
			}
			stats.TrimmedOutbox += n
			return nil
		}); err != nil {
			return stats, fmt.Errorf("store: outbox compaction due to the disk cap (§5): %w", err)
		}
	}
	// incremental_vacuum (§5) — auto_vacuum=incremental reclaims pages.
	if _, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum(200)`); err != nil {
		return stats, fmt.Errorf("store: incremental_vacuum: %w", err)
	}
	return stats, nil
}

// CheckpointWAL runs a PASSIVE checkpoint on scout's OWN buffer (§5: "periodic
// WAL checkpoint (60 s) only on scout's own buffer — never on harness
// databases", §3.1 c). PASSIVE does not block readers or force the in-use WAL
// to be moved.
func (s *Store) CheckpointWAL(ctx context.Context) error {
	if s.mode != ModeWriter {
		return ErrReadOnly
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
		return fmt.Errorf("store: checkpointing the own buffer's WAL: %w", err)
	}
	return nil
}

func affectedRows(res sql.Result) int64 { n, _ := res.RowsAffected(); return n }

// cumulative is a sample's raw cumulative value (attrs breakdown or total).
type cumulative struct {
	in, out int64
	cost    float64
	hasCost bool
}

func cumulativeOf(attrsJSON string, tokens sql.NullInt64) cumulative {
	var m map[string]any
	if attrsJSON != "" {
		_ = json.Unmarshal([]byte(attrsJSON), &m)
	}
	c := cumulative{}
	if v, ok := m["tokens_input"].(float64); ok {
		c.in = int64(v)
	}
	if v, ok := m["tokens_output"].(float64); ok {
		c.out = int64(v)
	}
	if v, ok := m["cost_usd"].(float64); ok {
		c.cost = v
		c.hasCost = true
	}
	// Without a breakdown in attrs: the sample total goes to tokens_in (§5:
	// "breakdown if the source provides it (attrs); otherwise, total in
	// tokens_in").
	if c.in == 0 && c.out == 0 && tokens.Valid && tokens.Int64 > 0 {
		c.in = tokens.Int64
	}
	return c
}

func hourBucket(ts int64) int64 { return ts - ts%3_600_000 }

// backfillRollup aggregates raw buckets older than the cutoff that have no
// rollup row (C5: raw data is aggregated BEFORE deletion). The delta rule is
// EXACTLY the live aggregator's (internal/aggregate): delta(sample) =
// cum(sample) − cum(previous sample for the agent), with baseline 0 for the
// first, attributed to the sample's hourly bucket. A bucket that ALREADY has
// a row remains intact (ON CONFLICT DO NOTHING): the aggregator's
// incremental deltas are the live source and are not duplicated.
func backfillRollup(ctx context.Context, tx *sql.Tx, rawCutoff int64) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT agent_id, ts, COALESCE(attrs, ''), COALESCE(tokens, 0), estado
		FROM samples WHERE ts < ? ORDER BY agent_id, ts, id`, rawCutoff)
	if err != nil {
		return 0, fmt.Errorf("store: rollup backfill: %w", err)
	}
	defer rows.Close()

	rolled := 0
	type acc struct {
		bucket  int64
		in, out int64
		cost    float64
		hasCost bool
		states  []model.Estado
		samples int
	}
	var currentAgent string
	var current *acc
	// agent_id → latest raw cumulative value seen.
	lastCumulative := map[string]cumulative{}
	flush := func(key string, a *acc) error {
		if a == nil || a.samples == 0 {
			return nil
		}
		var cost any
		if a.hasCost {
			cost = a.cost
		}
		if _, err := tx.Exec(`INSERT INTO samples_rollup
			(bucket_start, agent_id, tokens_in, tokens_out, cost_usd, max_estado, samples)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(bucket_start, agent_id) DO NOTHING`,
			a.bucket, key, a.in, a.out, cost, string(model.MaxState(a.states)), a.samples); err != nil {
			return fmt.Errorf("store: rollup backfill bucket=%d agent=%s: %w", a.bucket, key, err)
		}
		rolled++
		return nil
	}
	for rows.Next() {
		var agentID string
		var ts int64
		var attrs string
		var tokens sql.NullInt64
		var state string
		if err := rows.Scan(&agentID, &ts, &attrs, &tokens, &state); err != nil {
			return 0, err
		}
		if agentID != currentAgent {
			if err := flush(currentAgent, current); err != nil {
				return 0, err
			}
			currentAgent, current = agentID, nil
		}
		bucket := hourBucket(ts)
		if current == nil || current.bucket != bucket {
			if err := flush(currentAgent, current); err != nil {
				return 0, err
			}
			current = &acc{bucket: bucket}
		}
		prev := lastCumulative[agentID]
		c := cumulativeOf(attrs, tokens)
		current.in += max0(c.in - prev.in)
		current.out += max0(c.out - prev.out)
		if c.hasCost {
			current.cost += maxF(c.cost - prev.cost)
			current.hasCost = true
		}
		lastCumulative[agentID] = c
		current.states = append(current.states, model.Estado(state))
		current.samples++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if current != nil {
		if err := flush(currentAgent, current); err != nil {
			return 0, err
		}
	}
	return rolled, nil
}

func max0(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
func maxF(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}
