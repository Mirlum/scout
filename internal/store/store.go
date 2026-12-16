package store

// El driver SQLite del buffer es puro-Go (modernc.org/sqlite, ADR-0001) para
// mantener CGO_ENABLED=0 y cross-compile trivial de la matriz de 5 targets
// (§8.3). El driver se registra en side-effect con el blank import.
import _ "modernc.org/sqlite"

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
)

// SchemaVersion es la versión del esquema consolidado del buffer (§5):
// tablas de contrato + auxiliar interna + agent_locations (v1.6, LOCAL-ONLY)
// + dedup_sources/dedup_state (v1.5 del esquema — Encargo re-acotado 5: el
// estado de dedup H1 vive POR FILAS en el buffer, ya no como documento JSON
// parser_state.json).
// Se verifica al abrir con error claro si desajusta. La migración 1.2 → 1.3
// (solo añade agent_locations), la 1.3 → 1.4 (re-key del contrato de
// identidad, Encargo 7/I4) y la 1.4 → 1.5 (solo añade las tablas de dedup;
// los DATOS llegan por la migración del JSON legado en el arranque del
// daemon, internal/aggregate) se aplican en la apertura del escritor; los
// lectores toleran buffers 1.2/1.3/1.4 aún sin migrar.
const SchemaVersion = "1.5"

// busyTimeoutMs: default del diseño (§5, §7): la CLI abre mode=ro con
// busy_timeout 2000 ms; el escritor también lo respeta.
const busyTimeoutMs = 2000

// ContractTables son las tablas de contrato + auxiliar + agent_locations
// (§5). Exportado para diagnóstico (doctor/canario). agent_locations va en
// el barrido de diagnósticos SOLO para los SECRETOS (canario §9.2): es
// LOCAL-ONLY por diseño (v1.6) y la ÚNICA tabla donde la ruta del proyecto
// en claro está SANCIONADA — los barridos de rutas (C4) la excluyen
// explícitamente; NUNCA viaja (samples, attrs, sync_outbox, export default).
var ContractTables = []string{
	"meta", "agents", "samples", "samples_rollup", "cursors",
	"commands", "sync_outbox", "schema_observations", "agent_locations",
	"dedup_sources", "dedup_state",
}

// ddl del buffer, EXACTO al §5 del diseño (v1.7): meta, agents (contrato de
// identidad v1: agent_id = harness:<id-nativo>, Encargo 7/I1), samples (con
// confidence NOT NULL), samples_rollup (C5), cursors (fuente = ruta relativa
// con slug hasheado y NORMALIZADA antes de hashear, NUNCA ruta en claro, C4/
// I5), commands (RESERVADA Y VACÍA), sync_outbox (truncada a 8 KB en la
// escritura, paso 4) y schema_observations (auxiliar interna, A1).
//
// CREATE TABLE IF NOT EXISTS hace la init idempotente; la verificación de
// schema_version en init() detecta buffers de otra versión.
const ddl = `
-- meta: estado del sistema (v1.1: añade host_id y hash_key_id para el sync futuro)
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,          -- 'schema_version', 'identity_version' (v1.7/I1), 'identity_migrated' (v1.7/I4), 'host_id', 'hash_key_id', 'daemon_lock_file', 'daemon_pid',
                                   -- 'install_uid' (uuid estable p/ §11), 'last_reconcile'
  value TEXT NOT NULL
);

-- agentes descubiertos (una fila por agente/sesión nativa de un harness)
CREATE TABLE IF NOT EXISTS agents (
  agent_id      TEXT PRIMARY KEY,  -- '<harness>:<id-nativo>' (contrato de identidad v1, v1.7/I1: SOLO harness + id nativo de sesión; NUNCA ruta, versión ni hash de proyecto. La PK ES la restricción UNIQUE de la composición: la misma sesión nativa → UNA fila, I2)
  harness       TEXT NOT NULL,
  version       TEXT,              -- versión del harness inferida (si se pudo determinar)
  project_hash  TEXT,              -- hash local del slug/ruta de proyecto (§6.2; NUNCA la ruta en claro; DATO de correlación, no identidad — I1)
  parent_agent_id TEXT,            -- D6/X2 (v1.5): relación raíz→subagente; NULL = sesión raíz; el conteo de "agentes" en status es de SESIONES RAÍZ (presentación, X2)
  first_seen    INTEGER NOT NULL,  -- epoch ms
  last_seen     INTEGER NOT NULL   -- epoch ms
);
CREATE INDEX IF NOT EXISTS idx_agents_harness ON agents(harness, last_seen DESC);

-- muestras: cada medición de estado de un agente (el corazón del hito 1)
CREATE TABLE IF NOT EXISTS samples (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,   -- = sync_seq (monótono local, patrón fleet_events.seq)
  agent_id    TEXT NOT NULL REFERENCES agents(agent_id),
  ts          INTEGER NOT NULL,    -- epoch ms
  model       TEXT,                -- nombre del modelo (allowlist)
  tokens      INTEGER,             -- tokens del periodo de la muestra (in+out; desglose en attrs si existe)
  estado      TEXT NOT NULL,       -- 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN'  (§1.5)
  confidence  TEXT NOT NULL,       -- 'measured' | 'estimated'                    (§1.5)
  attrs       TEXT                 -- JSON SOLO-MÉTRICAS (allowlist; ≤ 8 KB; incluye status_reason, cost_usd si la fuente lo da, conteo de tool calls). Nada de contenido.
);
CREATE INDEX IF NOT EXISTS idx_samples_agent_ts ON samples(agent_id, ts DESC);
CREATE INDEX IF NOT EXISTS idx_samples_estado ON samples(estado, ts DESC);
-- rollup horario (v1.2, C5): agregados derivados de samples ANTES de podar el crudo;
-- el borrado del crudo a 7 días no pierde las series largas
CREATE TABLE IF NOT EXISTS samples_rollup (
  bucket_start INTEGER NOT NULL,      -- epoch ms alineado a 1 hora
  agent_id     TEXT NOT NULL REFERENCES agents(agent_id),
  tokens_in    INTEGER NOT NULL DEFAULT 0,   -- desglose si la fuente lo provee (attrs); si no, total en tokens_in
  tokens_out   INTEGER NOT NULL DEFAULT 0,
  cost_usd     REAL,                         -- si disponible en la fuente
  max_estado   TEXT NOT NULL,                -- máxima severidad del bucket (OK < WARNING < CRITICAL; UNKNOWN se cuenta aparte)
  samples      INTEGER NOT NULL,             -- nº de muestras del bucket
  PRIMARY KEY (bucket_start, agent_id)
);

-- cursores del watcher/extractor (por fuente; el watch es por DIRECTORIO, el cursor por fuente)
CREATE TABLE IF NOT EXISTS cursors (
  fuente      TEXT PRIMARY KEY,    -- ruta RELATIVA al root vigilado con slug hasheado (p. ej. '<H1>/<uuid>.jsonl') o identificador de tabla: NUNCA ruta absoluta en claro (C4). v1.7/I5: la entrada se NORMALIZA antes de hashear (separadores/mayúsculas/8.3 de Windows)
  cursor      TEXT NOT NULL,       -- offset de archivo | rowid/orderBy
  inode       TEXT,                -- inodo/file-id del OS (sobrevive a renombres de transcript)
  updated_at  INTEGER NOT NULL
);

-- RESERVADA Y VACÍA en hito 1: canal de control futuro (§4)
-- (id, agente, acción, estado, ts). El daemon solo la crea; ningún comando la llena.
CREATE TABLE IF NOT EXISTS commands (
  id       TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL,
  action   TEXT NOT NULL,          -- 'pause' | 'switch_model' | 'deploy' | ...
  estado   TEXT NOT NULL,          -- 'pending' | 'accepted' | 'rejected' | 'done' | 'failed'
  ts       INTEGER NOT NULL
);

-- outbox de sincronización futura (NO se envía en hito 1; solo se marca)
CREATE TABLE IF NOT EXISTS sync_outbox (
  sync_seq  INTEGER PRIMARY KEY,   -- samples.id u otros eventos push-ables
  kind      TEXT NOT NULL,         -- 'sample' | 'state_change' | 'drift' | 'warning' | 'critical'
  payload   TEXT NOT NULL,         -- JSON ya redactado y TRUNCADO A 8 KB (límite S6a)
  ready_at  INTEGER NOT NULL,
  sent_at   INTEGER                -- NULL = pendiente (para el push futuro)
);

-- AUXILIAR INTERNA (no parte del contrato de sync): registro de shapes observados
-- para alimentar UNKNOWN: schema_drift y schema_unverified (A1) (§1.5, §9.5)
CREATE TABLE IF NOT EXISTS schema_observations (
  harness TEXT NOT NULL, strategy TEXT NOT NULL,
  schema_hash TEXT NOT NULL,       -- hash estable del shape observado (claves de entries/columnas)
  first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
  sample_ok INTEGER NOT NULL, sample_unknown INTEGER NOT NULL,
  PRIMARY KEY (harness, strategy, schema_hash)
);

-- LOCAL-ONLY (v1.6, punto 3): ubicación del agente y nombre legible. FUERA
-- del contrato de sync (jamás en samples, attrs, sync_outbox, export por
-- defecto ni logs; la política paths.path_policy solo relaja el export y el
-- push futuro — NUNCA status local). La ruta en claro vive SOLO aquí (y en
-- la presentación local de la tabla de status): opencode la aporta de
-- session_v2.directory (forward-slashes, O1), claude-code del campo cwd del
-- JSONL (H3). JAMÁS se reconstruye decodificando un slug (R5/H4). El canario
-- §9.2 barre esta tabla contra los SECRETOS y la excluye (sancionado) de los
-- barridos de rutas en claro.
CREATE TABLE IF NOT EXISTS agent_locations (
  agent_id          TEXT PRIMARY KEY,  -- '<harness>:<id-nativo>' (contrato de identidad v1, I1; FK lógica a agents — sin REFERENCES: agents se poda antes). PK = agent_id: el upsert NO crea filas distintas por variación de la ruta (la ruta dejó de estar en la clave, I5)
  working_directory TEXT,              -- ruta del proyecto en claro (LOCAL-ONLY); NULL = desconocida (no se reconstruye desde el slug, R5)
  host              TEXT NOT NULL,     -- host_id de meta (§5, sync futuro); no viaja
  display_name      TEXT NOT NULL,     -- nombre legible: '<carpeta-del-proyecto> <id-corto-de-sesión>' (p. ej. 'mi-proyecto b3f5F'); el título de la sesión NO se usa (contenido derivado del prompt, v1.6)
  updated_at        INTEGER NOT NULL   -- epoch ms
);

-- LOCAL-ONLY (v1.5 del esquema — Encargo re-acotado 5): estado de dedup H1
-- POR FILAS (ya no el documento JSON parser_state.json). FUERA del contrato
-- de sync: jamás en samples, attrs, sync_outbox, cursors ni export. La
-- escritura es incremental (lote por fuente — dif de la pasada contra el
-- estado previo: upserts de ids nuevos/cambiados + deletes de evictados;
-- JAMÁS se materializa el árbol completo — hereda la garantía del Save
-- streaming que reemplaza) y la CARGA es por fuente bajo demanda
-- (O(estado activo), no O(histórico): solo se lee lo que el ciclo toca).
-- El CWD del estado JAMÁS se persiste (§6.2: viaja solo por redact — hoy
-- solo en memoria del daemon entre pasadas). Filas por (fuente, id): el
-- dedup H1 es por message.id DENTRO de una fuente; la consolidación FIFO
-- del cap (internal/aggregate) es por id. Fuente = la MISMA clave segura
-- de cursors.fuente (C4, v2 del formato legado): el estado viaja con su
-- cursor.
CREATE TABLE IF NOT EXISTS dedup_sources (
  fuente        TEXT PRIMARY KEY,  -- fuente-segura (misma clave que cursors.fuente, C4)
  first_seen_ms INTEGER NOT NULL,  -- epoch ms de la primera línea de la fuente
  last_seen_ms  INTEGER NOT NULL,  -- epoch ms de la última (orden de actividad para el cap GLOBAL)
  last_timestamp TEXT,              -- ISO 8601 cruda de la última línea con timestamp
  model         TEXT,              -- último modelo visto (allowlist)
  version       TEXT,              -- versión del CLI del harness (insumo de drift, H3)
  session_id    TEXT,              -- id de sesión nativo (allowlist)
  tool_calls    INTEGER NOT NULL DEFAULT 0,  -- bloques tool_use (SOLO conteo)
  spawned       TEXT,              -- JSON array de agentIds sembrados (H2: ids nativos, sin contenido)
  next_ord      INTEGER NOT NULL DEFAULT 0,  -- secuencia FIFO por fuente (ord de la próxima entrada)
  updated_at    INTEGER NOT NULL   -- epoch ms del último toque (retención/poda de fuentes dormidas, §6.1)
);
-- filas de usage dedupado por (fuente, message.id): ÚLTIMO valor gana (H1).
-- '__consolidated__' es la entrada sintética del cap (suma de evictados —
-- los totales acumulados quedan EXACTOS, ver internal/aggregate).
CREATE TABLE IF NOT EXISTS dedup_state (
  fuente        TEXT NOT NULL,
  id            TEXT NOT NULL,     -- message.id (H1) o '__consolidated__'
  input_tokens      INTEGER NOT NULL DEFAULT 0,
  output_tokens     INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,   -- cache_read_input_tokens (H3)
  cache_creation_tokens INTEGER NOT NULL DEFAULT 0, -- cache_creation_input_tokens (H3)
  ord           INTEGER NOT NULL,  -- orden FIFO dentro de la fuente (frente = MIN(ord))
  PRIMARY KEY (fuente, id)
);
-- el frente del FIFO por fuente (evicción del cap: ORDER BY ord LIMIT n).
CREATE INDEX IF NOT EXISTS idx_dedup_state_ord ON dedup_state(fuente, ord);
`

// Modo de apertura del buffer (§5, D5).
type Mode int

const (
	// ModeWriter: apertura en modo WAL como ÚNICO escritor (daemon o CLI
	// one-shot con el lock a nivel de SO, C2 — el lock es del archivo
	// daemon.lock, JAMÁS del SQLite). Una sola conexión abierta.
	ModeWriter Mode = iota
	// ModeReadOnly: apertura mode=ro para la CLI (D5): WAL permite lectores
	// concurrentes sin bloquear al escritor. busy_timeout 2000 ms.
	ModeReadOnly
)

// ErrReadOnly se devuelve si se intenta escribir en una conexión readonly.
var ErrReadOnly = errors.New("store: conexión de solo lectura (mode=ro, D5) — el buffer solo lo escribe el único escritor (C2)")

// Store es el buffer SQLite local <datadir>/buffer.db (§5). El paso 4
// (TODO(M1.4)) añade la lógica de escritura de muestras; aquí: esquema +
// init/migración idempotente + verificación de schema_version + helpers de
// transacción.
type Store struct {
	path string
	mode Mode
	db   *sql.DB
}

// Open abre el buffer en el modo pedido y deja el esquema verificado (§5):
// en escritor, init idempotente del DDL + schema_version; en lector,
// verificación de schema_version con error claro si desajusta.
func Open(path string, mode Mode) (*Store, error) {
	var u url.URL
	u.Scheme = "file"
	u.Path = "/" + filepath.ToSlash(path) // forma autoritativa URI en Windows: /C:/...

	q := url.Values{}
	switch mode {
	case ModeWriter:
		q.Set("_txlock", "immediate") // el escritor único toma lock de escritura al empezar la tx, no al primer write
		for _, p := range []string{
			"busy_timeout(" + fmt.Sprint(busyTimeoutMs) + ")", // §5: 2000 ms
			"journal_mode(WAL)",        // WAL: lectores concurrentes de la CLI sin bloquear (D5)
			"synchronous(FULL)",        // WAL + FULL: fsync del WAL por commit — un kill -9 (SIGKILL/taskkill) NO debe perder datos commiteados (Encargo 5: durabilidad tras interrupción)
			"foreign_keys(ON)",         // samples/rollup referencian agents
			"auto_vacuum(INCREMENTAL)", // §5: incremental_vacuum + auto_vacuum=incremental
		} {
			q.Add("_pragma", p)
		}
	case ModeReadOnly:
		q.Set("mode", "ro") // D5: la CLI consume el buffer directo, readonly
		q.Add("_pragma", "busy_timeout("+fmt.Sprint(busyTimeoutMs)+")")
	default:
		return nil, fmt.Errorf("store: modo de apertura %d no conocido", mode)
	}
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store: abriendo %s: %w", path, err)
	}
	s := &Store{path: path, mode: mode, db: db}
	if mode == ModeWriter {
		// ÚNICO escritor (§5): una sola conexión; C2 — el lock de daemon es
		// a nivel de SO sobre daemon.lock, jamás bloqueo del SQLite.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		// Lectores CLI: WAL permite concurrencia; pocas conexiones bastan.
		db.SetMaxOpenConns(2)
	}

	switch mode {
	case ModeWriter:
		if err := s.init(); err != nil {
			db.Close()
			return nil, err
		}
	case ModeReadOnly:
		// Un file:...?mode=ro sobre una BD inexistente falla al primer uso;
		// ping + verificación de versión dan el error claro en Open.
		if err := db.Ping(); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: buffer %s no abrible en modo ro (¿existe?, D2: BD viva exige .db/-wal/-shm legibles): %w", path, err)
		}
		if err := s.verifyVersion(); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

// init ejecuta el DDL idempotente (§5) y deja (o verifica) schema_version en
// meta. Con error claro si la versión del buffer desajusta (§5).
func (s *Store) init() error {
	// ¿El buffer ya existe? (tablas de contrato + meta). Un buffer nuevo no
	// tiene ninguna; uno existente se verifica ANTES de tocar nada.
	var pre int
	if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('meta','agents','samples','samples_rollup','cursors','commands','sync_outbox','schema_observations')`).Scan(&pre); err != nil {
		return fmt.Errorf("store: inspeccionando sqlite_master: %w", err)
	}
	if pre == 0 {
		// Buffer nuevo: DDL §5 + schema_version, todo antes de servir datos.
		if _, err := s.db.Exec(ddl); err != nil {
			return fmt.Errorf("store: DDL §5 sobre %s: %w", s.path, err)
		}
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('schema_version', ?)`, SchemaVersion); err != nil {
			return fmt.Errorf("store: insertando schema_version: %w", err)
		}
		// El contrato de identidad (Encargo 7/I6) también en buffers FRESCOS:
		// la clave existe fuera de la migración (sin migración que la escriba).
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('identity_version', '1')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
			return fmt.Errorf("store: insertando identity_version: %w", err)
		}
		return nil
	}
	// Buffer existente: la versión se verifica PRIMERO (error claro si
	// desajusta o falta, §5); el DDL idempotente corre solo después (asegura
	// tablas/índices faltantes de una migración ligera).
	var v string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: buffer %s sin fila schema_version en meta — buffer de una versión no reconocida (§5)", s.path)
		}
		return fmt.Errorf("store: buffer %s con tablas pero sin schema_version legible (%v) — buffer de una versión no reconocida (§5)", s.path, err)
	}
	switch v {
	case SchemaVersion:
		// Versión vigente.
	case "1.2", "1.3", "1.4":
		// MIGRACIÓN (v1.6/v1.7/v1.5-esquema): 1.2 → 1.3 añade la tabla
		// agent_locations (CREATE TABLE IF NOT EXISTS del DDL, abajo). 1.3 →
		// 1.4 (y 1.2 → 1.4 directo) re-key-ea el contrato de identidad
		// (Encargo 7/I4): filas legacy 'harness:<fuente-segura>:<nativo>' →
		// 'harness:<nativo>', fusionando duplicados SIN perder muestras.
		// 1.4 → 1.5 (Encargo re-acotado 5) solo AÑADE las tablas dedup_
		// sources/dedup_state (DDL idempotente, abajo): ningún dato
		// existente se toca; los DATOS del estado de dedup legado llegan por
		// la migración de parser_state.json en el arranque del daemon
		// (internal/aggregate, Load). Ningún otro dato de las tablas
		// existentes se toca ni reescribe.
	default:
		return fmt.Errorf("store: schema_version desajustado en %s: buffer %q, soportado %q — usa la versión de scout que creó el buffer o migra (§5)", s.path, v, SchemaVersion)
	}
	if _, err := s.db.Exec(ddl); err != nil {
		return fmt.Errorf("store: DDL §5 sobre %s: %w", s.path, err)
	}
	if v != SchemaVersion {
		// Migración aplicada: identidad (I4, solo buffers pre-1.4) y registro
		// de la versión nueva.
		if v == "1.2" {
			// El DDL idempotente NO añade columnas a una tabla existente:
			// un buffer 1.2 puede carecer de las columnas que v1.5/v1.6
			// añaden a agents (version/project_hash/parent_agent_id) —
			// ALTER TABLE ADD COLUMN garantizado (introspección O4/C1).
			if err := ensureAgentCols(s.db); err != nil {
				return fmt.Errorf("store: columnas de agents del buffer 1.2 en %s: %w", s.path, err)
			}
		}
		fusionadas, err := migrateIdentidad(s.db)
		if err != nil {
			return fmt.Errorf("store: migración de identidad 1.2/1.3 → 1.4 sobre %s: %w", s.path, err)
		}
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('identity_version', '1')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
			return fmt.Errorf("store: meta.identity_version: %w", err)
		}
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('identity_migrated', ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, fmt.Sprint(fusionadas)); err != nil {
			return fmt.Errorf("store: meta.identity_migrated: %w", err)
		}
		if _, err := s.db.Exec(`UPDATE meta SET value = ? WHERE key = 'schema_version'`, SchemaVersion); err != nil {
			return fmt.Errorf("store: actualizando schema_version tras migración: %w", err)
		}
	}
	// Tras cualquier cierre abrupto (kill -9, taskkill), el WAL puede tener
	// marcos commiteados que aún no se fusionaron al .db principal (no hubo
	// cierre limpio con checkpoint). Al abrir en modo writer, forzamos un
	// checkpoint TRUNCATE para recuperar esos datos. Si falla (WAL vacío,
	// -shm corrupto, etc.) lo ignoramos: el siguiente ciclo de escritura
	// reintentará implícitamente.
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return nil
}

// ensureAgentCols añade a agents las columnas opcionales que falten
// (buffers 1.2: version/project_hash/parent_agent_id). ALTER TABLE ADD
// COLUMN en SQLite: añadidas al final con NULL — compatible con el upsert.
func ensureAgentCols(db *sql.DB) error {
	tiene := map[string]bool{}
	crows, err := db.Query(`PRAGMA table_info(agents)`)
	if err != nil {
		return fmt.Errorf("store: PRAGMA table_info(agents): %w", err)
	}
	for crows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if crows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) == nil {
			tiene[name] = true
		}
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return err
	}
	for _, c := range []struct{ name, ddl string }{
		{"version", `TEXT`},
		{"project_hash", `TEXT`},
		{"parent_agent_id", `TEXT`},
	} {
		if tiene[c.name] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE agents ADD COLUMN ` + c.name + ` ` + c.ddl); err != nil {
			return fmt.Errorf("store: ALTER TABLE agents ADD COLUMN %s: %w", c.name, err)
		}
	}
	return nil
}

// verifyVersion verifica schema_version en un lector (error claro si
// desajusta o falta). Tolerante con buffers "1.2"/"1.3"/"1.4" AÚN sin migrar
// (v1.6/v1.7/Encargo re-acotado 5: la migración corre en el escritor): las
// lecturas de agent_locations toleran la tabla ausente (LoadAgentLocations)
// y los ids legacy se presentan tal cual hasta que el escritor re-key-ee (I4).
// Las tablas dedup_* son de ESCRITURA (solo el daemon las toca): un lector
// nunca las consulta.
func (s *Store) verifyVersion() error {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: buffer %s sin schema_version en meta (§5)", s.path)
	case err != nil:
		return fmt.Errorf("store: leyendo schema_version de %s: %w", s.path, err)
	case v != SchemaVersion && v != "1.2" && v != "1.3" && v != "1.4":
		return fmt.Errorf("store: schema_version desajustado en %s: buffer %q, soportado %q — usa la versión de scout que creó el buffer o migra (§5)", s.path, v, SchemaVersion)
	}
	return nil
}

// Path devuelve la ruta del buffer.
func (s *Store) Path() string { return s.path }

// Mode devuelve el modo de apertura.
func (s *Store) Mode() Mode { return s.mode }

// DB expone la conexión subyacente para consultas de diagnóstico (doctor,
// canario de privacidad §9.2) y para el acceso de lectura del paso 4-5.
// Las escrituras SOLO por WithTx (único escritor, C2).
func (s *Store) DB() *sql.DB { return s.db }

// Close cierra la conexión.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// WithTx ejecuta fn dentro de una transacción del escritor único con commit
// atómico; un error de fn hace rollback y se propaga. En modo readonly
// devuelve ErrReadOnly.
func (s *Store) WithTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if s.mode != ModeWriter {
		return ErrReadOnly
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	if err := fn(tx); err != nil {
		rb := tx.Rollback()
		if rb != nil && !errors.Is(rb, sql.ErrTxDone) {
			return fmt.Errorf("store: fn: %v (rollback: %w)", err, rb)
		}
		return fmt.Errorf("store: fn: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

// GetMeta lee una clave de meta (§5). Devuelve sql.ErrNoRows si no está.
func (s *Store) GetMeta(key string) (string, error) {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v); err != nil {
		return "", err
	}
	return v, nil
}

// SetMeta escribe (upsert) una clave de meta (§5): schema_version, host_id,
// hash_key_id, daemon_lock_file, daemon_pid, install_uid, last_reconcile.
// Requiere escritor.
func (s *Store) SetMeta(key, value string) error {
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
		return err
	})
}
