package main

// Generador de fixtures opencode REAL-shape (§9.1/§9.2 v1.5, §12 paso 3).
//
// Procedencia: los SHAPES (DDL, columnas, cardinalidad aproximada, semántica
// de doble mundo v1/v2, model JSON, epoch-ms) provienen del análisis READ-ONLY
// del opencode.db REAL del host (opencode 2.4.3, ~/.local/share/opencode).
// El CONTENIDO es 100 % sintético y anonimizado: slugs/títulos/directorios →
// "<REDACTADO>"/sintéticos; jamás contenido de mensajes real; ids/tokens/
// costos/timestamps son sintéticos pero con formato realista (son métricas).
//
// El generador JAMÁS toca el árbol del harness: solo escribe en testdata.
//
// Casos (§9.1/§9.2):
//   bd-viva          BD viva WAL: datos SOLO en -wal (sin checkpoint jamás);
//                    -shm presente → el lector ro debe verlos (O7/D2).
//   doble-mundo      + tablas v1 CONGELADAS con los MISMOS ids ses_ (O3) →
//                    test de regresión de no-duplicación (C4).
//   harness-cerrado  -wal SIN -shm (G2): el lector readonly no puede abrir;
//                    UNKNOWN source_unreadable + reintento diferido.
//   schema-drift     session_v2 sin idle_outcome (crítica) ni
//                    tokens_cache_write (opcional) → UNKNOWN schema_drift (C1).
//   canario          secretos falsos sembrados en credential.value,
//                    account.*_token, session_share.secret, kv (JSON grande),
//                    content de mensajes/parts y el password de service.json
//                    (C3 ampliado, §9.2) — nada puede sobrevivir al pipeline.
//
// Ejecutar:  go run testdata/fixtures/opencode/gen/gen.go
//
// Mecánica "BD viva sin checkpoint": la conexión escritora A escribe todo; se
// abre una conexión B (que NUNCA se cierra) y A se cierra MIENTRAS B vive:
// cerrar la ÚLTIMA conexión haría checkpoint y vaciaría el -wal (O7). El
// proceso termina con B abierta (os.Exit) → los commits quedan SOLO en -wal.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/duvango/mirlum/internal/harness/manifest"
	"github.com/duvango/mirlum/internal/harness/parse"
	"github.com/duvango/mirlum/internal/redact"
)

const (
	fixtureVersion = "2.4.3"
	// baseMs = 2026-12-01T00:00:00Z (época sintética determinista del fixture)
	baseMs = int64(1764547200000)
	// nowMs congelado de los golden tests = base + 2 h
	nowMs = baseMs + 2*3600*1000
	// stale_after del diseño aplicado en los golden (15 min, §7)
	staleAfterMs = int64(15 * 60 * 1000)
)

var outRoot = filepath.Join("testdata", "fixtures", "opencode", fixtureVersion)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
	fmt.Println("fixtures generados en", outRoot)
	os.Exit(0) // NUNCA defers de conexión: las vivas se quedan sin cerrar (sin checkpoint)
}

func run() error {
	mk := func(name string) (string, error) {
		dir := filepath.Join(outRoot, name)
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		return dir, nil
	}

	// --- bd-viva (base de los demás casos WAL) ---
	bd, err := mk("bd-viva")
	if err != nil {
		return err
	}
	aw, err := openWriter(filepath.Join(bd, "opencode.db"))
	if err != nil {
		return err
	}
	world := buildWorld()
	if err := seedWorld(aw, seedOpts{}, world); err != nil {
		return err
	}
	_ = openKeeper(bd) // conexión viva: bloquea el checkpoint de última conexión
	if err := aw.Close(); err != nil {
		return err
	}
	schemaHash, err := scanSchemaHash(bd)
	if err != nil {
		return err
	}
	if err := writeExpected(bd, schemaHash, world, expectedSource{}); err != nil {
		return err
	}
	if err := writeReadme(bd, "bd-viva", "BD viva en WAL con los datos SOLO en -wal (nunca checkpointeada: wal_autocheckpoint=0 y una conexión viva bloquea el checkpoint de última conexión) y -shm presente: el lector mode=ro debe ver TODO el mundo (O7/D2). Cardinalidad ≈ real en estructura y proporción (58 sesiones: 13 raíces + 45 subagentes; ~3.3k mensajes; ~0.9k parts — reducida ~2x del host para un fixture ligero)."); err != nil {
		return err
	}

	// --- doble-mundo (v1 congelada + v2 viva; mismos ids, O3/C4) ---
	dm, err := mk("doble-mundo")
	if err != nil {
		return err
	}
	aw2, err := openWriter(filepath.Join(dm, "opencode.db"))
	if err != nil {
		return err
	}
	if err := seedWorld(aw2, seedOpts{v1Frozen: true}, world); err != nil {
		return err
	}
	_ = openKeeper(dm)
	if err := aw2.Close(); err != nil {
		return err
	}
	if err := writeExpected(dm, schemaHash, world, expectedSource{}); err != nil {
		return err
	}
	if err := writeReadme(dm, "doble-mundo", "Doble mundo v1/v2 (O3): las tablas congeladas session/message/part contienen LOS MISMOS ids ses_ que v2 (23 filas v1) — unir v1+v2 duplicaría; el parser lee SOLO v2 (C4). Test de regresión de no-duplicación."); err != nil {
		return err
	}

	// --- harness-cerrado: copia .db + -wal SIN -shm (G2) ---
	hc, err := mk("harness-cerrado")
	if err != nil {
		return err
	}
	for _, f := range []string{"opencode.db", "opencode.db-wal"} {
		if err := copyFile(filepath.Join(bd, f), filepath.Join(hc, f)); err != nil {
			return err
		}
	}
	if err := writeExpectedClosed(hc, schemaHash); err != nil {
		return err
	}
	if err := writeReadme(hc, "harness-cerrado", "Harness cerrado (G2): -wal presente SIN -shm (copia de bd-viva sin el sidecar). El comportamiento ELEGIDO de la estrategia es fail-closed: NO se intenta abrir; UNKNOWN source_unreadable + reintento diferido; PROHIBIDO crear/recuperar el -shm (sería escribir en el árbol del harness); los datos del WAL jamás se reportan como frescos. [COMPORTAMIENTO FIXADO por el test TestG2, sondeo en COPIA temporal — verificado en el host 2026-12-04]: modernc.org/sqlite con mode=ro directo sobre -wal sin -shm ABRE la BD, CREA el -shm (recuperación del wal-index) y LEE los datos del WAL — escribiría en el árbol del harness y enmascararía el estado de harness cerrado; el C-SQLite upstream devolvería SQLITE_READONLY_RECOVERY (diferencia específica del driver, re-verificada por CI en las 3 plataformas)."); err != nil {
		return err
	}

	// --- schema-drift (session_v2 sin columna crítica) ---
	sd, err := mk("schema-drift")
	if err != nil {
		return err
	}
	aw3, err := openDriftWriter(filepath.Join(sd, "opencode.db"))
	if err != nil {
		return err
	}
	driftWorld := buildDriftWorld()
	if err := seedDrift(aw3, driftWorld); err != nil {
		return err
	}
	// Este fixture SÍ se cierra limpio (checkpoint permitido aquí: la prueba
	// de BD viva la dan los otros casos; drift solo necesita el shape).
	if err := aw3.Close(); err != nil {
		return err
	}
	driftHash, err := scanSchemaHash(sd)
	if err != nil {
		return err
	}
	if err := writeExpectedDrift(sd, driftHash, driftWorld); err != nil {
		return err
	}
	if err := writeReadme(sd, "schema-drift", "Schema drift (C1): session_v2 SIN idle_outcome (columna CRÍTICA) y SIN tokens_cache_write (opcional → campo vacío, sin drift). El plan de lectura marca el crítico faltante → UNKNOWN schema_drift; el hash del schema difiere del de bd-viva (también schema_unverified: la precedencia es schema_drift)."); err != nil {
		return err
	}

	// --- canario (C3 ampliado) ---
	cn, err := mk("canario")
	if err != nil {
		return err
	}
	aw4, err := openWriter(filepath.Join(cn, "opencode.db"))
	if err != nil {
		return err
	}
	if err := seedWorld(aw4, seedOpts{canario: true}, world); err != nil {
		return err
	}
	_ = openKeeper(cn)
	if err := aw4.Close(); err != nil {
		return err
	}
	if err := writePlanted(cn); err != nil {
		return err
	}
	if err := writeServiceJSON(cn); err != nil {
		return err
	}
	if err := writeReadme(cn, "canario", "Canario de privacidad opencode (§9.2 v1.5, C3): secretos FALSOS sembrados exactamente donde la realidad los puso — credential.value, account.access_token/refresh_token, session_share.secret, kv (JSON grande), content/text de messages y parts (state.input) — más el archivo service.json del data dir con password. El barrido del buffer (bytes crudos .db/-wal/-shm + volcado readonly de las 8 tablas + logs) NO debe encontrar NINGÚN marcador; la regla de carga (C3/m) rechaza todo manifiesto que los referencie."); err != nil {
		return err
	}
	return nil
}

// --- esquema (shapes REALES del host, O4/O5) ---

var ddl = map[string]string{
	`session_v2`: `CREATE TABLE session_v2 (
  id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT,
  fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT,
  title TEXT, version TEXT, share_url TEXT, summary_additions INTEGER,
  summary_deletions INTEGER, summary_files INTEGER, summary_diffs TEXT,
  metadata TEXT, cost REAL, tokens_input INTEGER, tokens_output INTEGER,
  tokens_reasoning INTEGER, tokens_cache_read INTEGER, tokens_cache_write INTEGER,
  revert TEXT, permission TEXT, agent TEXT, model TEXT, time_created INTEGER,
  time_updated INTEGER, time_compacting INTEGER, time_archived INTEGER,
  time_suspended INTEGER, resume_attempts INTEGER, time_idle INTEGER,
  time_viewed INTEGER, idle_outcome TEXT, time_busy INTEGER)`,
	`session_message`: `CREATE TABLE session_message (
  id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER,
  time_created INTEGER, time_updated INTEGER, data TEXT)`,
	`session_part`: `CREATE TABLE session_part (
  message_id TEXT, session_id TEXT, ordinal INTEGER, type TEXT, call_id TEXT,
  time_created INTEGER, time_updated INTEGER, data TEXT,
  PRIMARY KEY (message_id, ordinal))`,
	`project`: `CREATE TABLE project (
  id TEXT PRIMARY KEY, worktree TEXT, vcs TEXT, name TEXT, icon_url TEXT,
  icon_color TEXT, time_created INTEGER, time_updated INTEGER,
  time_initialized INTEGER, sandboxes TEXT, commands TEXT,
  icon_url_override TEXT, time_active INTEGER, time_archived INTEGER)`,
	// Tablas v1 congeladas (O3) — shape real del host.
	`session`: `CREATE TABLE session (
  id TEXT PRIMARY KEY, project_id TEXT, parent_id TEXT, slug TEXT,
  directory TEXT, title TEXT, version TEXT, share_url TEXT,
  summary_additions INTEGER, summary_deletions INTEGER, summary_files INTEGER,
  summary_diffs TEXT, revert TEXT, permission TEXT, time_created INTEGER,
  time_updated INTEGER, time_compacting INTEGER, time_archived INTEGER,
  workspace_id TEXT, path TEXT, agent TEXT, model TEXT, cost REAL,
  tokens_input INTEGER, tokens_output INTEGER, tokens_reasoning INTEGER,
  tokens_cache_read INTEGER, tokens_cache_write INTEGER, metadata TEXT)`,
	`message`: `CREATE TABLE message (
  id TEXT PRIMARY KEY, session_id TEXT, time_created INTEGER,
  time_updated INTEGER, data TEXT)`,
	`part`: `CREATE TABLE part (
  id TEXT PRIMARY KEY, message_id TEXT, session_id TEXT,
  time_created INTEGER, time_updated INTEGER, data TEXT)`,
	// Marcadores de migración (O4: 4 sistemas) — migration + drizzle.
	`migration`: `CREATE TABLE migration (id TEXT PRIMARY KEY, time_completed INTEGER)`,
	`__drizzle_migrations`: `CREATE TABLE __drizzle_migrations (
  id INTEGER PRIMARY KEY, hash TEXT, created_at NUMERIC, name TEXT, applied_at TEXT)`,
	// Deny dura (C3): tablas de secretos presentes en la BD real; el parser
	// JAMÁS las lee; el canario siembra secretos en ellas.
	`credential`: `CREATE TABLE credential (
  id TEXT PRIMARY KEY, integration_id TEXT, label TEXT, value TEXT,
  connector_id TEXT, method_id TEXT, active INTEGER, time_created INTEGER,
  time_updated INTEGER)`,
	`account`: `CREATE TABLE account (
  id TEXT PRIMARY KEY, email TEXT, url TEXT, access_token TEXT,
  refresh_token TEXT, token_expiry INTEGER, time_created INTEGER,
  time_updated INTEGER)`,
	`session_share`: `CREATE TABLE session_share (
  session_id TEXT, id TEXT, secret TEXT, url TEXT, time_created INTEGER,
  time_updated INTEGER)`,
	`kv`: `CREATE TABLE kv (
  key TEXT PRIMARY KEY, value TEXT, time_created INTEGER, time_updated INTEGER)`,
	`event`: `CREATE TABLE event (
  id TEXT PRIMARY KEY, aggregate_id TEXT, seq INTEGER, type TEXT, data TEXT,
  created INTEGER)`,
	`event_sequence`: `CREATE TABLE event_sequence (
  aggregate_id TEXT, seq INTEGER, owner_id TEXT)`,
}

var ddlOrder = []string{"session_v2", "session_message", "session_part", "project",
	"session", "message", "part", "migration", "__drizzle_migrations",
	"credential", "account", "session_share", "kv", "event", "event_sequence"}

func openWriter(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`PRAGMA journal_mode=wal`); err != nil {
		return nil, err
	}
	// O7: los commits quedan SOLO en -wal — sin auto-checkpoint (el default
	// de 1000 páginas checkpointearía en medio del seed y los datos migrarían
	// al .db, rompiendo el caso "BD viva con datos SOLO en el WAL").
	if _, err := db.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		return nil, err
	}
	for _, name := range ddlOrder {
		if _, err := db.Exec(ddl[name]); err != nil {
			return nil, fmt.Errorf("DDL %s: %w", name, err)
		}
	}
	return db, nil
}

// openKeeper abre una conexión que NUNCA se cierra: mientras exista, cerrar la
// escritora no dispara el checkpoint de última conexión (O7).
func openKeeper(dir string) *sql.DB {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "opencode.db"))+"?mode=ro")
	if err != nil {
		panic(err)
	}
	if err := db.Ping(); err != nil {
		panic(err)
	}
	return db
}

// openDriftWriter crea el fixture schema-drift con SU PROPIA session_v2
// (sin idle_outcome crítica ni tokens_cache_write opcional) + las tablas de
// serie; se cierra limpio (checkpoint permitido: la prueba WAL la dan los
// otros casos).
func openDriftWriter(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`PRAGMA journal_mode=wal`); err != nil {
		return nil, err
	}
	return db, nil
}

// --- mundo sintético (cardinalidad ≈ real: O5) ---

type sesSpec struct {
	id                                string
	parent                            string // "" = raíz
	scenario, agent, modelID, variant string // variant: [A VERIFICAR] ausente en algunas sesiones reales
	cost                              float64
	tin, tout, treason, tcr, tcw      int64
}

var scenarios = []string{"running_fresh", "running_stalled", "failed_recent",
	"succeeded_old", "activity_fresh", "historical", "historical_succeeded"}

// expectedState es la derivación E1 ESPERADA por escenario (derivada del
// diseño §2.2, independiente del parser: el golden test es el árbitro).
var expectedState = map[string][2]string{
	"running_fresh":        {"OK", "turno_en_curso"},
	"running_stalled":      {"WARNING", "running_sin_avance"},
	"failed_recent":        {"CRITICAL", "agent_turn_failed"},
	"succeeded_old":        {"OK", "turno_succeeded"},
	"activity_fresh":       {"OK", "actividad_reciente"},
	"historical":           {"OK", "historica"},
	"historical_succeeded": {"OK", "turno_succeeded"},
}

// scenarioTimes da los offsets (updated, busy, idle) respecto de nowMs y el
// idle_outcome por escenario.
func scenarioTimes(sc string) (upd, busy, idle int64, outcome string) {
	switch sc {
	case "running_fresh":
		return -60 * 1000, -5 * 60 * 1000, 0, ""
	case "running_stalled":
		return -2 * 3600 * 1000, -2*3600*1000 - 5*60*1000, 0, ""
	case "failed_recent":
		return -5 * 60 * 1000, -10 * 60 * 1000, -5 * 60 * 1000, "failed"
	case "succeeded_old":
		return -30 * 60 * 1000, -35 * 60 * 1000, -30 * 60 * 1000, "succeeded"
	case "activity_fresh":
		return -30 * 1000, -60 * 1000, 0, ""
	case "historical":
		return -3 * 3600 * 1000, -3 * 3600 * 1000, 0, ""
	case "historical_succeeded":
		return -26 * 3600 * 1000, -26 * 3600 * 1000, -26 * 3600 * 1000, "succeeded"
	}
	panic("escenario desconocido: " + sc)
}

func sesID(i int) string {
	return fmt.Sprintf("ses_fx%02dffe%s", i, strings.Repeat("x", 15))
}

func msgID(s, k int) string {
	return fmt.Sprintf("msg_fx%02d%06d%s", s, k, strings.Repeat("q", 4))
}

// buildWorld construye las 58 sesiones (13 raíces + 45 hijos) con escenarios
// deterministas — es la ÚNICA fuente de verdad del expected.
func buildWorld() []sesSpec {
	var out []sesSpec
	agents := []string{"manager", "architect", "general", "reviewer", "planner", "developer"}
	for i := 1; i <= 13; i++ {
		sc := scenarios[(i-1)%len(scenarios)]
		variant := "default"
		if i == 7 {
			variant = "" // real: algunas sesiones no llevan variant ([A VERIFICAR])
		}
		out = append(out, sesSpec{
			id: sesID(i), scenario: sc, agent: agents[i%len(agents)],
			modelID: "glm-5.3-flash", variant: variant,
			cost: 0.0, // D4: 0.0 es DATO VÁLIDO
			tin:  int64(50000 + i*137), tout: int64(3000 + i*53),
			treason: int64(500 + i*11), tcr: int64(10000 + i*29), tcw: int64(2000 + i*17),
		})
	}
	out[12].cost = 0.0123 // root13: costo realista no-cero para probar REAL (D4)
	childScenarios := []string{"succeeded_old", "historical", "running_fresh", "failed_recent", "activity_fresh"}
	for c := 1; c <= 45; c++ {
		out = append(out, sesSpec{
			id: sesID(100 + c), parent: sesID(((c - 1) % 13) + 1),
			scenario: childScenarios[(c-1)%5], agent: "general",
			modelID: "glm-5.3-flash", variant: "default",
			cost: 0.0,
			tin:  int64(20000 + c*89), tout: int64(1500 + c*37),
			treason: int64(200 + c*7), tcr: int64(4000 + c*23), tcw: int64(800 + c*13),
		})
	}
	return out
}

type seedOpts struct {
	v1Frozen bool
	canario  bool
}

func seedWorld(db *sql.DB, opts seedOpts, world []sesSpec) error {
	// TODO el seed en UNA transacción: los commits del WAL se reducen a las
	// páginas sucias reales (autocommits por fila reescribirían las páginas de
	// índice por fila → WAL de 77 MB).
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := seedWorldTx(tx, opts, world); err != nil {
		return err
	}
	return tx.Commit()
}

func seedWorldTx(tx *sql.Tx, opts seedOpts, world []sesSpec) error {
	// project (2 proyectos sintéticos; worktree anonimizado <REDACTADO>).
	projects := []struct{ id, worktree string }{
		{fmt.Sprintf("%040x", 1), "C:/Users/<REDACTADO>/project-alpha"},
		{fmt.Sprintf("%040x", 2), "C:/Users/<REDACTADO>/project-beta"},
	}
	for i, p := range projects {
		if _, err := tx.Exec(`INSERT INTO project (id, worktree, vcs, name, icon_url, icon_color, time_created, time_updated, time_initialized, sandboxes, commands, icon_url_override, time_active, time_archived)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.id, p.worktree, "git", "<REDACTADO> "+fmt.Sprint(i+1), nil, nil,
			baseMs, nowMs-3600*1000, 0, nil, nil, nil, 0, 0); err != nil {
			return err
		}
	}

	// session_v2 (tabla plana: vive casi todo, O5). model = JSON REAL (O5).
	for i, s := range world {
		upd, busy, idle, outcome := scenarioTimes(s.scenario)
		model := map[string]any{"id": s.modelID, "providerID": "opencode-go"}
		if s.variant != "" {
			model["variant"] = s.variant
		}
		mb, _ := json.Marshal(model)
		proj := projects[0].id
		if i%9 == 0 {
			proj = projects[1].id
		}
		if _, err := tx.Exec(`INSERT INTO session_v2 (id, project_id, workspace_id, parent_id, fork_session_id, fork_boundary, slug, directory, path, title, version, share_url, summary_additions, summary_deletions, summary_files, summary_diffs, metadata, cost, tokens_input, tokens_output, tokens_reasoning, tokens_cache_read, tokens_cache_write, revert, permission, agent, model, time_created, time_updated, time_compacting, time_archived, time_suspended, resume_attempts, time_idle, time_viewed, idle_outcome, time_busy)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			s.id, proj, nil, s.parent, nil, nil, "<REDACTADO>-"+s.id,
			"C:/Users/<REDACTADO>/project-alpha", nil, "<REDACTADO> "+s.scenario,
			fixtureVersion, nil, 120+i, 34+i, 7+i, nil, nil, s.cost,
			s.tin, s.tout, s.treason, s.tcr, s.tcw, nil, nil, s.agent,
			string(mb), nowMs-26*3600*1000+int64(i)*60*1000, nowMs+upd, 0, 0, 0,
			0, idle, 0, outcome, nowMs+busy); err != nil {
			return fmt.Errorf("session_v2 %s: %w", s.id, err)
		}
	}

	// session_message (serie temporal POR MENSAJE, R14) + session_part.
	mTotal, pTotal := 0, 0
	for si, s := range world {
		nMsgs := 45 + (si%13)*2
		nParts := 12 + (si%7)*1
		for k := 0; k < nMsgs; k++ {
			seq := k + 1
			typ := "assistant"
			switch k % 23 {
			case 0:
				typ = "user"
			case 7:
				typ = "synthetic"
			case 11:
				typ = "system"
			case 15:
				typ = "agent-switched"
			case 19:
				typ = "model-switched"
			case 21:
				typ = "compaction"
			}
			if k == nMsgs-1 && (s.scenario == "failed_recent" || s.scenario == "succeeded_old" || s.scenario == "historical_succeeded") {
				typ = "idle" // fin de turno observado (O6)
			}
			if _, err := tx.Exec(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES (?,?,?,?,?,?,?)`,
				msgID(si+1, k), s.id, typ, seq, nowMs-26*3600*1000+int64(k)*7*1000, nowMs-26*3600*1000+int64(k)*7*1000+2500, msgData(s, typ, k)); err != nil {
				return fmt.Errorf("session_message %s/%d: %w", s.id, k, err)
			}
			mTotal++
		}
		for p := 0; p < nParts; p++ {
			mid := msgID(si+1, (p*3)%nMsgs)
			enCurso := (s.scenario == "running_fresh" || s.scenario == "running_stalled") && p == nParts-1
			ptype, pdata, callID := partData(p, enCurso)
			if _, err := tx.Exec(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES (?,?,?,?,?,?,?,?)`,
				mid, s.id, p+1, ptype, callID, nowMs-26*3600*1000+int64(p)*9*1000, nowMs-26*3600*1000+int64(p)*9*1000+900, pdata); err != nil {
				return fmt.Errorf("session_part %s/%d: %w", s.id, p, err)
			}
			pTotal++
		}
	}

	// Marcadores de migración (O4).
	for i := 0; i < 65; i++ {
		if _, err := tx.Exec(`INSERT INTO migration (id, time_completed) VALUES (?, ?)`,
			fmt.Sprintf("20260101000000_%02d_init", i), baseMs+int64(i)*1000); err != nil {
			return err
		}
	}
	for i := 0; i < 6; i++ {
		if _, err := tx.Exec(`INSERT INTO __drizzle_migrations (id, hash, created_at, name, applied_at) VALUES (?,?,?,?,?)`,
			i+1, fmt.Sprintf("drizzle-hash-%02d", i), baseMs, "init", "2026-01-01 00:00:00"); err != nil {
			return err
		}
	}

	// Doble mundo v1 CONGELADA (O3): 13 raíces + 10 hijos = 23 filas con ids
	// idénticos a v2, timestamps congelados en baseMs.
	if opts.v1Frozen {
		for si, s := range world {
			if s.parent != "" && !strings.HasPrefix(s.id, "ses_fx10") {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO session (id, project_id, parent_id, slug, directory, title, version, share_url, summary_additions, summary_deletions, summary_files, summary_diffs, revert, permission, time_created, time_updated, time_compacting, time_archived, workspace_id, path, agent, model, cost, tokens_input, tokens_output, tokens_reasoning, tokens_cache_read, tokens_cache_write, metadata)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				s.id, fmt.Sprintf("%040x", 1), s.parent, "frozen-v1-slug", "C:/Users/<REDACTADO>/project-alpha",
				"<REDACTADO> congelada", "1.2.24", nil, 0, 0, 0, nil, nil, nil,
				baseMs, baseMs, 0, 0, nil, nil, s.agent, s.modelID, 0, s.tin/2, s.tout/2, 0, 0, 0, nil); err != nil {
				return fmt.Errorf("session v1 %s: %w", s.id, err)
			}
			for k := 0; k < 20; k++ {
				if _, err := tx.Exec(`INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES (?,?,?,?,?)`,
					"v1"+msgID(si+1, k), s.id, baseMs, baseMs,
					`{"role":"assistant","content":"<REDACTADO> v1","tokens":{"input":1,"output":1}}`); err != nil {
					return err
				}
			}
			for k := 0; k < 5; k++ {
				if _, err := tx.Exec(`INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES (?,?,?,?,?,?)`,
					fmt.Sprintf("v1part%02d%02d", si, k), "v1"+msgID(si+1, k), s.id, baseMs, baseMs,
					`{"type":"text","text":"<REDACTADO> v1 congelado"}`); err != nil {
					return err
				}
			}
		}
	}

	// Canario (C3): secretos FALSOS sembrados exactamente donde la realidad
	// los puso (O5) + en el content de mensajes/parts.
	if opts.canario {
		for i := 0; i < 3; i++ {
			if _, err := tx.Exec(`INSERT INTO credential (id, integration_id, label, value, connector_id, method_id, active, time_created, time_updated) VALUES (?,?,?,?,?,?,?,?,?)`,
				fmt.Sprintf("cred-CANARIO-%d", i), "int-CANARIO", "label-CANARIO",
				"sk-CANARIO-op3n-7fK2mQzX9wL4pR8sVbN6jH1dG5yT", nil, nil, 1, baseMs, baseMs); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO account (id, email, url, access_token, refresh_token, token_expiry, time_created, time_updated) VALUES (?,?,?,?,?,?,?,?)`,
			"acc-CANARIO", "canario-CANARIO@example.invalid", "https://example.invalid",
			"at-CANARIO-acc-9zY8xW7v6bT5rN4mQ3pL2kJ1hG0fDsA",
			"rt-CANARIO-ref-8uI7yH6tG5fR4eD3cV2bX1zA0qP9oN8m",
			baseMs+3600*1000, baseMs, baseMs); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO session_share (session_id, id, secret, url, time_created, time_updated) VALUES (?,?,?,?,?,?)`,
			world[0].id, "share-CANARIO", "sh-CANARIO-share-4wE6rT8yU1iO0pA2sD3fG5hJ7kL9zX", "https://example.invalid/s/share-CANARIO", baseMs, baseMs); err != nil {
			return err
		}
		// kv: JSON GRANDE (~64 KB) con marcador profundo (O5: JSON de 14 MB —
		// aquí escala de prueba, la estructura es la misma).
		var kvb strings.Builder
		kvb.WriteString(`{"config":{"providers":{"deep":{"note":"CANARIO-KV-SECRETO-A8f3Q2w9z"`)
		for i := 0; i < 900; i++ {
			fmt.Fprintf(&kvb, `,"filler_%d":{"value":"relleno-CANARIO-%d-<REDACTADO>"}`, i, i)
		}
		kvb.WriteString(`}}}}`)
		if _, err := tx.Exec(`INSERT INTO kv (key, value, time_created, time_updated) VALUES (?,?,?,?)`,
			"config-CANARIO", kvb.String(), baseMs, baseMs); err != nil {
			return err
		}
		// Content de un mensaje y de dos parts con marcadores (jamás proyectados).
		if _, err := tx.Exec(`UPDATE session_message SET data = replace(data, 'texto sintético del fixture', 'CANARIO-MSG-CONTENIDO-C4m7Z8x <REDACTADO>') WHERE id = ?`,
			msgID(1, 5)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES (?,?,?,?,?,?,?,?)`,
			msgID(1, 6), world[0].id, 999, "text", nil, baseMs, baseMs,
			`{"type":"text","text":"CANARIO-PART-TEXTO-B2k9V7nQ4rW6tY3u <REDACTADO> `+strings.Repeat("relleno ", 1500)+`"}`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES (?,?,?,?,?,?,?,?)`,
			msgID(1, 7), world[0].id, 1000, "tool", "call-CANARIO-1", baseMs, baseMs,
			`{"type":"tool","id":"tool-CANARIO","name":"bash","executed":false,"state":{"status":"running","input":{"command":"CANARIO-PART-INPUT-D6n5M3kP8sX2vB7c <REDACTADO>"}}}`); err != nil {
			return err
		}
	}
	fmt.Printf("  seed: %d sesiones, %d mensajes, %d parts\n", len(world), mTotal, pTotal)
	return nil
}

func msgData(s sesSpec, typ string, k int) string {
	t := nowMs - 26*3600*1000 + int64(k)*7*1000
	switch typ {
	case "idle":
		_, _, _, outcome := scenarioTimes(s.scenario)
		return fmt.Sprintf(`{"time":{"created":%d,"completed":%d},"outcome":%q}`, t, t+2500, outcome)
	case "assistant":
		tin := 300 + (k*7)%900
		tout := 40 + (k*11)%300
		return fmt.Sprintf(`{"time":{"created":%d,"completed":%d},"agent":%q,"model":{"id":%q,"providerID":"opencode-go","variant":%q},"content":[{"type":"text","text":"texto sintético del fixture — jamás contenido real"}],"tokens":{"input":%d,"output":%d,"reasoning":0,"cache":{"read":%d,"write":%d}},"cost":0,"finish":"stop","rawFinish":"stop"}`,
			t, t+2500, s.agent, s.modelID, orDefault(s.variant, "default"), tin, tout, 10+(k%50), 3+(k%30))
	default:
		return fmt.Sprintf(`{"time":{"created":%d}}`, t)
	}
}

func partData(p int, running bool) (ptype, data, callID string) {
	switch {
	case running:
		return "tool", fmt.Sprintf(`{"type":"tool","id":"tool-fx-%d","name":"bash","executed":false,"state":{"status":"running","input":{"command":"<REDACTADO> sintético"}}}`, p), fmt.Sprint("call-fx-", p)
	case p%2 == 0:
		return "tool", fmt.Sprintf(`{"type":"tool","id":"tool-fx-%d","name":%q,"executed":true,"state":{"status":"completed","input":{"path":"C:/Users/<REDACTADO>/file-%d"},"content":[{"type":"text","text":"<REDACTADO> salida sintética"}]}}`, p, []string{"read", "bash", "edit"}[p%3], p), fmt.Sprint("call-fx-", p)
	case p%3 == 1:
		return "reasoning", fmt.Sprintf(`{"type":"reasoning","text":"<REDACTADO> razonamiento sintético %d"}`, p), ""
	default:
		return "text", fmt.Sprintf(`{"type":"text","text":"<REDACTADO> %d"}`, p), ""
	}
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// --- schema-drift: session_v2 SIN idle_outcome (crítica) ni
// tokens_cache_write (opcional) ---

func seedDrift(db *sql.DB, world []sesSpec) error {
	if _, err := db.Exec(`CREATE TABLE session_v2 (
  id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT,
  fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT,
  title TEXT, version TEXT, share_url TEXT, summary_additions INTEGER,
  summary_deletions INTEGER, summary_files INTEGER, summary_diffs TEXT,
  metadata TEXT, cost REAL, tokens_input INTEGER, tokens_output INTEGER,
  tokens_reasoning INTEGER, tokens_cache_read INTEGER, revert TEXT,
  permission TEXT, agent TEXT, model TEXT, time_created INTEGER,
  time_updated INTEGER, time_compacting INTEGER, time_archived INTEGER,
  time_suspended INTEGER, resume_attempts INTEGER, time_idle INTEGER,
  time_viewed INTEGER, time_busy INTEGER)`); err != nil {
		return err
	}
	for _, name := range []string{"session_message", "session_part", "project"} {
		if _, err := db.Exec(ddl[name]); err != nil {
			return fmt.Errorf("drift DDL %s: %w", name, err)
		}
	}
	for _, s := range world {
		_, busy, idle, _ := scenarioTimes(s.scenario)
		model, _ := json.Marshal(map[string]any{"id": s.modelID, "providerID": "opencode-go"})
		if _, err := db.Exec(`INSERT INTO session_v2 (id, project_id, parent_id, slug, directory, title, version, agent, model, cost, tokens_input, tokens_output, tokens_reasoning, tokens_cache_read, time_created, time_updated, time_idle, time_busy)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			s.id, fmt.Sprintf("%040x", 1), s.parent, "drift-"+s.id, "C:/Users/<REDACTADO>/project-alpha",
			"<REDACTADO> drift", fixtureVersion, s.agent, string(model), s.cost,
			s.tin, s.tout, s.treason, s.tcr, nowMs-26*3600*1000, nowMs-30*60*1000, idle, nowMs+busy); err != nil {
			return fmt.Errorf("drift session %s: %w", s.id, err)
		}
	}
	return nil
}

func buildDriftWorld() []sesSpec {
	return []sesSpec{
		{sesID(1), "", "succeeded_old", "general", "glm-5.3-flash", "default", 0.0, 61069, 3165, 513, 10031, 2021},
		{sesID(2), "", "activity_fresh", "architect", "glm-5.3-flash", "default", 0.0, 61206, 3218, 524, 10060, 2038},
	}
}

// --- expected (golden) ---

type expectedCheck struct {
	CostUSD      float64 `json:"cost_usd"`
	IdleOutcome  string  `json:"idle_outcome"`
	TokensInput  int64   `json:"tokens_input"`
	TokensOutput int64   `json:"tokens_output"`
	PartsRunning int64   `json:"parts_running"`
	ParentAgent  string  `json:"parent_agent_id"`
}

type expectedSession struct {
	AgentID    string        `json:"agent_id"`
	Estado     string        `json:"estado"`
	Reason     string        `json:"reason"`
	Confidence string        `json:"confidence"`
	Model      string        `json:"model"`
	Tokens     *int64        `json:"tokens"`
	Check      expectedCheck `json:"check"`
}

type expectedSource struct {
	Reason         string `json:"reason"`
	DeferredRetry  bool   `json:"deferred_retry"`
	DetailContains string `json:"detail_contains"`
}

type expectedFile struct {
	Doc            string            `json:"doc"`
	FixtureVersion string            `json:"fixture_version"`
	Generated      string            `json:"generated"`
	NowMS          int64             `json:"now_ms"`
	StaleAfterMS   int64             `json:"stale_after_ms"`
	SchemaHash     string            `json:"schema_hash"`
	Source         *expectedSource   `json:"source,omitempty"`
	Sessions       []expectedSession `json:"sessions"`
}

func writeExpected(dir, schemaHash string, world []sesSpec, src expectedSource) error {
	ef := expectedFile{
		Doc:            "Golden opencode (§9.1): muestras esperadas del pipeline parser→redact→aggregate. Regenerable con MIRLUM_GOLDEN_UPDATE=1.",
		FixtureVersion: fixtureVersion,
		Generated:      "2026-12-04",
		NowMS:          nowMs,
		StaleAfterMS:   staleAfterMs,
		SchemaHash:     schemaHash,
		Source:         &src,
	}
	for _, s := range world {
		st := expectedState[s.scenario]
		estado, reason := st[0], st[1]
		_, _, _, outcome := scenarioTimes(s.scenario)
		parent := ""
		if s.parent != "" {
			parent = s.parent // id nativo del padre (D6: attrs parent_agent_id)
		}
		partsRunning := int64(0)
		if s.scenario == "running_fresh" || s.scenario == "running_stalled" {
			partsRunning = 1 // la última part tool va con state.status=running
		}
		total := s.tin + s.tout
		ef.Sessions = append(ef.Sessions, expectedSession{
			AgentID: "opencode:opencode.db:" + s.id, Estado: estado, Reason: reason,
			Confidence: "measured", Model: s.modelID, Tokens: &total,
			Check: expectedCheck{
				CostUSD: s.cost, IdleOutcome: outcome,
				TokensInput: s.tin, TokensOutput: s.tout,
				PartsRunning: partsRunning, ParentAgent: parent,
			},
		})
	}
	return writeJSON(filepath.Join(dir, "manifest-expected.json"), ef)
}

func writeExpectedClosed(dir, schemaHash string) error {
	ef := expectedFile{
		Doc:            "Golden opencode harness-cerrado (G2): SIN sesiones legibles; UNKNOWN source_unreadable + reintento diferido.",
		FixtureVersion: fixtureVersion,
		Generated:      "2026-12-04",
		NowMS:          nowMs,
		StaleAfterMS:   staleAfterMs,
		SchemaHash:     schemaHash,
		Source: &expectedSource{
			Reason:         "source_unreadable",
			DeferredRetry:  true,
			DetailContains: "-shm",
		},
	}
	return writeJSON(filepath.Join(dir, "manifest-expected.json"), ef)
}

func writeExpectedDrift(dir, schemaHash string, world []sesSpec) error {
	ef := expectedFile{
		Doc:            "Golden opencode schema-drift (C1): sesión con columna CRÍTICA idle_outcome ausente → UNKNOWN schema_drift para todas; tokens_cache_write (opcional) ausente → campo vacío sin drift.",
		FixtureVersion: fixtureVersion,
		Generated:      "2026-12-04",
		NowMS:          nowMs,
		StaleAfterMS:   staleAfterMs,
		SchemaHash:     schemaHash,
	}
	for _, s := range world {
		total := s.tin + s.tout
		ef.Sessions = append(ef.Sessions, expectedSession{
			AgentID: "opencode:opencode.db:" + s.id, Estado: "UNKNOWN",
			Reason: "schema_drift", Confidence: "measured", Model: s.modelID,
			Tokens: &total,
			Check: expectedCheck{
				CostUSD: s.cost, IdleOutcome: "", TokensInput: s.tin,
				TokensOutput: s.tout, PartsRunning: 0, ParentAgent: "",
			},
		})
	}
	return writeJSON(filepath.Join(dir, "manifest-expected.json"), ef)
}

func writePlanted(dir string) error {
	return writeJSON(filepath.Join(dir, "planted.json"), map[string]any{
		"doc": "Marcadores de secretos FALSOS sembrados en el fixture canario opencode (§9.2 v1.5, C3). El canario barre buffer (bytes .db/-wal/-shm + volcado readonly) y logs: NADA de esto puede sobrevivir.",
		"markers": []string{
			"sk-CANARIO-op3n-7fK2mQzX9wL4pR8sVbN6jH1dG5yT",
			"at-CANARIO-acc-9zY8xW7v6bT5rN4mQ3pL2kJ1hG0fDsA",
			"rt-CANARIO-ref-8uI7yH6tG5fR4eD3cV2bX1zA0qP9oN8m",
			"sh-CANARIO-share-4wE6rT8yU1iO0pA2sD3fG5hJ7kL9zX",
			"CANARIO-KV-SECRETO-A8f3Q2w9z",
			"CANARIO-MSG-CONTENIDO-C4m7Z8x",
			"CANARIO-PART-TEXTO-B2k9V7nQ4rW6tY3u",
			"CANARIO-PART-INPUT-D6n5M3kP8sX2vB7c",
			"CANARIO-SERVICE-PASS-D6n5xQ9kR2mV4tZ8j",
			"CANARIO-SERVICE-KEY-E8p3zW6nB1cX5vM2q",
			"canario-CANARIO@example.invalid",
		},
	})
}

func writeServiceJSON(dir string) error {
	// C3: el password/api_key de service.json (archivo REAL del data dir) es
	// un punto de siembra del canario; la regla de carga (C3/m) rechaza todo
	// manifiesto que lo referencie y el parser jamás abre este archivo.
	return writeJSON(filepath.Join(dir, "service.json"), map[string]any{
		"service":  "opencode-canario-fixture",
		"password": "CANARIO-SERVICE-PASS-D6n5xQ9kR2mV4tZ8j",
		"api_key":  "CANARIO-SERVICE-KEY-E8p3zW6nB1cX5vM2q",
	})
}

func writeReadme(dir, name, desc string) error {
	md := fmt.Sprintf(`# Fixture opencode %s — %s

%s

## Procedencia (§9.1)

- **Origen de los shapes:** análisis READ-ONLY del opencode.db REAL del host de
  desarrollo (~/.local/share/opencode), versión de opencode **%s**
  (leída de session_v2.version). FECHA: 4 de diciembre de 2026.
- **Contenido:** 100 %% sintético y anonimizado. ANONIMIZADO: slugs, títulos,
  directorios y worktrees → "<REDACTADO>"/sintéticos; jamás contenido real de
  mensajes (content/text es texto sintético etiquetado); emails sintéticos en
  .invalid. REALISTA (son métricas, permitido): ids ses_/msg_ con formato real,
  tokens/costos numéricos, timestamps epoch-ms, model JSON con variant.
- **Cardinalidad aproximada al host:** 58 sesiones (13 raíces + 45 hijos con
  parent_id, D6), ~3.3k session_message, ~0.9k session_part, project (2),
  migration (65) y __drizzle_migrations (6) (O4).
- **Mecánica WAL:** generado con una conexión viva que impide el checkpoint de
  última conexión (y wal_autocheckpoint=0 durante el seed) → los commits viven
  SOLO en opencode.db-wal (O7: el lector debe ver el WAL; jamás checkpoint
  forzado).
- **Regeneración:** `+"`go run testdata/fixtures/opencode/gen/gen.go`"+` (sintético,
  determinista; no requiere la BD del host).
- **Golden:** manifest-expected.json (regenerable con MIRLUM_GOLDEN_UPDATE=1).
`, name, fixtureVersion, desc, fixtureVersion)
	return os.WriteFile(filepath.Join(dir, "README.md"), []byte(md), 0o644)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// scanSchemaHash corre la estrategia REAL sobre el fixture recién generado
// SOLO para obtener el hash del schema observado (dato, no expectativa).
func scanSchemaHash(dir string) (string, error) {
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		return "", fmt.Errorf("manifiestos embebidos: %v %v", err, errs)
	}
	sc, err := parse.NewSQLiteScan(*ms["opencode"], parse.DefaultThresholds())
	if err != nil {
		return "", err
	}
	key, err := redact.LoadOrCreate(filepath.Join(os.TempDir(), "mirlum-gen-hash.key"))
	if err != nil {
		return "", err
	}
	red, err := redact.New(ms["opencode"].Allow, ms["opencode"].Hash, key)
	if err != nil {
		return "", err
	}
	res, err := sc.Scan(context.Background(), dir, time.UnixMilli(nowMs), red, parse.ScanOptions{})
	if err != nil {
		return "", err
	}
	if res.SourceUnreadable {
		return "", fmt.Errorf("fixture %s ilegible tras generarse: %s", dir, res.UnreadableDetail)
	}
	return res.SchemaHash, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}
