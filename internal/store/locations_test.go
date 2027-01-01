package store

// Tests for agent_locations (§5 v1.6, point 3): LOCAL-ONLY persistence
// (upsert preserves the previous value when a cycle has no data), reads that
// tolerate unmigrated "1.2" buffers, and the writer's light 1.2 → 1.3
// migration.

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestAgentLocationsUpsertPreservesPrevious(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	// Cycle 1: known path.
	if err := s.PersistCycle(ctx,
		[]AgentRow{{AgentID: "opencode:opencode.db:ses_a", Harness: "opencode", FirstSeen: 1, LastSeen: 1}},
		nil, nil, nil, nil, nil,
		AgentLocationRow{
			AgentID:          "opencode:opencode.db:ses_a",
			WorkingDirectory: "C:/Users/dev/mi-proyecto",
			Host:             "host-x",
			DisplayName:      "mi-proyecto ses_a",
			Title:            "Refactoring Main Menu Messaging",
			Subagent:         "Contact Page UI Designer",
			UpdatedAt:        100,
		}); err != nil {
		t.Fatalf("persist locations 1: %v", err)
	}
	// Cycle 2: the parser has no path (no directory in this pass) and the
	// display name is empty → the upsert PRESERVES the location and name.
	if err := s.PersistCycle(ctx, nil, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "opencode:opencode.db:ses_a", Host: "host-x", UpdatedAt: 200}); err != nil {
		t.Fatalf("persist locations 2: %v", err)
	}
	locs, err := s.LoadAgentLocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	loc, ok := locs["opencode:opencode.db:ses_a"]
	if !ok {
		t.Fatal("agent_locations row is absent")
	}
	if loc.WorkingDirectory != "C:/Users/dev/mi-proyecto" {
		t.Errorf("working_directory = %q, want preserved (a cycle without data does not delete it, v1.6)", loc.WorkingDirectory)
	}
	if loc.DisplayName != "mi-proyecto ses_a" {
		t.Errorf("display_name = %q, want preserved", loc.DisplayName)
	}
	if loc.Title != "Refactoring Main Menu Messaging" {
		t.Errorf("title = %q, want preserved (v1.7)", loc.Title)
	}
	if loc.Subagent != "Contact Page UI Designer" {
		t.Errorf("subagent = %q, want preserved (v1.8)", loc.Subagent)
	}
	if loc.UpdatedAt != 200 {
		t.Errorf("updated_at = %d, want 200 (the heartbeat is refreshed)", loc.UpdatedAt)
	}
	if loc.Host != "host-x" {
		t.Errorf("host = %q, want host-x", loc.Host)
	}
}

func TestAgentLocationsWithoutHostRejected(t *testing.T) {
	s := openWriter(t)
	err := s.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "a", UpdatedAt: 1})
	if err == nil {
		t.Fatal("row without host accepted (v1.6: agent_locations host is NOT NULL)")
	}
}

func TestAgentLocationsReadsUnmigratedBuffer(t *testing.T) {
	// Simulate a "1.2" buffer: old DDL (without agent_locations) + version
	// 1.2.
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "buffer.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	oldDDL := `
	CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
	CREATE TABLE agents (agent_id TEXT PRIMARY KEY, harness TEXT NOT NULL, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL);
	INSERT INTO meta (key, value) VALUES ('schema_version', '1.2');`
	if _, err := db.Exec(oldDDL); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// READER: tolerates 1.2 and returns an empty map without error
	// (LoadAgentLocations).
	rd, err := Open(dbPath, ModeReadOnly)
	if err != nil {
		t.Fatalf("reader over 1.2 buffer: %v", err)
	}
	locs, err := rd.LoadAgentLocations(context.Background())
	if err != nil {
		t.Fatalf("LoadAgentLocations over 1.2 buffer: %v", err)
	}
	if len(locs) != 0 {
		t.Fatalf("locations = %d, want 0 (table absent in 1.2)", len(locs))
	}
	rd.Close()

	// WRITER: the light 1.2 → 1.3 migration creates agent_locations and
	// advances the version; no previous data is touched.
	wr, err := Open(dbPath, ModeWriter)
	if err != nil {
		t.Fatalf("writer migration over 1.2 buffer: %v", err)
	}
	defer wr.Close()
	var v string
	if err := wr.DB().QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Fatalf("schema_version after migration = %q, want %q", v, SchemaVersion)
	}
	var n int
	if err := wr.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'agent_locations'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("agent_locations is absent after the 1.2 → 1.3 migration (§5 v1.6)")
	}
	if err := wr.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "opencode:opencode.db:ses_b", WorkingDirectory: "C:/p", Host: "h", DisplayName: "p ses_b", UpdatedAt: 1}); err != nil {
		t.Fatalf("persist locations after migration: %v", err)
	}
}

// TestAgentLocationsMigration16AddsTitle: a 1.6 buffer (agent_locations
// without the v1.7 title column) migrates lazily on writer open; existing
// rows are preserved (title NULL = unknown) and new titles persist. A reader
// on an unmigrated 1.6 buffer also tolerates the missing column.
func TestAgentLocationsMigration16AddsTitle(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "buffer.db")
	// Create a current buffer, then rewind agent_locations to the 1.6 shape.
	wr, err := Open(dbPath, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := wr.PersistCycle(ctx,
		[]AgentRow{{AgentID: "antigravity:u1", Harness: "antigravity", FirstSeen: 1, LastSeen: 1}},
		nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "antigravity:u1", WorkingDirectory: "C:/p", Host: "h", DisplayName: "p 1", UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	wr.Close()
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE agent_locations;
		CREATE TABLE agent_locations (agent_id TEXT PRIMARY KEY, working_directory TEXT, host TEXT NOT NULL, display_name TEXT NOT NULL, updated_at INTEGER NOT NULL);
		INSERT INTO agent_locations (agent_id, working_directory, host, display_name, updated_at) VALUES ('antigravity:u1', 'C:/p', 'h', 'p 1', 1);
		UPDATE meta SET value = '1.6' WHERE key = 'schema_version';`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	// Reader tolerates the unmigrated 1.6 buffer.
	rd, err := Open(dbPath, ModeReadOnly)
	if err != nil {
		t.Fatalf("reader over 1.6 buffer: %v", err)
	}
	locs, err := rd.LoadAgentLocations(ctx)
	if err != nil {
		t.Fatalf("LoadAgentLocations over 1.6 buffer: %v", err)
	}
	if locs["antigravity:u1"].Title != "" || locs["antigravity:u1"].Subagent != "" || locs["antigravity:u1"].DisplayName != "p 1" {
		t.Fatalf("1.6 read = %+v", locs["antigravity:u1"])
	}
	rd.Close()

	// Writer migrates 1.6 → 1.8: adds title AND subagent, keeps the row.
	wr, err = Open(dbPath, ModeWriter)
	if err != nil {
		t.Fatalf("writer migration over 1.6 buffer: %v", err)
	}
	defer wr.Close()
	var v string
	if err := wr.DB().QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil || v != SchemaVersion {
		t.Fatalf("schema_version = %q (err %v), want %q", v, err, SchemaVersion)
	}
	if err := wr.PersistCycle(ctx, nil, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "antigravity:u1", Host: "h", Title: "Real title", Subagent: "Sub Designer", UpdatedAt: 2}); err != nil {
		t.Fatalf("persist title/subagent after 1.6 migration: %v", err)
	}
	locs, err = wr.LoadAgentLocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := locs["antigravity:u1"]; got.Title != "Real title" || got.Subagent != "Sub Designer" || got.DisplayName != "p 1" || got.WorkingDirectory != "C:/p" {
		t.Fatalf("after migration = %+v", got)
	}
}

func TestAgentLocationsPrunedByCompaction(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	now := time.Now()
	// Fresh row (live agent) + old row (pruned agent).
	if err := s.PersistCycle(ctx,
		[]AgentRow{{AgentID: "a:vivo:x", Harness: "h", FirstSeen: 1, LastSeen: 1}},
		nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "a:vivo:x", Host: "h", DisplayName: "vivo:x", UpdatedAt: now.UnixMilli()},
		AgentLocationRow{AgentID: "a:muerto:y", Host: "h", DisplayName: "muerto:y", UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Compact(ctx, now, Retention{RawDays: 7, RollupDays: 365, OutboxDays: 30, AgentIdleDays: 90, MaxRawRows: 200000, DiskCapMB: 200}); err != nil {
		t.Fatalf("compact: %v", err)
	}
	locs, err := s.LoadAgentLocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := locs["a:muerto:y"]; ok {
		t.Fatal("agent_locations row without a refresh survived pruning (v1.6 §5)")
	}
	if _, ok := locs["a:vivo:x"]; !ok {
		t.Fatal("fresh agent_locations row was deleted by mistake")
	}
}

// TestAgentLocationsUpsertPathCaseVariant (Task 7, requirement 4): with the
// v1 identity, the agent_locations key is the agent_id — upserting the SAME
// session with the path in different UPPERCASE/case does not create a second
// row (one session, one location row; the path is DATA, not a key).
func TestAgentLocationsUpsertPathCaseVariant(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:ses_ec7c4bdb8ffeSso5B3edx15gxl"
	agentRow := func() AgentRow { return AgentRow{AgentID: agent, Harness: "opencode", FirstSeen: 1, LastSeen: 1} }
	if err := s.PersistCycle(ctx, []AgentRow{agentRow()}, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: agent, WorkingDirectory: "C:/Users/Casa/Documents/Terapp", Host: "host-x", DisplayName: "Terapp 15gxl", UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.PersistCycle(ctx, []AgentRow{agentRow()}, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: agent, WorkingDirectory: "c:/users/casa/documents/TERAPP", Host: "host-x", DisplayName: "Terapp 15gxl", UpdatedAt: 2}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM agent_locations WHERE agent_id = ?`, agent).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("agent_locations rows for the same session = %d, want 1 (upsert by agent_id, I5)", n)
	}
}
