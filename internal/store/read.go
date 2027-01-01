// Buffer reads for the CLI (step 5, §12): status/doctor/export open the buffer
// in ModeReadOnly (D5: the database is the interface — NEVER loopback, D5)
// and query HERE. No function in this file writes: history in samples is not
// rewritten (C1 — re-evaluating stale/daemon_not_running is PRESENTATION and
// lives in internal/cli).
//
// The state reason (§1.5) is recovered from attrs ("status_reason", §5 —
// PersistCycle guarantees it even for parsers that did not provide it).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// AgentView is an agents row with its LATEST sample (§5): the basis of the
// status and doctor views (C1: read-time evaluation uses the latest sample
// without modifying history).
type AgentView struct {
	AgentID       string
	Harness       string
	Version       string // empty = no inferred version
	ProjectHash   string // local HMAC (§6.2); never a cleartext path/slug
	ParentAgentID string // D6/X2: empty = NULL = root session
	FirstSeen     int64  // epoch ms
	LastSeen      int64  // epoch ms

	HasSample    bool
	SampleTS     int64 // epoch ms of the latest sample
	SampleModel  string
	SampleTokens *int64 // tokens in the latest sample (in+out)
	// SampleState is the persisted state: 'OK'|'WARNING'|'CRITICAL'|'UNKNOWN'
	// (§1.5).
	SampleState      string
	SampleConfidence string
	// SampleReason is attrs.status_reason (§5); empty if the sample did not
	// provide it.
	SampleReason string
	// SampleAttrsJSON is raw JSON (step 5 decodes it; it is never re-redacted).
	SampleAttrsJSON string
}

// LoadAgentViews reads ALL agents with their latest sample (§5). The
// window/harness/root filter is PRESENTATION (cli): the query returns the
// complete inventory — the expected volume (≈ active sessions + children)
// fits comfortably within the CLI budget.
func (s *Store) LoadAgentViews(ctx context.Context) ([]AgentView, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.agent_id, a.harness, COALESCE(a.version, ''), COALESCE(a.project_hash, ''),
		       COALESCE(a.parent_agent_id, ''), a.first_seen, a.last_seen,
		       sm.ts, COALESCE(sm.model, ''), sm.tokens, sm.estado, sm.confidence,
		       COALESCE(sm.attrs, '')
		FROM agents a
		LEFT JOIN samples sm ON sm.id = (
			-- "latest sample" of the agent: ORDER BY ts DESC, id DESC LIMIT 1
			-- (id tie-break on equal ts) uses the
			-- idx_samples_agent_ts (agent_id, ts DESC) index; ORDER BY id DESC was
			-- O(k log k) per agent because it did not match the index.
			SELECT id FROM samples WHERE agent_id = a.agent_id
			ORDER BY ts DESC, id DESC LIMIT 1
		)
		ORDER BY a.harness, a.last_seen DESC, a.agent_id`)
	if err != nil {
		return nil, fmt.Errorf("store: agent inventory: %w", err)
	}
	defer rows.Close()
	var out []AgentView
	for rows.Next() {
		var v AgentView
		var state, confidence sql.NullString
		var tokens sql.NullInt64
		var ts sql.NullInt64
		var attrs sql.NullString
		if err := rows.Scan(&v.AgentID, &v.Harness, &v.Version, &v.ProjectHash,
			&v.ParentAgentID, &v.FirstSeen, &v.LastSeen,
			&ts, &v.SampleModel, &tokens, &state, &confidence, &attrs); err != nil {
			return nil, fmt.Errorf("store: scanning agent view: %w", err)
		}
		if ts.Valid {
			v.HasSample = true
			v.SampleTS = ts.Int64
			if tokens.Valid {
				t := tokens.Int64
				v.SampleTokens = &t
			}
			v.SampleState = state.String
			v.SampleConfidence = confidence.String
		}
		if attrs.Valid && attrs.String != "" {
			v.SampleAttrsJSON = attrs.String
			v.SampleReason = attrStatusReason(attrs.String)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// attrStatusReason extracts status_reason from attrs (§5) without decoding the
// whole map when it is unnecessary (attrs contain metrics only, ≤ 8 KB).
func attrStatusReason(attrsJSON string) string {
	var m map[string]any
	if json.Unmarshal([]byte(attrsJSON), &m) != nil {
		return ""
	}
	if v, ok := m["status_reason"].(string); ok {
		return v
	}
	return ""
}

// ParseAttrsJSON decodes a sample's attrs into a map (export/status).
func ParseAttrsJSON(attrsJSON string) map[string]any {
	if strings.TrimSpace(attrsJSON) == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(attrsJSON), &m) != nil {
		return nil
	}
	return m
}

// StatusReasonOf extracts status_reason from attrs (§5; "" if absent).
func StatusReasonOf(attrsJSON string) string { return attrStatusReason(attrsJSON) }

// WindowTotals is an agent's consumption within a window (§1.5/A3): tokens
// (in+out) and cost summed from samples_rollup with bucket_start >= since.
type WindowTotals struct {
	TokensIn  int64
	TokensOut int64
	Cost      float64
	HasCost   bool
}

// Tokens returns the in+out total.
func (w WindowTotals) Tokens() int64 { return w.TokensIn + w.TokensOut }

// WindowTotalsByAgent sums the rollup inside the window PER agent (§5:
// samples_rollup is the hourly series that survives raw-data pruning, C5).
func (s *Store) WindowTotalsByAgent(ctx context.Context, sinceMS int64) (map[string]WindowTotals, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_id, COALESCE(sum(tokens_in), 0), COALESCE(sum(tokens_out), 0),
		       COALESCE(sum(cost_usd), 0), count(cost_usd)
		FROM samples_rollup WHERE bucket_start >= ? GROUP BY agent_id`, sinceMS)
	if err != nil {
		return nil, fmt.Errorf("store: rollup window by agent: %w", err)
	}
	defer rows.Close()
	out := map[string]WindowTotals{}
	for rows.Next() {
		var id string
		var w WindowTotals
		var nCost int
		if err := rows.Scan(&id, &w.TokensIn, &w.TokensOut, &w.Cost, &nCost); err != nil {
			return nil, fmt.Errorf("store: scanning rollup window: %w", err)
		}
		w.HasCost = nCost > 0
		out[id] = w
	}
	return out, rows.Err()
}

// WindowTotalsAll sums the rollup inside the window WITHOUT an agent
// breakdown (status summary: "how many agents do I have and how much did
// they consume?").
func (s *Store) WindowTotalsAll(ctx context.Context, sinceMS int64) (WindowTotals, error) {
	var w WindowTotals
	var nCost int
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(sum(tokens_in), 0), COALESCE(sum(tokens_out), 0),
		       COALESCE(sum(cost_usd), 0), count(cost_usd)
		FROM samples_rollup WHERE bucket_start >= ?`, sinceMS).
		Scan(&w.TokensIn, &w.TokensOut, &w.Cost, &nCost)
	if err != nil {
		return WindowTotals{}, fmt.Errorf("store: total rollup window: %w", err)
	}
	w.HasCost = nCost > 0
	return w, nil
}

// MetaAll reads ALL meta (§5): daemon_pid, last_reconcile, hash_key_id,
// host_id, schema_version, install_uid — doctor and status consume them.
func (s *Store) MetaAll(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return nil, fmt.Errorf("store: reading meta: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("store: scanning meta: %w", err)
		}
		out[k] = v
	}
	return out, rows.Err()
}

// LoadSchemaObservations reads schema_observations (A1, §5): the input for
// doctor to report schema_unverified/schema_drift per harness.
func (s *Store) LoadSchemaObservations(ctx context.Context) ([]SchemaObsRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT harness, strategy, schema_hash, first_seen, last_seen, sample_ok, sample_unknown
		FROM schema_observations ORDER BY harness, last_seen DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: reading schema_observations: %w", err)
	}
	defer rows.Close()
	var out []SchemaObsRow
	for rows.Next() {
		var o SchemaObsRow
		if err := rows.Scan(&o.Harness, &o.Strategy, &o.SchemaHash, &o.FirstSeen,
			&o.LastSeen, &o.SampleOK, &o.SampleUnknown); err != nil {
			return nil, fmt.Errorf("store: scanning schema_observations: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// LoadAllCursors reads ALL cursors rows (§5). The daemon caches them in
// memory (§9.4): it is the ONLY writer of the table (C2: one daemon per
// user; the CLI opens the buffer read-only), so the cache cannot become
// stale — it is loaded ONCE at startup and updated with rows written by the
// daemon itself.
//
// Batched reading (LoadCursors) was removed: one query per event-path cycle
// was the event storm's largest CPU cost — the SQL statement was compiled
// again on every call (the IN list changes with the number of sources), and
// that is pure CPU, not I/O.
func (s *Store) LoadAllCursors(ctx context.Context) (map[string]CursorRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT fuente, cursor, COALESCE(inode, ''), updated_at FROM cursors`)
	if err != nil {
		return nil, fmt.Errorf("store: reading cursors: %w", err)
	}
	defer rows.Close()
	out := map[string]CursorRow{}
	for rows.Next() {
		var row CursorRow
		if err := rows.Scan(&row.Fuente, &row.Cursor, &row.Inode, &row.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scanning cursors: %w", err)
		}
		out[row.Fuente] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: reading cursors: %w", err)
	}
	return out, nil
}

// CursorStats summarizes cursors (§5) for doctor: number of sources per
// harness (the agent_id prefix is not in cursors; the harness is derived from
// the source through the parsers — doctor reports the total and maximum
// freshness).
type CursorStats struct {
	Total    int
	NewestAt int64 // epoch ms of the most recent updated_at (0 = no cursors)
	OldestAt int64
	// StaleSource is the source of the oldest cursor (safe path C4: hashed and
	// safe to expose).
	StaleSource string
}

// LoadCursorStats reads the cursor summary (§5, C4: source = relative path
// with a hashed slug — safe to expose, never a cleartext path). Aggregate
// SQL: count + min + max in ONE pass over the index, without loading rows
// into memory; the oldest cursor's source comes from the subquery (rowid as a
// deterministic tiebreaker for equal updated_at values).
func (s *Store) LoadCursorStats(ctx context.Context) (CursorStats, error) {
	stats := CursorStats{}
	var source sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(min(updated_at), 0), COALESCE(max(updated_at), 0),
		       (SELECT fuente FROM cursors ORDER BY updated_at ASC, rowid ASC LIMIT 1)
		FROM cursors`).
		Scan(&stats.Total, &stats.OldestAt, &stats.NewestAt, &source)
	if err != nil {
		return stats, fmt.Errorf("store: reading cursors: %w", err)
	}
	stats.StaleSource = source.String
	return stats, nil
}

// OutboxStats summarizes sync_outbox (§5) for doctor (buffer health).
type OutboxStats struct {
	Total           int
	Pending         int // acked_at NULL (schema 1.9); sent_at NULL on older buffers
	DiscardedRanges int // unacked discarded ranges waiting to be reported/confirmed (schema 1.9)
}

// LoadOutboxStats reads the sync_outbox summary (§5). On buffers that predate
// schema 1.9 (not yet migrated by the writer) it falls back to sent_at so
// read-only commands keep working on older buffers.
func (s *Store) LoadOutboxStats(ctx context.Context) (OutboxStats, error) {
	stats := OutboxStats{}
	var version string
	_ = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version)
	if version != SchemaVersion {
		err := s.db.QueryRowContext(ctx, `
			SELECT count(*), sum(CASE WHEN sent_at IS NULL THEN 1 ELSE 0 END)
			FROM sync_outbox`).
			Scan(&stats.Total, &stats.Pending)
		if err != nil {
			if err == sql.ErrNoRows {
				return stats, nil
			}
			return stats, fmt.Errorf("store: reading sync_outbox: %w", err)
		}
		return stats, nil
	}
	err := s.db.QueryRowContext(ctx, `
		SELECT
		  (SELECT count(*) FROM sync_outbox),
		  (SELECT count(*) FROM sync_outbox WHERE acked_at IS NULL),
		  (SELECT count(*) FROM outbox_gaps WHERE acked_at IS NULL)`).
		Scan(&stats.Total, &stats.Pending, &stats.DiscardedRanges)
	if err != nil {
		return stats, fmt.Errorf("store: reading sync_outbox: %w", err)
	}
	return stats, nil
}

// ExportSampleRow is a raw sample for `export` (§7/A3: complete history
// outside the active window; metrics only and already redacted — NOTHING is
// re-resolved: project_hash travels as a hash, §6.2).
type ExportSampleRow struct {
	ID         int64
	AgentID    string
	Harness    string // from the join with agents
	Ts         int64  // epoch ms
	Model      string
	Tokens     sql.NullInt64
	State      string
	Confidence string
	AttrsJSON  string // already redacted on write (§6.2); exported verbatim
}

// ExportRollupRow is a samples_rollup row for `export` (C5).
type ExportRollupRow struct {
	BucketStart int64
	AgentID     string
	Harness     string
	TokensIn    int64
	TokensOut   int64
	Cost        sql.NullFloat64
	MaxState    string
	Samples     int
}

// ExportFilters filters the dump (§7): exact harness, agent_id substring, and
// date range (inclusive epoch ms). Zero values mean no filter.
type ExportFilters struct {
	Harness  string
	AgentSub string
	SinceMS  int64 // 0 = no lower bound
	UntilMS  int64 // 0 = no upper bound
}

// LoadExportSamples reads samples with filters (A3: complete history outside
// the active window). until > 0 filters ts <= until.
func (s *Store) LoadExportSamples(ctx context.Context, f ExportFilters) ([]ExportSampleRow, error) {
	q := strings.Builder{}
	q.WriteString(`
		SELECT sm.id, sm.agent_id, a.harness, sm.ts, COALESCE(sm.model, ''), sm.tokens,
		       sm.estado, sm.confidence, COALESCE(sm.attrs, '')
		FROM samples sm JOIN agents a ON a.agent_id = sm.agent_id
		WHERE 1 = 1`)
	var args []any
	if f.Harness != "" {
		q.WriteString(` AND a.harness = ?`)
		args = append(args, f.Harness)
	}
	if f.AgentSub != "" {
		q.WriteString(` AND sm.agent_id LIKE ?`)
		args = append(args, "%"+f.AgentSub+"%")
	}
	if f.SinceMS > 0 {
		q.WriteString(` AND sm.ts >= ?`)
		args = append(args, f.SinceMS)
	}
	if f.UntilMS > 0 {
		q.WriteString(` AND sm.ts <= ?`)
		args = append(args, f.UntilMS)
	}
	q.WriteString(` ORDER BY sm.ts, sm.id`)
	rows, err := s.db.QueryContext(ctx, q.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("store: export samples: %w", err)
	}
	defer rows.Close()
	var out []ExportSampleRow
	for rows.Next() {
		var r ExportSampleRow
		var attrs sql.NullString
		if err := rows.Scan(&r.ID, &r.AgentID, &r.Harness, &r.Ts, &r.Model,
			&r.Tokens, &r.State, &r.Confidence, &attrs); err != nil {
			return nil, fmt.Errorf("store: scanning export sample: %w", err)
		}
		r.AttrsJSON = attrs.String
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadExportRollup reads samples_rollup with filters (C5: a long series that
// survives raw-data pruning after 7 days).
func (s *Store) LoadExportRollup(ctx context.Context, f ExportFilters) ([]ExportRollupRow, error) {
	q := strings.Builder{}
	q.WriteString(`
		SELECT r.bucket_start, r.agent_id, a.harness, r.tokens_in, r.tokens_out,
		       r.cost_usd, r.max_estado, r.samples
		FROM samples_rollup r JOIN agents a ON a.agent_id = r.agent_id
		WHERE 1 = 1`)
	var args []any
	if f.Harness != "" {
		q.WriteString(` AND a.harness = ?`)
		args = append(args, f.Harness)
	}
	if f.AgentSub != "" {
		q.WriteString(` AND r.agent_id LIKE ?`)
		args = append(args, "%"+f.AgentSub+"%")
	}
	if f.SinceMS > 0 {
		q.WriteString(` AND r.bucket_start >= ?`)
		args = append(args, f.SinceMS)
	}
	if f.UntilMS > 0 {
		q.WriteString(` AND r.bucket_start <= ?`)
		args = append(args, f.UntilMS)
	}
	q.WriteString(` ORDER BY r.bucket_start, r.agent_id`)
	rows, err := s.db.QueryContext(ctx, q.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("store: export rollup: %w", err)
	}
	defer rows.Close()
	var out []ExportRollupRow
	for rows.Next() {
		var r ExportRollupRow
		if err := rows.Scan(&r.BucketStart, &r.AgentID, &r.Harness, &r.TokensIn,
			&r.TokensOut, &r.Cost, &r.MaxState, &r.Samples); err != nil {
			return nil, fmt.Errorf("store: scanning export rollup: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadExportAgents reads the agent inventory for the dump (§5; D6/X2:
// parent_agent_id travels — the relationship is resolved by the consumer).
// The date range applies to agent ACTIVITY (last_seen >= since and first_seen
// <= until): an agent without activity in the range is excluded.
func (s *Store) LoadExportAgents(ctx context.Context, f ExportFilters) ([]AgentRow, error) {
	q := strings.Builder{}
	q.WriteString(`
		SELECT agent_id, harness, COALESCE(version, ''), COALESCE(project_hash, ''),
		       COALESCE(parent_agent_id, ''), first_seen, last_seen
		FROM agents WHERE 1 = 1`)
	var args []any
	if f.Harness != "" {
		q.WriteString(` AND harness = ?`)
		args = append(args, f.Harness)
	}
	if f.AgentSub != "" {
		q.WriteString(` AND agent_id LIKE ?`)
		args = append(args, "%"+f.AgentSub+"%")
	}
	if f.SinceMS > 0 {
		q.WriteString(` AND last_seen >= ?`)
		args = append(args, f.SinceMS)
	}
	if f.UntilMS > 0 {
		q.WriteString(` AND first_seen <= ?`)
		args = append(args, f.UntilMS)
	}
	q.WriteString(` ORDER BY harness, agent_id`)
	rows, err := s.db.QueryContext(ctx, q.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("store: export agents: %w", err)
	}
	defer rows.Close()
	var out []AgentRow
	for rows.Next() {
		var a AgentRow
		if err := rows.Scan(&a.AgentID, &a.Harness, &a.Version, &a.ProjectHash,
			&a.ParentAgentID, &a.FirstSeen, &a.LastSeen); err != nil {
			return nil, fmt.Errorf("store: scanning export agent: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
