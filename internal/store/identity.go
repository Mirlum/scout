// Identity-contract migration (Task 7, §5 I4): 1.2/1.3 buffers with legacy
// rows 'harness:<safe-source>:<native-id>' → v1 composition
// 'harness:<native-id>' (meta.identity_version = 1).
//
// Migration rules (I4, LOSING SAMPLES IS FORBIDDEN — asserted by tests):
//
//   - The SAME native session under different sources (the real latent case:
//     the safe source varied with the path) becomes ONE row: the oldest
//     first_seen and most recent last_seen are preserved, and version/
//     project_hash/parent_agent_id are filled from the first non-empty value
//     (canonical row: first_seen is oldest; deterministic tiebreak by the
//     lower agent_id).
//   - samples, samples_rollup (buckets SUMMED when merged), agent_locations,
//     commands, and sync_outbox payloads are REASSIGNED to the canonical
//     agent_id; parent_agent_id in ALL rows is rewritten using the map.
//   - cursors is NOT touched: its key is the safe source (C4), not the
//     identity.
//   - Everything runs in ONE writer transaction: it either migrates fully or
//     touches nothing.
package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// parseLegacyAgentID decomposes a legacy agent_id
// 'harness:<safe-source>:<native-id>'. The safe source (hex hash / .db name
// / JSONL relative path) NEVER contains ':' and neither does the native id
// (composite subagent ids use '/'): the FIRST ':' separates the harness and
// the LAST separates the source. An id with fewer than two ':' already uses
// the new composition (legacy = false, returned intact).
func parseLegacyAgentID(id string) (harness, source, native string, legacy bool) {
	i := strings.IndexByte(id, ':')
	if i < 0 {
		return id, "", "", false
	}
	harness = id[:i]
	rest := id[i+1:]
	j := strings.LastIndexByte(rest, ':')
	if j < 0 {
		return id, "", "", false // new composition: harness:<native>
	}
	return harness, rest[:j], rest[j+1:], true
}

// nativeFromLegacy composes the v1 native identity id from a legacy row.
// claude-code legacy: source = '<hash>/<uuid>.jsonl' (root) or
// '<hash>/<uuid>/subagents/agent-<x>.jsonl' (subagent) → the subagent's new
// native id is '<uuid>/<x>' (I3: disambiguation by the parent's NATIVE uuid).
// Otherwise, the legacy native id is already the native id (opencode:
// ses_…; claude-code roots: session-uuid).
func nativeFromLegacy(harness, source, native string) string {
	if i := strings.Index(source, "/subagents/"); i >= 0 {
		segments := strings.SplitN(source, "/", 3) // hash | uuid | subagents/…
		if len(segments) >= 2 && strings.TrimSpace(segments[1]) != "" {
			return segments[1] + "/" + native
		}
	}
	return native
}

// agentRow is an agents row read for migration (§5).
type agentRow struct {
	AgentID       string
	Harness       string
	Version       string
	ProjectHash   string
	ParentAgentID string
	FirstSeen     int64
	LastSeen      int64
}

// selAgentCols constructs the projection of agents' OPTIONAL columns according
// to what the database actually has (introspection O4/C1: 1.2 buffers without
// version/project_hash/parent_agent_id — NEVER fixed DDL). The projection
// ALWAYS returns 3 values (empty if a column does not exist).
func selAgentCols(tx *sql.Tx) string {
	hasColumn := map[string]bool{}
	crows, err := tx.Query(`PRAGMA table_info(agents)`)
	if err != nil {
		return `'', '', ''` // fail-open for optional columns: empty
	}
	defer crows.Close()
	for crows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if crows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) == nil {
			hasColumn[name] = true
		}
	}
	coalesce := func(col string) string {
		if hasColumn[col] {
			return `COALESCE(` + col + `, '')`
		}
		return `''`
	}
	return coalesce("version") + `, ` + coalesce("project_hash") + `, ` + coalesce("parent_agent_id")
}

// mergeAgentRows merges N legacy rows for the SAME native agent: canonical =
// the one with the oldest first_seen (tiebreak: lower agent_id —
// deterministic); the time extremes win (I4), and optional fields are filled
// from the first non-empty value (canonical first, then the rest in
// deterministic agent_id order).
func mergeAgentRows(rows []agentRow) agentRow {
	best := 0
	for i := range rows {
		if rows[i].FirstSeen < rows[best].FirstSeen ||
			(rows[i].FirstSeen == rows[best].FirstSeen && rows[i].AgentID < rows[best].AgentID) {
			best = i
		}
	}
	orderedRows := []agentRow{rows[best]}
	orderedRows = append(orderedRows, rows[:best]...)
	orderedRows = append(orderedRows, rows[best+1:]...)
	// Deterministic order for the remainder (by agent_id).
	for i := 1; i < len(orderedRows); i++ {
		for j := i + 1; j < len(orderedRows); j++ {
			if orderedRows[j].AgentID < orderedRows[i].AgentID {
				orderedRows[i], orderedRows[j] = orderedRows[j], orderedRows[i]
			}
		}
	}
	out := orderedRows[0]
	out.FirstSeen, out.LastSeen = orderedRows[0].FirstSeen, orderedRows[0].LastSeen
	for i := range orderedRows {
		if orderedRows[i].FirstSeen < out.FirstSeen {
			out.FirstSeen = orderedRows[i].FirstSeen
		}
		if orderedRows[i].LastSeen > out.LastSeen {
			out.LastSeen = orderedRows[i].LastSeen
		}
	}
	firstNonEmpty := func(get func(agentRow) string) string {
		for _, row := range orderedRows {
			if v := get(row); strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	out.Version = firstNonEmpty(func(row agentRow) string { return row.Version })
	out.ProjectHash = firstNonEmpty(func(row agentRow) string { return row.ProjectHash })
	// parent_agent_id: the first non-empty value; if it points to a legacy id
	// in the same map, step (6) of migrateIdentity re-keys it.
	out.ParentAgentID = firstNonEmpty(func(row agentRow) string { return row.ParentAgentID })
	return out
}

// migrateIdentity re-keys the agents rows to the v1 composition
// (Task 7/I4). It returns how many DUPLICATE rows disappeared through merging
// (legacy rows − distinct native agents). It is idempotent: an already
// migrated (or new) buffer has no legacy rows and does nothing.
func migrateIdentity(db *sql.DB) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: beginning identity migration: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // the explicit Commit/Rollback decides

	rows, err := tx.Query(`SELECT agent_id, harness, ` + selAgentCols(tx) + `, first_seen, last_seen FROM agents`)
	if err != nil {
		return 0, fmt.Errorf("store: reading agents for identity migration: %w", err)
	}
	var legacy []agentRow
	// Rows already use the v1 composition. A mixed buffer should not contain one,
	// but its value is still respected.
	var newRows []agentRow
	for rows.Next() {
		var row agentRow
		if err := rows.Scan(&row.AgentID, &row.Harness, &row.Version, &row.ProjectHash, &row.ParentAgentID, &row.FirstSeen, &row.LastSeen); err != nil {
			rows.Close()
			return 0, fmt.Errorf("store: scanning agents for identity migration: %w", err)
		}
		_, _, _, isLegacy := parseLegacyAgentID(row.AgentID)
		if isLegacy {
			legacy = append(legacy, row)
		} else {
			newRows = append(newRows, row)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: iterating agents for identity migration: %w", err)
	}
	if len(legacy) == 0 {
		return 0, nil // nothing to re-key
	}

	// Legacy→v1 map and grouping by new id.
	newMap := map[string]string{}    // legacy agent_id → v1 agent_id
	byNew := map[string][]agentRow{} // v1 id → legacy rows that produce it
	newOrder := []string{}           // deterministic insertion order
	for _, row := range legacy {
		h, source, native, _ := parseLegacyAgentID(row.AgentID)
		newID := h + ":" + nativeFromLegacy(h, source, native)
		if _, ok := byNew[newID]; !ok {
			newOrder = append(newOrder, newID)
		}
		byNew[newID] = append(byNew[newID], row)
		newMap[row.AgentID] = newID
	}

	// (1) Insert the merged v1 rows BEFORE moving references (FK:
	// samples/rollup reference agents.agent_id, foreign_keys ON).
	for _, newID := range newOrder {
		row := mergeAgentRows(byNew[newID])
		// The merged row's parent is translated ON THE FLY if it was also
		// legacy in the same map (the rest remain and step (6) fixes them).
		if parent, ok := newMap[row.ParentAgentID]; ok {
			row.ParentAgentID = parent
		}
		if _, err := tx.Exec(`INSERT INTO agents
			(agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen)
			VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?)
			ON CONFLICT(agent_id) DO UPDATE SET
				version = CASE WHEN excluded.version IS NOT NULL THEN excluded.version ELSE agents.version END,
				project_hash = CASE WHEN excluded.project_hash IS NOT NULL THEN excluded.project_hash ELSE agents.project_hash END,
				parent_agent_id = CASE WHEN excluded.parent_agent_id IS NOT NULL THEN excluded.parent_agent_id ELSE agents.parent_agent_id END,
				first_seen = min(agents.first_seen, excluded.first_seen),
				last_seen = max(agents.last_seen, excluded.last_seen)`,
			newID, row.Harness, row.Version, row.ProjectHash, row.ParentAgentID, row.FirstSeen, row.LastSeen); err != nil {
			return 0, fmt.Errorf("store: inserting v1 agent %s: %w", newID, err)
		}
	}

	// (2) Samples: complete reassignment (a sample is NEVER deleted).
	for _, newID := range newOrder {
		for _, row := range byNew[newID] {
			oldID := row.AgentID
			if oldID == newID {
				continue
			}
			if _, err := tx.Exec(`UPDATE samples SET agent_id = ? WHERE agent_id = ?`, newID, oldID); err != nil {
				return 0, fmt.Errorf("store: reassigning samples from %s: %w", oldID, err)
			}
		}
	}

	// (3) Rollup: buckets from merged rows are SUMMED (I4: no consumption is
	// lost) with the SAME live-upsert severity semantics.
	if err := mergeRollup(tx, newOrder, byNew); err != nil {
		return 0, err
	}

	// (4) agent_locations: ONE row per agent (canonical + gap filling).
	if err := mergeLocations(tx, newOrder, byNew); err != nil {
		return 0, err
	}

	// (5) commands (reserved and empty in milestone 1; included for contract
	// completeness).
	for _, newID := range newOrder {
		for _, row := range byNew[newID] {
			oldID := row.AgentID
			if oldID == newID {
				continue
			}
			if _, err := tx.Exec(`UPDATE commands SET agent_id = ? WHERE agent_id = ?`, newID, oldID); err != nil {
				return 0, fmt.Errorf("store: reassigning commands from %s: %w", oldID, err)
			}
		}
	}

	// (6) parent_agent_id in ALL rows (migrated and new) that pointed to a
	// legacy id.
	for _, newID := range newOrder {
		for _, row := range byNew[newID] {
			oldID := row.AgentID
			if oldID == newID {
				continue
			}
			if _, err := tx.Exec(`UPDATE agents SET parent_agent_id = ? WHERE parent_agent_id = ?`, newID, oldID); err != nil {
				return 0, fmt.Errorf("store: re-keying parent_agent_id from %s: %w", oldID, err)
			}
		}
	}

	// (7) sync_outbox: payloads (the sample's JSON, §5) travel with the
	// agent_id — the exact value '"agent_id":"<legacy>"' is rewritten so the
	// future push (§11) uses the current composition. In Go (deterministic):
	// exact replacement of the field value, without touching anything else
	// in the payload.
	for _, newID := range newOrder {
		for _, row := range byNew[newID] {
			oldID := row.AgentID
			if oldID == newID {
				continue
			}
			oldJSON := `"agent_id":"` + oldID + `"`
			newJSON := `"agent_id":"` + newID + `"`
			rows, err := tx.Query(`SELECT sync_seq, payload FROM sync_outbox WHERE payload LIKE ?`, `%`+oldJSON+`%`)
			if err != nil {
				return 0, fmt.Errorf("store: reading outbox payloads for %s: %w", oldID, err)
			}
			var affectedSeqs []int64
			for rows.Next() {
				var seq int64
				var p string
				if err := rows.Scan(&seq, &p); err != nil {
					rows.Close()
					return 0, fmt.Errorf("store: scanning payload for %s: %w", oldID, err)
				}
				if !strings.Contains(p, oldJSON) {
					continue
				}
				affectedSeqs = append(affectedSeqs, seq)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return 0, fmt.Errorf("store: iterating payloads for %s: %w", oldID, err)
			}
			for _, seq := range affectedSeqs {
				if _, err := tx.Exec(`UPDATE sync_outbox SET payload = replace(payload, ?, ?) WHERE sync_seq = ?`,
					oldJSON, newJSON, seq); err != nil {
					return 0, fmt.Errorf("store: re-keying payload seq=%d for %s: %w", seq, oldID, err)
				}
			}
		}
	}

	// (8) Delete the legacy rows now free of references.
	for _, newID := range newOrder {
		for _, row := range byNew[newID] {
			if _, err := tx.Exec(`DELETE FROM agents WHERE agent_id = ?`, row.AgentID); err != nil {
				return 0, fmt.Errorf("store: deleting legacy agent %s: %w", row.AgentID, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: committing identity migration: %w", err)
	}
	return len(legacy) - len(newOrder), nil
}

// mergeRollup moves samples_rollup buckets from legacy ids to the v1 id while
// SUMMING tokens/samples and taking the maximum severity (the same CASE as
// the live upsert: OK < WARNING < CRITICAL; UNKNOWN does not raise the
// maximum, §5).
func mergeRollup(tx *sql.Tx, newOrder []string, byNew map[string][]agentRow) error {
	for _, newID := range newOrder {
		for _, row := range byNew[newID] {
			oldID := row.AgentID
			if oldID == newID {
				continue
			}
			rows, err := tx.Query(`SELECT bucket_start, tokens_in, tokens_out, cost_usd, max_estado, samples
			FROM samples_rollup WHERE agent_id = ?`, oldID)
			if err != nil {
				return fmt.Errorf("store: reading rollup for %s: %w", oldID, err)
			}
			type bucket struct {
				in, out, samples int64
				cost             float64
				hasCost          bool
				state            string
			}
			byBucket := map[int64]*bucket{}
			order := []int64{}
			for rows.Next() {
				var bs, tin, tout, n int64
				var cost sql.NullFloat64
				var state string
				if err := rows.Scan(&bs, &tin, &tout, &cost, &state, &n); err != nil {
					rows.Close()
					return fmt.Errorf("store: scanning rollup for %s: %w", oldID, err)
				}
				b, ok := byBucket[bs]
				if !ok {
					b = &bucket{}
					byBucket[bs] = b
					order = append(order, bs)
				}
				b.in += tin
				b.out += tout
				b.samples += n
				if cost.Valid {
					b.cost += cost.Float64
					b.hasCost = true
				}
				if b.state == "" || severity(state) > severity(b.state) {
					b.state = state
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return fmt.Errorf("store: iterating rollup for %s: %w", oldID, err)
			}
			if len(order) == 0 {
				continue
			}
			for _, bs := range order {
				b := byBucket[bs]
				var cost any
				if b.hasCost {
					cost = b.cost
				}
				// The already aggregated severity travels as excluded: the
				// upsert compares it with the existing v1 row (same bucket).
				// The excluded severity travels as a NUMBER (the
				// same table as the live upsert: OK < WARNING < CRITICAL;
				// UNKNOWN does not raise it).
				if _, err := tx.Exec(`INSERT INTO samples_rollup
				(bucket_start, agent_id, tokens_in, tokens_out, cost_usd, max_estado, samples)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(bucket_start, agent_id) DO UPDATE SET
					tokens_in = tokens_in + excluded.tokens_in,
					tokens_out = tokens_out + excluded.tokens_out,
					cost_usd = CASE
						WHEN excluded.cost_usd IS NULL THEN samples_rollup.cost_usd
						ELSE COALESCE(samples_rollup.cost_usd, 0) + excluded.cost_usd END,
					max_estado = CASE
						WHEN ? > (CASE samples_rollup.max_estado WHEN 'WARNING' THEN 1 WHEN 'CRITICAL' THEN 2 ELSE 0 END)
							THEN excluded.max_estado
						ELSE samples_rollup.max_estado END,
					samples = samples + excluded.samples`,
					bs, newID, b.in, b.out, cost, b.state, b.samples, severity(b.state)); err != nil {
					return fmt.Errorf("store: merging rollup bucket=%d for %s: %w", bs, oldID, err)
				}
			}
			if _, err := tx.Exec(`DELETE FROM samples_rollup WHERE agent_id = ?`, oldID); err != nil {
				return fmt.Errorf("store: deleting rollup for %s: %w", oldID, err)
			}
		}
	}
	return nil
}

// severity orders states for max_estado (OK < WARNING < CRITICAL; UNKNOWN
// does not compete — §5/C5: "UNKNOWN is counted separately").
func severity(e string) int {
	switch e {
	case "WARNING":
		return 1
	case "CRITICAL":
		return 2
	default:
		return 0
	}
}

// mergeLocations reassigns agent_locations to the v1 id: ONE row per agent
// (I4) — canonical + gap filling (working_directory/display_name/host from
// the first non-empty value, maximum updated_at).
func mergeLocations(tx *sql.Tx, newOrder []string, byNew map[string][]agentRow) error {
	for _, newID := range newOrder {
		rows := byNew[newID]
		// This agent's legacy rows, in deterministic order.
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.AgentID)
		}
		for i := 0; i < len(ids); i++ {
			for j := i + 1; j < len(ids); j++ {
				if ids[j] < ids[i] {
					ids[i], ids[j] = ids[j], ids[i]
				}
			}
		}
		var wd, host, display sql.NullString
		var updated int64
		for _, id := range ids {
			var w, h, d sql.NullString
			var u int64
			if err := tx.QueryRow(`SELECT working_directory, host, display_name, updated_at
				FROM agent_locations WHERE agent_id = ?`, id).Scan(&w, &h, &d, &u); err != nil {
				if err == sql.ErrNoRows {
					continue
				}
				return fmt.Errorf("store: reading location for %s: %w", id, err)
			}
			if !wd.Valid && w.Valid && strings.TrimSpace(w.String) != "" {
				wd = w
			}
			if !host.Valid && h.Valid && strings.TrimSpace(h.String) != "" {
				host = h
			}
			if !display.Valid && d.Valid && strings.TrimSpace(d.String) != "" {
				display = d
			}
			if u > updated {
				updated = u
			}
			if _, err := tx.Exec(`DELETE FROM agent_locations WHERE agent_id = ?`, id); err != nil {
				return fmt.Errorf("store: deleting location for %s: %w", id, err)
			}
		}
		if !host.Valid || strings.TrimSpace(host.String) == "" {
			continue // no row to move (host NOT NULL, §5)
		}
		if _, err := tx.Exec(`INSERT INTO agent_locations
			(agent_id, working_directory, host, display_name, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(agent_id) DO UPDATE SET
				working_directory = COALESCE(NULLIF(excluded.working_directory, ''), agent_locations.working_directory),
				host = excluded.host,
				display_name = COALESCE(NULLIF(excluded.display_name, ''), agent_locations.display_name),
				updated_at = max(agent_locations.updated_at, excluded.updated_at)`,
			newID, wd, host, display, updated); err != nil {
			return fmt.Errorf("store: inserting v1 location for %s: %w", newID, err)
		}
	}
	return nil
}
