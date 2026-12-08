package store

// agent_locations (§5 v1.6, punto 3): persistencia LOCAL-ONLY (upsert que
// conserva lo previo ante un ciclo sin dato), lectura tolerante a buffers
// "1.2" sin migrar y migración ligera 1.2 → 1.3 del escritor.

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestAgentLocationsUpsertConservaPrevio(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	// Ciclo 1: ruta conocida.
	if err := s.PersistCycle(ctx,
		[]AgentRow{{AgentID: "opencode:opencode.db:ses_a", Harness: "opencode", FirstSeen: 1, LastSeen: 1}},
		nil, nil, nil, nil, nil,
		AgentLocationRow{
			AgentID:          "opencode:opencode.db:ses_a",
			WorkingDirectory: "C:/Users/dev/mi-proyecto",
			Host:             "host-x",
			DisplayName:      "mi-proyecto ses_a",
			UpdatedAt:        100,
		}); err != nil {
		t.Fatalf("persist locations 1: %v", err)
	}
	// Ciclo 2: el parser no trae ruta (sin directory en esta pasada) y
	// display_name vacío → el upsert CONSERVA la ubicación y el nombre.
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
		t.Fatal("fila de agent_locations ausente")
	}
	if loc.WorkingDirectory != "C:/Users/dev/mi-proyecto" {
		t.Errorf("working_directory = %q, want conservado (un ciclo sin dato no borra, v1.6)", loc.WorkingDirectory)
	}
	if loc.DisplayName != "mi-proyecto ses_a" {
		t.Errorf("display_name = %q, want conservado", loc.DisplayName)
	}
	if loc.UpdatedAt != 200 {
		t.Errorf("updated_at = %d, want 200 (el latido se refresca)", loc.UpdatedAt)
	}
	if loc.Host != "host-x" {
		t.Errorf("host = %q, want host-x", loc.Host)
	}
}

func TestAgentLocationsSinHostRechazado(t *testing.T) {
	s := openWriter(t)
	err := s.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "a", UpdatedAt: 1})
	if err == nil {
		t.Fatal("fila sin host aceptada (v1.6: host NOT NULL de agent_locations)")
	}
}

func TestAgentLocationsLecturaBufferSinMigrar(t *testing.T) {
	// Simular un buffer "1.2": DDL viejo (sin agent_locations) + version 1.2.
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

	// LECTOR: tolera 1.2 y devuelve mapa vacío sin error (LoadAgentLocations).
	rd, err := Open(dbPath, ModeReadOnly)
	if err != nil {
		t.Fatalf("lector sobre buffer 1.2: %v", err)
	}
	locs, err := rd.LoadAgentLocations(context.Background())
	if err != nil {
		t.Fatalf("LoadAgentLocations sobre buffer 1.2: %v", err)
	}
	if len(locs) != 0 {
		t.Fatalf("locations = %d, want 0 (tabla ausente en 1.2)", len(locs))
	}
	rd.Close()

	// ESCRITOR: la migración ligera 1.2 → 1.3 crea agent_locations y sube la
	// versión; ningún dato previo se toca.
	wr, err := Open(dbPath, ModeWriter)
	if err != nil {
		t.Fatalf("migración del escritor sobre buffer 1.2: %v", err)
	}
	defer wr.Close()
	var v string
	if err := wr.DB().QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Fatalf("schema_version tras migración = %q, want %q", v, SchemaVersion)
	}
	var n int
	if err := wr.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'agent_locations'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("agent_locations ausente tras la migración 1.2 → 1.3 (§5 v1.6)")
	}
	if err := wr.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: "opencode:opencode.db:ses_b", WorkingDirectory: "C:/p", Host: "h", DisplayName: "p ses_b", UpdatedAt: 1}); err != nil {
		t.Fatalf("persist locations tras migración: %v", err)
	}
}

func TestAgentLocationsPodaCompact(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	now := time.Now()
	// Fila fresca (agente vivo) + fila vieja (agente podado).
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
		t.Fatal("fila de agent_locations sin refresco sobrevivió a la poda (v1.6 §5)")
	}
	if _, ok := locs["a:vivo:x"]; !ok {
		t.Fatal("fila fresca de agent_locations borrada por error")
	}
}

// TestAgentLocationsUpsertCasoVarianteRuta (Encargo 7, req 4): con la
// identidad v1 la clave de agent_locations es el agent_id — el upsert de la
// MISMA sesión con la ruta variada en MAYÚSCULAS/caso NO crea una segunda
// fila (una sesión, una fila de ubicación; la ruta es DATO, no clave).
func TestAgentLocationsUpsertCasoVarianteRuta(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	agent := "opencode:ses_ec7c4bdb8ffeSso5B3edx15gxl"
	agente := func() AgentRow { return AgentRow{AgentID: agent, Harness: "opencode", FirstSeen: 1, LastSeen: 1} }
	if err := s.PersistCycle(ctx, []AgentRow{agente()}, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: agent, WorkingDirectory: "C:/Users/Casa/Documents/Terapp", Host: "host-x", DisplayName: "Terapp 15gxl", UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.PersistCycle(ctx, []AgentRow{agente()}, nil, nil, nil, nil, nil,
		AgentLocationRow{AgentID: agent, WorkingDirectory: "c:/users/casa/documents/TERAPP", Host: "host-x", DisplayName: "Terapp 15gxl", UpdatedAt: 2}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM agent_locations WHERE agent_id = ?`, agent).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("filas de agent_locations para la misma sesión = %d, want 1 (upsert por agent_id, I5)", n)
	}
}
