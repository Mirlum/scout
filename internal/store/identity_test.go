// Tests for the identity-contract migration (Task 7, §5 I4):
// 1.3/1.2 → 1.4 re-keys 'harness:<safe-source>:<native>' →
// 'harness:<native>' by MERGING duplicates WITHOUT losing samples.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
)

// legacyBuffer creates a buffer with the SAME shape as the real 1.3 (current
// DDL + schema_version 1.3) and seeds legacy rows: the task scenario — TWO
// agent_ids that differ ONLY by the safe source, for the SAME native session
// (the owner's 'Terapp 15gxl') — plus a clean agent, a child with a legacy
// parent, rollup in both sources of the duplicate, locations in both, and
// outbox payloads in both.
func legacyBuffer(t *testing.T, path string) (dupOld1, dupOld2, clean, child, parent string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO meta (key, value) VALUES ('schema_version', '1.3')`); err != nil {
		t.Fatal(err)
	}

	// The duplicate: SAME native session, two different safe sources (for
	// example, Windows path separators/case in the slug).
	dupOld1 = "opencode:opencode.db:ses_ec7c4bdb8ffeSso5B3edx15gxl"
	// Source variant (a different hash in reality).
	dupOld2 = "opencode:OPENCODE.DB:ses_ec7c4bdb8ffeSso5B3edx15gxl"
	parent = "opencode:opencode.db:ses_df7f6c963ffep99iUQtlQgUBFK"
	child = "opencode:opencode.db:ses_df7f2a28cffeYWSaj7oHcTe6SM"
	clean = "claude-code:" + keyHashTest + "/a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl:a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d"

	seed := func(id, parentID string, fs, ls int64, ver, ph string) {
		if _, err := db.Exec(`INSERT INTO agents (agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen)
			VALUES (?, 'opencode', ?, ?, NULLIF(?, ''), ?, ?)`, id, ver, ph, parentID, fs, ls); err != nil {
			t.Fatal(err)
		}
	}
	// The canonical row is dupOld1 (oldest first_seen); dupOld2 is the later
	// duplicate with a more recent last_seen and data that the canonical row
	// lacks (project_hash).
	seed(dupOld1, "", 1000, 2000, "2.4.3", "")
	seed(dupOld2, "", 1500, 3000, "", "projecthash-terapp")
	seed(clean, "", 500, 900, "2.1.5", "ph-cc")
	seed(parent, "", 100, 4000, "", "")
	seed(child, parent, 200, 4000, "", "")

	seedSample := func(id string, ts, tokens int64, attrs string) {
		if _, err := db.Exec(`INSERT INTO samples (agent_id, ts, tokens, estado, confidence, attrs)
			VALUES (?, ?, ?, 'OK', 'measured', ?)`, id, ts, tokens, attrs); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at)
			VALUES (?, 'sample', ?, ?)`, ts, fmt.Sprintf(`{"agent_id":%q,"ts":%d,"estado":"OK"}`, id, ts), ts); err != nil {
			t.Fatal(err)
		}
	}
	// Samples in BOTH duplicate rows (none are lost).
	seedSample(dupOld1, 1100, 10, `{"tokens_input":10}`)
	seedSample(dupOld1, 2100, 20, `{"tokens_input":20}`)
	seedSample(dupOld2, 3100, 30, `{"tokens_input":30}`)

	seedRollup := func(id string, bucket, tin, tout int64, state string, n int) {
		if _, err := db.Exec(`INSERT INTO samples_rollup (bucket_start, agent_id, tokens_in, tokens_out, max_estado, samples)
			VALUES (?, ?, ?, ?, ?, ?)`, bucket, id, tin, tout, state, n); err != nil {
			t.Fatal(err)
		}
	}
	seedRollup(dupOld1, 1000, 100, 5, "OK", 2)
	// Same bucket: summed when merged.
	seedRollup(dupOld2, 1000, 200, 7, "WARNING", 3)
	seedRollup(dupOld2, 2000, 50, 0, "OK", 1)

	seedLocation := func(id string, wd, display string, up int64) {
		if _, err := db.Exec(`INSERT INTO agent_locations (agent_id, working_directory, host, display_name, updated_at)
			VALUES (?, ?, 'host-x', ?, ?)`, id, wd, display, up); err != nil {
			t.Fatal(err)
		}
	}
	seedLocation(dupOld1, "C:/Users/Casa/Documents/Terapp", "Terapp 15gxl", 100)
	// More recent heartbeat.
	seedLocation(dupOld2, "C:/Users/Casa/Documents/Terapp", "Terapp 15gxl", 300)

	return dupOld1, dupOld2, clean, child, parent
}

// keyHashTest is the legacy source prefix for the claude-code row (the hash
// is opaque in the migration — only the uuid segment matters).
const keyHashTest = "aabbccddeeff00112233445566778899"

func assertCount(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIdentityMigrationMergesWithoutLosingSamples(t *testing.T) {
	path := t.TempDir() + "/buffer.db"
	dupOld1, dupOld2, _, _, _ := legacyBuffer(t, path)

	st, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatalf("opening legacy 1.3 buffer: %v", err)
	}
	defer st.Close()
	db := st.DB()

	// Version and contract.
	var v string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil || v != SchemaVersion {
		t.Fatalf("schema_version = %q (err %v), want %q", v, err, SchemaVersion)
	}
	var iv string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='identity_version'`).Scan(&iv); err != nil || iv != "1" {
		t.Fatalf("identity_version = %q (err %v), want 1", iv, err)
	}
	var migrated string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='identity_migrated'`).Scan(&migrated); err != nil || migrated != "1" {
		t.Fatalf("identity_migrated = %q (err %v), want 1 (one row merged)", migrated, err)
	}

	// The duplicate agent is now ONE row with the v1 composition.
	newID := "opencode:ses_ec7c4bdb8ffeSso5B3edx15gxl"
	if n := assertCount(t, db, `SELECT count(*) FROM agents WHERE agent_id = ?`, newID); n != 1 {
		t.Fatalf("rows for the native agent = %d, want 1 (one session, one row, I2)", n)
	}
	if n := assertCount(t, db, `SELECT count(*) FROM agents`); n != 4 {
		t.Fatalf("total agents = %d, want 4 (5 legacy rows − 1 merged)", n)
	}
	for _, oldID := range []string{dupOld1, dupOld2} {
		if n := assertCount(t, db, `SELECT count(*) FROM agents WHERE agent_id = ?`, oldID); n != 0 {
			t.Fatalf("legacy row %q survived the migration", oldID)
		}
	}

	// Merge: minimum first_seen, maximum last_seen, gaps filled.
	var fs, ls int64
	var ver, ph sql.NullString
	if err := db.QueryRow(`SELECT first_seen, last_seen, version, project_hash FROM agents WHERE agent_id = ?`, newID).
		Scan(&fs, &ls, &ver, &ph); err != nil {
		t.Fatal(err)
	}
	if fs != 1000 || ls != 3000 {
		t.Fatalf("first_seen/last_seen = %d/%d, want 1000/3000 (extremes preserved, I4)", fs, ls)
	}
	if ver.String != "2.4.3" || ph.String != "projecthash-terapp" {
		t.Fatalf("version=%q project_hash=%q, want non-empty data from BOTH rows", ver.String, ph.String)
	}

	// SAMPLES: zero losses — 3 before, 3 after, all under the v1 id.
	if n := assertCount(t, db, `SELECT count(*) FROM samples`); n != 3 {
		t.Fatalf("samples after migration = %d, want 3 (LOSING samples is FORBIDDEN, I4)", n)
	}
	if n := assertCount(t, db, `SELECT count(*) FROM samples WHERE agent_id = ?`, newID); n != 3 {
		t.Fatalf("reassigned samples = %d, want 3", n)
	}

	// Rollup: buckets SUMMED in the same bucket; maximum state WARNING.
	var tin, tout, nsamp int64
	var state string
	if err := db.QueryRow(`SELECT tokens_in, tokens_out, samples, max_estado FROM samples_rollup
		WHERE agent_id = ? AND bucket_start = 1000`, newID).Scan(&tin, &tout, &nsamp, &state); err != nil {
		t.Fatal(err)
	}
	if tin != 300 || tout != 12 || nsamp != 5 {
		t.Fatalf("merged rollup = %d/%d x%d, want 300/12 x5 (buckets summed, I4)", tin, tout, nsamp)
	}
	if state != "WARNING" {
		t.Fatalf("merged max_estado = %q, want WARNING (maximum severity)", state)
	}
	// Bucket 2000 has ONLY legacy severity-0 rows ('OK'): the aggregate's
	// initially empty state yields to the first available one — without the
	// fix, max_estado would remain '' (severity('OK') > severity('') is
	// 0 > 0, false) and a later 'OK' delta could never repair it (0 > 0 is
	// false in the live upsert's CASE).
	if err := db.QueryRow(`SELECT max_estado, samples FROM samples_rollup
		WHERE agent_id = ? AND bucket_start = 2000`, newID).Scan(&state, &nsamp); err != nil {
		t.Fatal(err)
	}
	if state != "OK" || nsamp != 1 {
		t.Fatalf("rollup for bucket 2000 = %q x%d, want OK x1 (severity 0: empty yields to the first available)", state, nsamp)
	}
	if n := assertCount(t, db, `SELECT count(*) FROM samples_rollup WHERE agent_id = ?`, newID); n != 2 {
		t.Fatalf("agent buckets = %d, want 2", n)
	}

	// agent_locations: ONE row, most recent heartbeat, path/display preserved.
	if n := assertCount(t, db, `SELECT count(*) FROM agent_locations WHERE agent_id = ?`, newID); n != 1 {
		t.Fatalf("locations = %d, want 1", n)
	}
	var wd, display string
	var up int64
	if err := db.QueryRow(`SELECT working_directory, display_name, updated_at FROM agent_locations WHERE agent_id = ?`, newID).
		Scan(&wd, &display, &up); err != nil {
		t.Fatal(err)
	}
	if wd != "C:/Users/Casa/Documents/Terapp" || display != "Terapp 15gxl" || up != 300 {
		t.Fatalf("location = %q/%q@%d, want path+name with maximum updated_at 300", wd, display, up)
	}

	// Outbox: payloads re-keyed (the future push §11 uses the v1 composition).
	rows, err := db.Query(`SELECT payload FROM sync_outbox ORDER BY sync_seq`)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int{}
	for rows.Next() {
		var p string
		rows.Scan(&p)
		var obj struct {
			AgentID string `json:"agent_id"`
		}
		if err := json.Unmarshal([]byte(p), &obj); err != nil {
			t.Fatalf("invalid payload after migration: %v (%s)", err, p)
		}
		ids[obj.AgentID]++
	}
	rows.Close()
	if ids[newID] != 3 || len(ids) != 1 {
		t.Fatalf("outbox payloads = %v, want only %q x3", ids, newID)
	}

	// The child's parent_agent_id is rewritten to the parent's v1 composition.
	var parent sql.NullString
	if err := db.QueryRow(`SELECT parent_agent_id FROM agents WHERE agent_id = ?`,
		"opencode:ses_df7f2a28cffeYWSaj7oHcTe6SM").Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if !parent.Valid || parent.String != "opencode:ses_df7f6c963ffep99iUQtlQgUBFK" {
		t.Fatalf("child parent_agent_id = %v, want the parent's v1 id", parent)
	}

	// The clean agent (not duplicated) is also re-keyed (its source traveled).
	if n := assertCount(t, db, `SELECT count(*) FROM agents WHERE agent_id = ?`,
		"claude-code:a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d"); n != 1 {
		t.Fatalf("re-keyed claude-code agent = %d, want 1", n)
	}

	// cursors untouched (the safe source remains ITS key, C4).
	if n := assertCount(t, db, `SELECT count(*) FROM cursors`); n != 0 {
		t.Fatalf("cursors touched by migration: %d rows, want 0 seeded (they are not touched)", n)
	}
}

// TestIdentityNewBufferI6: a NEW buffer (without a migration) already
// declares the identity contract — meta.identity_version also exists outside
// the migration (I6).
func TestIdentityNewBufferI6(t *testing.T) {
	path := t.TempDir() + "/buffer.db"
	st, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, k := range []string{"schema_version", "identity_version"} {
		var v string
		if err := st.DB().QueryRow(`SELECT value FROM meta WHERE key = ?`, k).Scan(&v); err != nil {
			t.Fatalf("new buffer without meta.%s: %v (I6: the key also exists outside the migration)", k, err)
		}
		if k == "identity_version" && v != "1" {
			t.Fatalf("meta.identity_version = %q, want 1", v)
		}
	}
}

// TestIdentityMigrationIdempotent: reopening (or migrating twice) an
// already-1.4 buffer does not merge anything again or change the counter.
func TestIdentityMigrationIdempotent(t *testing.T) {
	path := t.TempDir() + "/buffer.db"
	legacyBuffer(t, path)
	st, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if n := assertCount(t, st.DB(), `SELECT count(*) FROM agents`); n != 4 {
		t.Fatalf("agents after the first migration = %d, want 4", n)
	}
	st.Close()

	// Second open: migration is a no-op (no legacy rows).
	st2, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if n := assertCount(t, st2.DB(), `SELECT count(*) FROM agents`); n != 4 {
		t.Fatalf("agents after the second open = %d, want 4 (idempotent)", n)
	}
	var migrated string
	if err := st2.DB().QueryRow(`SELECT value FROM meta WHERE key='identity_migrated'`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if migrated != "1" {
		t.Fatalf("identity_migrated = %q, want 1 unchanged (the second open merges nothing)", migrated)
	}
}

// TestIdentityMigrationClaudeCodeSubagent: the subagent's legacy id
// 'claude-code:<hash>/<uuid>/subagents/agent-<x>.jsonl:<x>' is re-keyed to
// 'claude-code:<uuid>/<x>' (I3: the parent's uuid is NATIVE).
func TestIdentityMigrationClaudeCodeSubagent(t *testing.T) {
	path := t.TempDir() + "/buffer.db"
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO meta (key, value) VALUES ('schema_version', '1.3')`); err != nil {
		t.Fatal(err)
	}
	legacySub := "claude-code:" + keyHashTest + "/c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a/subagents/agent-2c8e4d55.jsonl:2c8e4d55"
	legacyRoot := "claude-code:" + keyHashTest + "/c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a.jsonl:c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a"
	for _, id := range []string{legacyRoot, legacySub} {
		if _, err := db.Exec(`INSERT INTO agents (agent_id, harness, first_seen, last_seen) VALUES (?, 'claude-code', 1, 2)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE agents SET parent_agent_id = ? WHERE agent_id = ?`, legacyRoot, legacySub); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	root := "claude-code:c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a"
	sub := "claude-code:c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a/2c8e4d55"
	if n := assertCount(t, st.DB(), `SELECT count(*) FROM agents WHERE agent_id = ?`, sub); n != 1 {
		t.Fatalf("re-keyed subagent rows for %q = %d, want 1", sub, n)
	}
	var parent sql.NullString
	if err := st.DB().QueryRow(`SELECT parent_agent_id FROM agents WHERE agent_id = ?`, sub).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if !parent.Valid || parent.String != root {
		t.Fatalf("subagent parent = %v, want %q (H2 link preserved)", parent, root)
	}
}
