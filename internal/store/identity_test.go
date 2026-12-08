// Tests de la migración del contrato de identidad (Encargo 7, §5 I4):
// 1.3/1.2 → 1.4 re-key-ea 'harness:<fuente-segura>:<nativo>' →
// 'harness:<nativo>' FUSIONANDO duplicados SIN perder muestras.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
)

// bufferLegacy crea un buffer con la MISMA forma del 1.3 real (DDL vigente +
// schema_version 1.3) y siembra filas legacy: el escenario del encargo — DOS
// agent_id que difieren SOLO por la fuente-segura, MISMA sesión nativa (la
// 'Terapp 15gxl' del propietario) — más un agente limpio, un hijo con padre
// legacy, rollup en ambas fuentes del duplicado, locations en ambas y
// payloads del outbox en ambas.
func bufferLegacy(t *testing.T, path string) (dupOld1, dupOld2, limpio, hijo, padre string) {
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

	// El duplicado: MISMA sesión nativa, dos fuentes-seguras distintas
	// (p. ej. separadores/mayúsculas de Windows en la ruta del slug).
	dupOld1 = "opencode:opencode.db:ses_ec7c4bdb8ffeSso5B3edx15gxl"
	dupOld2 = "opencode:OPENCODE.DB:ses_ec7c4bdb8ffeSso5B3edx15gxl" // variante de fuente (hash distinto en la realidad)
	padre = "opencode:opencode.db:ses_df7f6c963ffep99iUQtlQgUBFK"
	hijo = "opencode:opencode.db:ses_df7f2a28cffeYWSaj7oHcTe6SM"
	limpio = "claude-code:" + keyHashTest + "/a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl:a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d"

	seed := func(id, parent string, fs, ls int64, ver, ph string) {
		if _, err := db.Exec(`INSERT INTO agents (agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen)
			VALUES (?, 'opencode', ?, ?, NULLIF(?, ''), ?, ?)`, id, ver, ph, parent, fs, ls); err != nil {
			t.Fatal(err)
		}
	}
	// El canon es dupOld1 (first_seen más antiguo); dupOld2 es la fila
	// duplicada posterior con last_seen más reciente y datos que el canon no
	// tiene (project_hash).
	seed(dupOld1, "", 1000, 2000, "2.4.3", "")
	seed(dupOld2, "", 1500, 3000, "", "projecthash-terapp")
	seed(limpio, "", 500, 900, "2.1.5", "ph-cc")
	seed(padre, "", 100, 4000, "", "")
	seed(hijo, padre, 200, 4000, "", "")

	muestra := func(id string, ts, tokens int64, attrs string) {
		if _, err := db.Exec(`INSERT INTO samples (agent_id, ts, tokens, estado, confidence, attrs)
			VALUES (?, ?, ?, 'OK', 'measured', ?)`, id, ts, tokens, attrs); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at)
			VALUES (?, 'sample', ?, ?)`, ts, fmt.Sprintf(`{"agent_id":%q,"ts":%d,"estado":"OK"}`, id, ts), ts); err != nil {
			t.Fatal(err)
		}
	}
	// Muestras en AMBAS filas del duplicado (ninguna se pierde).
	muestra(dupOld1, 1100, 10, `{"tokens_input":10}`)
	muestra(dupOld1, 2100, 20, `{"tokens_input":20}`)
	muestra(dupOld2, 3100, 30, `{"tokens_input":30}`)

	rollup := func(id string, bucket, tin, tout int64, estado string, n int) {
		if _, err := db.Exec(`INSERT INTO samples_rollup (bucket_start, agent_id, tokens_in, tokens_out, max_estado, samples)
			VALUES (?, ?, ?, ?, ?, ?)`, bucket, id, tin, tout, estado, n); err != nil {
			t.Fatal(err)
		}
	}
	rollup(dupOld1, 1000, 100, 5, "OK", 2)
	rollup(dupOld2, 1000, 200, 7, "WARNING", 3) // MISMO bucket: se SUMA al fusionar
	rollup(dupOld2, 2000, 50, 0, "OK", 1)

	loc := func(id string, wd, display string, up int64) {
		if _, err := db.Exec(`INSERT INTO agent_locations (agent_id, working_directory, host, display_name, updated_at)
			VALUES (?, ?, 'host-x', ?, ?)`, id, wd, display, up); err != nil {
			t.Fatal(err)
		}
	}
	loc(dupOld1, "C:/Users/Casa/Documents/Terapp", "Terapp 15gxl", 100)
	loc(dupOld2, "C:/Users/Casa/Documents/Terapp", "Terapp 15gxl", 300) // latido más reciente

	return dupOld1, dupOld2, limpio, hijo, padre
}

// keyHashTest: prefijo de fuente legacy para la fila claude-code (el hash es
// opaco en la migración — solo importa el segmento de uuid).
const keyHashTest = "aabbccddeeff00112233445566778899"

func assertConteo(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigracionIdentidadFusionaSinPerderMuestras(t *testing.T) {
	path := t.TempDir() + "/buffer.db"
	dupOld1, dupOld2, _, _, _ := bufferLegacy(t, path)

	st, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatalf("abriendo buffer legacy 1.3: %v", err)
	}
	defer st.Close()
	db := st.DB()

	// Versión y contrato.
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
		t.Fatalf("identity_migrated = %q (err %v), want 1 (una fila fusionada)", migrated, err)
	}

	// El agente duplicado quedó en UNA fila con la composición v1.
	nuevo := "opencode:ses_ec7c4bdb8ffeSso5B3edx15gxl"
	if n := assertConteo(t, db, `SELECT count(*) FROM agents WHERE agent_id = ?`, nuevo); n != 1 {
		t.Fatalf("agents del agente nativo = %d, want 1 (una sesión una fila, I2)", n)
	}
	if n := assertConteo(t, db, `SELECT count(*) FROM agents`); n != 4 {
		t.Fatalf("agents totales = %d, want 4 (5 filas legacy − 1 fusionada)", n)
	}
	for _, viejo := range []string{dupOld1, dupOld2} {
		if n := assertConteo(t, db, `SELECT count(*) FROM agents WHERE agent_id = ?`, viejo); n != 0 {
			t.Fatalf("fila legacy %q sobrevivió la migración", viejo)
		}
	}

	// Fusión: first_seen mínimo, last_seen máximo, huecos rellenados.
	var fs, ls int64
	var ver, ph sql.NullString
	if err := db.QueryRow(`SELECT first_seen, last_seen, version, project_hash FROM agents WHERE agent_id = ?`, nuevo).
		Scan(&fs, &ls, &ver, &ph); err != nil {
		t.Fatal(err)
	}
	if fs != 1000 || ls != 3000 {
		t.Fatalf("first_seen/last_seen = %d/%d, want 1000/3000 (extremos conservados, I4)", fs, ls)
	}
	if ver.String != "2.4.3" || ph.String != "projecthash-terapp" {
		t.Fatalf("version=%q project_hash=%q, want datos no vacíos de AMBAS filas", ver.String, ph.String)
	}

	// MUESTRAS: cero pérdidas — 3 antes, 3 después, todas bajo el id v1.
	if n := assertConteo(t, db, `SELECT count(*) FROM samples`); n != 3 {
		t.Fatalf("samples tras migración = %d, want 3 (PROHIBIDO perder muestras, I4)", n)
	}
	if n := assertConteo(t, db, `SELECT count(*) FROM samples WHERE agent_id = ?`, nuevo); n != 3 {
		t.Fatalf("samples re-atribuidas = %d, want 3", n)
	}

	// Rollup: buckets SUMADOS en el mismo bucket; estado máx WARNING.
	var tin, tout, nsamp int64
	var estado string
	if err := db.QueryRow(`SELECT tokens_in, tokens_out, samples, max_estado FROM samples_rollup
		WHERE agent_id = ? AND bucket_start = 1000`, nuevo).Scan(&tin, &tout, &nsamp, &estado); err != nil {
		t.Fatal(err)
	}
	if tin != 300 || tout != 12 || nsamp != 5 {
		t.Fatalf("rollup fusionado = %d/%d x%d, want 300/12 x5 (buckets sumados, I4)", tin, tout, nsamp)
	}
	if estado != "WARNING" {
		t.Fatalf("max_estado fusionado = %q, want WARNING (severidad máxima)", estado)
	}
	// El bucket 2000 SOLO tiene filas legacy de severidad 0 ('OK'): el estado
	// vacío inicial del agregado cede al primer disponible — sin el fix,
	// max_estado quedaría '' (severity('OK') > severity('') es 0 > 0, falso)
	// y el delta 'OK' posterior jamás lo repara (0 > 0 falso en el CASE del
	// upsert vivo).
	if err := db.QueryRow(`SELECT max_estado, samples FROM samples_rollup
		WHERE agent_id = ? AND bucket_start = 2000`, nuevo).Scan(&estado, &nsamp); err != nil {
		t.Fatal(err)
	}
	if estado != "OK" || nsamp != 1 {
		t.Fatalf("rollup del bucket 2000 = %q x%d, want OK x1 (severidad 0: el vacío cede al primero disponible)", estado, nsamp)
	}
	if n := assertConteo(t, db, `SELECT count(*) FROM samples_rollup WHERE agent_id = ?`, nuevo); n != 2 {
		t.Fatalf("buckets del agente = %d, want 2", n)
	}

	// agent_locations: UNA fila, latido más reciente, ruta/desplegado conservados.
	if n := assertConteo(t, db, `SELECT count(*) FROM agent_locations WHERE agent_id = ?`, nuevo); n != 1 {
		t.Fatalf("locations = %d, want 1", n)
	}
	var wd, display string
	var up int64
	if err := db.QueryRow(`SELECT working_directory, display_name, updated_at FROM agent_locations WHERE agent_id = ?`, nuevo).
		Scan(&wd, &display, &up); err != nil {
		t.Fatal(err)
	}
	if wd != "C:/Users/Casa/Documents/Terapp" || display != "Terapp 15gxl" || up != 300 {
		t.Fatalf("location = %q/%q@%d, want ruta+nombre con updated_at máx 300", wd, display, up)
	}

	// Outbox: payloads re-key-eados (el push futuro §11 habla la composición v1).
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
			t.Fatalf("payload inválido tras migración: %v (%s)", err, p)
		}
		ids[obj.AgentID]++
	}
	rows.Close()
	if ids[nuevo] != 3 || len(ids) != 1 {
		t.Fatalf("payloads del outbox = %v, want solo %q x3", ids, nuevo)
	}

	// parent_agent_id del hijo reescrito a la composición v1 del padre.
	var parent sql.NullString
	if err := db.QueryRow(`SELECT parent_agent_id FROM agents WHERE agent_id = ?`,
		"opencode:ses_df7f2a28cffeYWSaj7oHcTe6SM").Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if !parent.Valid || parent.String != "opencode:ses_df7f6c963ffep99iUQtlQgUBFK" {
		t.Fatalf("parent_agent_id del hijo = %v, want el id v1 del padre", parent)
	}

	// El agente limpio (no duplicado) también se re-key-ea (su fuente viajaba).
	if n := assertConteo(t, db, `SELECT count(*) FROM agents WHERE agent_id = ?`,
		"claude-code:a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d"); n != 1 {
		t.Fatalf("agente claude-code re-key-eado = %d, want 1", n)
	}

	// cursors intactos (la fuente-segura sigue siendo SU clave, C4).
	if n := assertConteo(t, db, `SELECT count(*) FROM cursors`); n != 0 {
		t.Fatalf("cursors tocados por la migración: %d filas, want 0 sembradas (no se tocan)", n)
	}
}

// TestIdentidadBufferNuevoI6: un buffer NUEVO (sin migración) ya declara el
// contrato de identidad — meta.identity_version existe también fuera de la
// migración (I6).
func TestIdentidadBufferNuevoI6(t *testing.T) {
	path := t.TempDir() + "/buffer.db"
	st, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, k := range []string{"schema_version", "identity_version"} {
		var v string
		if err := st.DB().QueryRow(`SELECT value FROM meta WHERE key = ?`, k).Scan(&v); err != nil {
			t.Fatalf("buffer nuevo sin meta.%s: %v (I6: la clave existe también fuera de la migración)", k, err)
		}
		if k == "identity_version" && v != "1" {
			t.Fatalf("meta.identity_version = %q, want 1", v)
		}
	}
}

// TestMigracionIdentidadIdempotente: reabrir (o migrar dos veces) un buffer
// ya en 1.4 NO vuelve a fusionar nada ni cambia el contador.
func TestMigracionIdentidadIdempotente(t *testing.T) {
	path := t.TempDir() + "/buffer.db"
	bufferLegacy(t, path)
	st, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if n := assertConteo(t, st.DB(), `SELECT count(*) FROM agents`); n != 4 {
		t.Fatalf("agents tras 1.ª migración = %d, want 4", n)
	}
	st.Close()

	// Segunda apertura: migración no-op (sin filas legacy).
	st2, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if n := assertConteo(t, st2.DB(), `SELECT count(*) FROM agents`); n != 4 {
		t.Fatalf("agents tras 2.ª apertura = %d, want 4 (idempotente)", n)
	}
	var migrated string
	if err := st2.DB().QueryRow(`SELECT value FROM meta WHERE key='identity_migrated'`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if migrated != "1" {
		t.Fatalf("identity_migrated = %q, want 1 intacto (la 2.ª apertura no fusiona nada)", migrated)
	}
}

// TestMigracionIdentidadClaudeCodeSubagente: el id legacy del subagente
// 'claude-code:<hash>/<uuid>/subagents/agent-<x>.jsonl:<x>' re-key-ea a
// 'claude-code:<uuid>/<x>' (I3: el uuid del padre es NATIVO).
func TestMigracionIdentidadClaudeCodeSubagente(t *testing.T) {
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
	raiz := "claude-code:c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a"
	sub := "claude-code:c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a/2c8e4d55"
	if n := assertConteo(t, st.DB(), `SELECT count(*) FROM agents WHERE agent_id = ?`, sub); n != 1 {
		t.Fatalf("subagente re-key-eado = %d filas de %q, want 1", n, sub)
	}
	var parent sql.NullString
	if err := st.DB().QueryRow(`SELECT parent_agent_id FROM agents WHERE agent_id = ?`, sub).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if !parent.Valid || parent.String != raiz {
		t.Fatalf("parent del subagente = %v, want %q (enlace H2 conservado)", parent, raiz)
	}
}
