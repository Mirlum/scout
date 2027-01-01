// agent_locations (§5, v1.6 — task point 3): the LOCAL-ONLY table with the
// agent's location (cleartext project path) and its human-readable name.
//
//   - The cleartext path lives ONLY here (and in the local status table
//     presentation): NEVER in samples, attrs, sync_outbox, cursors, agents,
//     or the default export (the paths.path_policy policy only relaxes the
//     export and future push — NEVER local status). The §9.2 canary sweeps
//     this table for SECRETS and explicitly excludes it from cleartext-path
//     sweeps (C4).
//   - Path origin: opencode = session_v2.directory (forward slashes, O1 —
//     not normalized by assuming `\`); claude-code = the JSONL cwd field
//     (H3). If the source does not provide it → empty/NULL = "(unknown)".
//     It is NEVER reconstructed by decoding a slug (R5/H4: irreversible and
//     collision-prone).
//   - display_name = project folder name + short session id (e.g.
//     "my-project b3f5F"). The session title is NOT used: opencode generates
//     it with an LLM from content (verified on the host and in the source
//     code, v1.6) → it is content derived from the prompt, not pure user
//     metadata.
//   - title (v1.7, LOCAL-ONLY): the REAL session title when the source
//     exposes it (Antigravity's summaries protobuf). It is content-derived
//     text too, so it stays in this LOCAL-ONLY table and is shown ONLY in
//     the local status table — it NEVER goes into display_name, samples,
//     attrs, sync_outbox, export or --json. NULL = unknown (never invented).
//   - subagent (v1.8, LOCAL-ONLY): the verified Antigravity subagent display
//     name (link descriptor role, else typeName; pattern-redacted before
//     persisting). Shown only in the local table label
//     "<session> · <subagent> - <id>" — never in display_name, samples,
//     attrs, sync_outbox, export or --json. NULL = not a verified subagent.
//
// Writing occurs INSIDE the same PersistCycle transaction (one cycle = one
// commit); the upsert preserves the previous value when the pass provides
// no path (a cycle without cwd lines does not lose the known location, like
// project_hash). Errors do NOT include values (no paths in logs, §6.2).
package store

import (
	"context"
	"database/sql"
	"fmt"
)

// AgentLocationRow is the agent_locations row (§5, v1.6) emitted by the
// pipeline for one agent. An empty WorkingDirectory means "not seen in this
// cycle" (the upsert preserves the previous value, like project_hash in
// agents).
type AgentLocationRow struct {
	AgentID string
	// WorkingDirectory is the cleartext project path (LOCAL-ONLY); "" means
	// there is no data this cycle.
	WorkingDirectory string
	Host             string // host_id from meta (§5, future sync)
	// DisplayName is '<project-folder> <short-session-id>'; "" preserves the
	// previous value.
	DisplayName string
	// Title is the LOCAL-ONLY real session title (v1.7); "" preserves the
	// previous value (a source without title does not erase a known one).
	Title string
	// Subagent is the LOCAL-ONLY verified subagent display name (v1.8); ""
	// preserves the previous value.
	Subagent  string
	UpdatedAt int64 // epoch ms
}

// AgentLocation is an agent_locations row on read (status/export).
type AgentLocation struct {
	WorkingDirectory string
	Host             string
	DisplayName      string
	Title            string
	Subagent         string
	UpdatedAt        int64
}

// persistLocations writes the agent_locations rows inside the cycle
// transaction (§5: one cycle = one commit). It has no FK to agents: agents
// pruning (§5, 90 days) is accompanied by locations cleanup (Compact), and a
// new agent can arrive with its location before its sample.
//
// UPDATE-first + INSERT for new rows: a heartbeat without data this cycle
// (empty working_directory/display_name) refreshes host/updated_at and
// PRESERVES what came before (like project_hash in agents); a NEW row without
// data is an emitter error (pipeline helpers only emit rows with a location —
// a path is never invented, R5).
func persistLocations(tx *sql.Tx, rows []AgentLocationRow) error {
	for _, r := range rows {
		if r.AgentID == "" {
			return fmt.Errorf("store: agent_locations row without agent_id (v1.6)")
		}
		if r.Host == "" {
			return fmt.Errorf("store: agent_locations row without host (v1.6: host_id from meta)")
		}
		// 1) UPDATE an existing row (heartbeat + new data if it arrived).
		res, err := tx.Exec(`UPDATE agent_locations SET
				working_directory = COALESCE(NULLIF(?, ''), working_directory),
				host = ?,
				display_name = COALESCE(NULLIF(?, ''), display_name),
				title = COALESCE(NULLIF(?, ''), title),
				subagent = COALESCE(NULLIF(?, ''), subagent),
				updated_at = ?
			WHERE agent_id = ?`,
			r.WorkingDirectory, r.Host, r.DisplayName, r.Title, r.Subagent, r.UpdatedAt, r.AgentID)
		if err != nil {
			// WITHOUT the path/title/subagent in the error (§6.2: logs never
			// carry a cleartext path or content-derived text).
			return fmt.Errorf("store: updating agent_locations: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		// 2) INSERT a new row: the data must exist (no inventions, R5).
		if _, err := tx.Exec(`INSERT INTO agent_locations
			(agent_id, working_directory, host, display_name, title, subagent, updated_at)
			VALUES (?, NULLIF(?, ''), ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?)`,
			r.AgentID, r.WorkingDirectory, r.Host, r.DisplayName, r.Title, r.Subagent, r.UpdatedAt); err != nil {
			return fmt.Errorf("store: inserting agent_locations: %w", err)
		}
	}
	return nil
}

// LoadAgentLocations reads ALL agent_locations indexed by agent_id
// (status/export; v1.6). It tolerates "1.2" buffers that have not been
// migrated: the table may not exist (verified in sqlite_master, O4) → an
// empty map, never an error.
func (s *Store) LoadAgentLocations(ctx context.Context) (map[string]AgentLocation, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'agent_locations'`).Scan(&n); err != nil {
		return nil, fmt.Errorf("store: inspecting sqlite_master: %w", err)
	}
	out := map[string]AgentLocation{}
	if n == 0 {
		return out, nil // unmigrated 1.2 buffer: no locations (honest)
	}
	// 1.6 buffers lack title and 1.7 buffers lack subagent (reader tolerates
	// unmigrated buffers; the writer migrates on open).
	titleExpr, subagentExpr := "COALESCE(title, '')", "COALESCE(subagent, '')"
	hasTitle, hasSubagent := false, false
	crows, cerr := s.db.QueryContext(ctx, `PRAGMA table_info(agent_locations)`)
	if cerr == nil {
		for crows.Next() {
			var cid, notNull, pk int
			var name, typ string
			var dflt sql.NullString
			if crows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) == nil {
				if name == "title" {
					hasTitle = true
				}
				if name == "subagent" {
					hasSubagent = true
				}
			}
		}
		crows.Close()
	}
	if !hasTitle {
		titleExpr = "''"
	}
	if !hasSubagent {
		subagentExpr = "''"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_id, COALESCE(working_directory, ''), host, display_name, `+titleExpr+`, `+subagentExpr+`, updated_at
		FROM agent_locations`)
	if err != nil {
		return nil, fmt.Errorf("store: agent_locations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var l AgentLocation
		if err := rows.Scan(&id, &l.WorkingDirectory, &l.Host, &l.DisplayName, &l.Title, &l.Subagent, &l.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scanning agent_locations: %w", err)
		}
		out[id] = l
	}
	return out, rows.Err()
}

// pruneLocations deletes agent_locations rows without a refresh since the
// cutoff (step (3b) of Compact, §5): a live agent refreshes its row on every
// cycle, so an old row belongs to a dead/pruned agent.
func pruneLocations(tx *sql.Tx, cutoff int64) error {
	if _, err := tx.Exec(`DELETE FROM agent_locations WHERE updated_at < ?`, cutoff); err != nil {
		return fmt.Errorf("store: pruning agent_locations: %w", err)
	}
	return nil
}
