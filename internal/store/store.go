package store

// The buffer's SQLite driver is pure Go (modernc.org/sqlite, ADR-0001) to
// keep CGO_ENABLED=0 and make cross-compiling the 5-target matrix trivial
// (§8.3). The driver registers itself as a side effect through the blank
// import.
import _ "modernc.org/sqlite"

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
)

// SchemaVersion is the consolidated buffer schema version (§5): contract
// tables + internal auxiliary table + agent_locations (v1.6, LOCAL-ONLY) +
// dedup_sources/dedup_state (schema v1.5 — Task re-scoped 5: the H1 dedup
// state lives BY ROWS in the buffer, no longer as a parser_state.json JSON
// document) + definitions/definition_occurrences/definition_links (v1.18,
// LOCAL-ONLY — definition discovery, spec «descubrimiento de definiciones»
// v0.1 adopted: the logical identity of agent/skill definitions, their
// physical copies with an HMAC fingerprint, and the session↔definition
// links).
// It is verified on open with a clear error if it does not match. The 1.2 →
// 1.3 migration (only adds agent_locations), 1.3 → 1.4 (re-key of the
// identity contract, Task 7/I4), 1.4 → 1.5 (only adds the dedup tables;
// DATA arrives through the legacy JSON migration at daemon startup,
// internal/aggregate), 1.5 → 1.6 (only ADDS the three definition tables; no
// existing data is touched), 1.6 → 1.7 (only ADDS the LOCAL-ONLY
// agent_locations.title column for Antigravity's real session title) and
// 1.7 → 1.8 (only ADDS the LOCAL-ONLY agent_locations.subagent column for
// Antigravity's verified subagent display name) and 1.8 → 1.9 (phase 2:
// per-buffer instance_id in meta, sync_outbox re-keyed on a monotonic
// outbox_id with terminal acked_at/ack_status, outbox_gaps table for
// discarded ranges, and normalization of legacy mixed truncation markers)
// run when the writer opens; readers tolerate unmigrated 1.2/1.3/1.4/1.5/
// 1.6/1.7/1.8/1.9 buffers. 1.9 → 1.10 adds the task_inbox table (phase 3:
// persistent central task inbox with stored results pending upload).
const SchemaVersion = "1.10"

// busyTimeoutMs is the design default (§5, §7): the CLI opens mode=ro with
// busy_timeout 2000 ms; the writer respects it too.
const busyTimeoutMs = 2000

// ContractTables contains the contract + auxiliary + agent_locations +
// definition-discovery tables (§5, v1.18). It is exported for diagnostics
// (doctor/canary). agent_locations AND definition_occurrences are included in
// diagnostic sweeps ONLY for SECRETS (canary §9.2): they are LOCAL-ONLY by
// design (v1.6/v1.18) and are the tables where a cleartext local path is
// SANCTIONED (agent_locations.working_directory, definition_occurrences.path)
// — path sweeps (C4/§9.2) explicitly exclude them; the paths NEVER travel
// (samples, attrs, sync_outbox, default export). definitions.description is
// LOCAL-ONLY user text (not exported by default, spec P2).
var ContractTables = []string{
	"meta", "agents", "samples", "samples_rollup", "cursors",
	"commands", "sync_outbox", "outbox_gaps", "task_inbox", "schema_observations", "agent_locations",
	"dedup_sources", "dedup_state",
	// v1.18 definition discovery (LOCAL-ONLY, canary-sanctioned): the privacy
	// sweep covers them — definitions.description and definition_occurrences.path
	// never carry a secret, and the cleartext path lives ONLY in
	// definition_occurrences (like agent_locations).
	"definitions", "definition_occurrences", "definition_links",
}

// ddl is the buffer DDL, EXACTLY as specified in §5 of the design (v1.7):
// meta, agents (identity contract v1: agent_id = harness:<native-id>, Task
// 7/I1), samples (with confidence NOT NULL), samples_rollup (C5), cursors
// (fuente = relative path with a hashed and NORMALIZED slug, NEVER a
// cleartext path, C4/I5), commands (RESERVED AND EMPTY), sync_outbox
// (truncated to 8 KB on write, step 4), and schema_observations (internal
// auxiliary table, A1).
//
// CREATE TABLE IF NOT EXISTS makes initialization idempotent; the
// schema_version check in init() detects buffers from another version.
const ddl = `
-- meta: system state (v1.1: adds host_id and hash_key_id for future sync)
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,          -- 'schema_version', 'identity_version' (v1.7/I1), 'identity_migrated' (v1.7/I4), 'host_id', 'hash_key_id', 'daemon_lock_file', 'daemon_pid',
                                   -- 'install_uid' (stable uuid for §11), 'last_reconcile'
  value TEXT NOT NULL
);

-- discovered agents (one row per agent/native session of a harness)
CREATE TABLE IF NOT EXISTS agents (
  agent_id      TEXT PRIMARY KEY,  -- '<harness>:<native-id>' (identity contract v1, v1.7/I1: ONLY harness + native session id; NEVER path, version or project hash. The PK IS the UNIQUE constraint of the composition: the same native session → ONE row, I2)
  harness       TEXT NOT NULL,
  version       TEXT,              -- harness version inferred (if it could be determined)
  project_hash  TEXT,              -- local hash of the project slug/path (§6.2; NEVER the cleartext path; CORRELATION data, not identity — I1)
  parent_agent_id TEXT,            -- D6/X2 (v1.5): root→subagent relation; NULL = root session; the "agents" count in status counts ROOT SESSIONS (presentation, X2)
  first_seen    INTEGER NOT NULL,  -- epoch ms
  last_seen     INTEGER NOT NULL   -- epoch ms
);
CREATE INDEX IF NOT EXISTS idx_agents_harness ON agents(harness, last_seen DESC);

-- samples: each state measurement of an agent (the heart of milestone 1)
CREATE TABLE IF NOT EXISTS samples (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,   -- = sync_seq (locally monotonic, fleet_events.seq pattern)
  agent_id    TEXT NOT NULL REFERENCES agents(agent_id),
  ts          INTEGER NOT NULL,    -- epoch ms
  model       TEXT,                -- model name (allowlist)
  tokens      INTEGER,             -- tokens for the sample period (in+out; breakdown in attrs if present)
  estado      TEXT NOT NULL,       -- 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN'  (§1.5)
  confidence  TEXT NOT NULL,       -- 'measured' | 'estimated'                    (§1.5)
  attrs       TEXT                 -- METRICS-ONLY JSON (allowlist; ≤ 8 KB; includes status_reason, cost_usd when the source provides it, tool call count). No content.
);
CREATE INDEX IF NOT EXISTS idx_samples_agent_ts ON samples(agent_id, ts DESC);
CREATE INDEX IF NOT EXISTS idx_samples_estado ON samples(estado, ts DESC);
-- hourly rollup (v1.2, C5): aggregates derived from samples BEFORE pruning the raw ones;
-- deleting the raw data at 7 days does not lose the long series
CREATE TABLE IF NOT EXISTS samples_rollup (
  bucket_start INTEGER NOT NULL,      -- epoch ms aligned to 1 hour
  agent_id     TEXT NOT NULL REFERENCES agents(agent_id),
  tokens_in    INTEGER NOT NULL DEFAULT 0,   -- breakdown when the source provides it (attrs); otherwise total in tokens_in
  tokens_out   INTEGER NOT NULL DEFAULT 0,
  cost_usd     REAL,                         -- when available in the source
  max_estado   TEXT NOT NULL,                -- max severity in the bucket (OK < WARNING < CRITICAL; UNKNOWN counted separately)
  samples      INTEGER NOT NULL,             -- number of samples in the bucket
  PRIMARY KEY (bucket_start, agent_id)
);

-- watcher/extractor cursors (per source; the watch is per DIRECTORY, the cursor per source)
CREATE TABLE IF NOT EXISTS cursors (
  fuente      TEXT PRIMARY KEY,    -- path RELATIVE to the watched root with a hashed slug (e.g. '<H1>/<uuid>.jsonl') or table identifier: NEVER a cleartext absolute path (C4). v1.7/I5: the entry is NORMALIZED before hashing (separators/case/Windows 8.3)
  cursor      TEXT NOT NULL,       -- file offset | rowid/orderBy
  inode       TEXT,                -- OS inode/file-id (survives transcript renames)
  updated_at  INTEGER NOT NULL
);

-- RESERVED AND EMPTY in milestone 1: future control channel (§4)
-- (id, agent, action, estado, ts). Only the daemon creates it; no command fills it.
CREATE TABLE IF NOT EXISTS commands (
  id       TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL,
  action   TEXT NOT NULL,          -- 'pause' | 'switch_model' | 'deploy' | ...
  estado   TEXT NOT NULL,          -- 'pending' | 'accepted' | 'rejected' | 'done' | 'failed'
  ts       INTEGER NOT NULL
);

-- outbox for sync (phase 2: monotonic outbox_id per installation; acked_at
-- marks a terminal ack, NEVER a mere send attempt)
CREATE TABLE IF NOT EXISTS sync_outbox (
  outbox_id  INTEGER PRIMARY KEY AUTOINCREMENT, -- monotonic per buffer, never reused (own counter, not samples.id)
  sync_seq   INTEGER,              -- optional reference to samples.id or other pushable local seq
  kind       TEXT NOT NULL,        -- 'sample' | 'state_change' | 'drift' | 'warning' | 'critical'
  payload    TEXT NOT NULL,        -- JSON already redacted and TRUNCATED TO 8 KB (S6a limit)
  ready_at   INTEGER NOT NULL,
  acked_at   INTEGER,              -- NULL = pending; set only after durable ack (accepted/duplicate/permanent rejection)
  ack_status TEXT                  -- 'accepted' | 'duplicate' | 'rejected_permanent' | NULL
);
CREATE INDEX IF NOT EXISTS idx_outbox_pending ON sync_outbox(acked_at, outbox_id);
CREATE INDEX IF NOT EXISTS idx_outbox_sync_seq ON sync_outbox(sync_seq);

-- LOCAL transport bookkeeping (schema 1.9): ranges of outbox ids discarded
-- without confirmation (retention, dedupe window or disk cap). Reported in
-- every heartbeat until the central acknowledges them; only this metadata
-- travels, never the discarded payloads.
CREATE TABLE IF NOT EXISTS outbox_gaps (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  from_outbox_id INTEGER NOT NULL,
  to_outbox_id   INTEGER NOT NULL,
  reason         TEXT NOT NULL,     -- 'retention' | 'disk_cap'
  discarded_at   INTEGER NOT NULL,
  acked_at       INTEGER,           -- NULL = not yet confirmed by the central
  CHECK (from_outbox_id > 0 AND to_outbox_id >= from_outbox_id)
);
CREATE INDEX IF NOT EXISTS idx_outbox_gaps_unacked ON outbox_gaps(acked_at, from_outbox_id);

-- task inbox (schema 1.10, phase 3): persistent per-node task state and
-- stored result. A result is persisted BEFORE any upload attempt and is
-- re-uploaded until the central acknowledges it. Duplicate deliveries of a
-- terminal task return the stored result without re-execution.
CREATE TABLE IF NOT EXISTS task_inbox (
  task_id           TEXT PRIMARY KEY,
  type              TEXT NOT NULL,
  version           INTEGER NOT NULL,
  args              TEXT NOT NULL,          -- raw JSON arguments as received
  issued_at_ms      INTEGER NOT NULL,
  expires_at_ms     INTEGER NOT NULL,
  central_key_id    TEXT NOT NULL,
  signature         TEXT NOT NULL,
  state             TEXT NOT NULL,          -- 'received' | 'executing' | 'done' | 'rejected'
  received_at_ms    INTEGER NOT NULL,
  started_at_ms     INTEGER,
  finished_at_ms    INTEGER,
  result_json       TEXT,                   -- full contract.TaskResult JSON once terminal
  uploaded_at_ms    INTEGER,                -- NULL = result not yet acknowledged by the central
  last_error_code   TEXT
);
CREATE INDEX IF NOT EXISTS idx_task_inbox_runnable ON task_inbox(state, received_at_ms);
CREATE INDEX IF NOT EXISTS idx_task_inbox_upload ON task_inbox(uploaded_at_ms, finished_at_ms);

-- INTERNAL AUXILIARY (not part of the sync contract): registry of observed shapes
-- feeding UNKNOWN: schema_drift and schema_unverified (A1) (§1.5, §9.5)
CREATE TABLE IF NOT EXISTS schema_observations (
  harness TEXT NOT NULL, strategy TEXT NOT NULL,
  schema_hash TEXT NOT NULL,       -- stable hash of the observed shape (entry keys/columns)
  first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
  sample_ok INTEGER NOT NULL, sample_unknown INTEGER NOT NULL,
  PRIMARY KEY (harness, strategy, schema_hash)
);

-- LOCAL-ONLY (v1.6, point 3): agent location and readable name. OUTSIDE
-- the sync contract (never in samples, attrs, sync_outbox, default export
-- or logs; the paths.path_policy policy only relaxes export and the
-- future push — NEVER local status). The cleartext path lives ONLY here (and
-- in the local presentation of the status table): opencode provides it from
-- session_v2.directory (forward-slashes, O1), claude-code from the cwd field
-- of the JSONL (H3). It is NEVER rebuilt by decoding a slug (R5/H4). The canary
-- §9.2 sweeps this table against the SECRETS and excludes it (sanctioned) from
-- cleartext-path sweeps.
CREATE TABLE IF NOT EXISTS agent_locations (
  agent_id          TEXT PRIMARY KEY,  -- '<harness>:<native-id>' (identity contract v1, I1; logical FK to agents — no REFERENCES: agents is pruned first). PK = agent_id: the upsert does NOT create different rows for path variation (the path stopped being in the key, I5)
  working_directory TEXT,              -- cleartext project path (LOCAL-ONLY); NULL = unknown (not rebuilt from the slug, R5)
  host              TEXT NOT NULL,     -- host_id from meta (§5, future sync); does not travel
  display_name      TEXT NOT NULL,     -- readable name: '<project-folder> <short-session-id>' (e.g. 'my-project b3f5F'); the session title is NOT used (content derived from the prompt, v1.6)
  title             TEXT,              -- LOCAL-ONLY real session title (v1.7, Antigravity summaries protobuf; content-derived text — shown only in the local table, NEVER in --json/export; NULL = unknown)
  subagent          TEXT,              -- LOCAL-ONLY verified Antigravity subagent display name (v1.8, link descriptor role/typeName; pattern-redacted — shown only in the local table label '<session> · <subagent> - <id>', NEVER in --json/export; NULL = unknown/not a verified subagent)
  updated_at        INTEGER NOT NULL   -- epoch ms
);

-- LOCAL-ONLY (v1.5 of the schema — re-scoped Task 5): H1 dedup state
-- BY ROW (no longer the JSON document parser_state.json). OUTSIDE the sync
-- contract: never in samples, attrs, sync_outbox, cursors nor export. The
-- write is incremental (batch per source — diff of this pass against the
-- previous state: upserts of new/changed ids + deletes of evicted rows;
-- the full tree is NEVER materialized — it inherits the guarantee of the Save
-- streaming it replaces) and the LOAD is per source on demand
-- (O(active state), not O(history): only what the cycle touches is read).
-- The state's CWD is NEVER persisted (§6.2: it travels only via redact — today
-- only in the daemon's memory between passes). Rows per (source, id): the
-- H1 dedup is per message.id INSIDE a source; the FIFO consolidation
-- of the cap (internal/aggregate) is per id. Source = the SAME safe key as
-- cursors.fuente (C4, v2 of the legacy format): the state travels with its
-- cursor.
CREATE TABLE IF NOT EXISTS dedup_sources (
  fuente        TEXT PRIMARY KEY,  -- source-safe (same key as cursors.fuente, C4)
  first_seen_ms INTEGER NOT NULL,  -- epoch ms of the first line of the source
  last_seen_ms  INTEGER NOT NULL,  -- epoch ms of the last one (activity order for the GLOBAL cap)
  last_timestamp TEXT,              -- raw ISO 8601 of the last line with a timestamp
  model         TEXT,              -- last model seen (allowlist)
  version       TEXT,              -- harness CLI version (drift input, H3)
  session_id    TEXT,              -- native session id (allowlist)
  tool_calls    INTEGER NOT NULL DEFAULT 0,  -- tool_use blocks (COUNT only)
  spawned       TEXT,              -- JSON array of seeded agentIds (H2: native ids, no content)
  next_ord      INTEGER NOT NULL DEFAULT 0,  -- FIFO sequence per source (ord of the next entry)
  updated_at    INTEGER NOT NULL   -- epoch ms of the last touch (retention/pruning of dormant sources, §6.1)
);
-- deduped usage rows by (source, message.id): LAST value wins (H1).
-- '__consolidated__' is the cap's synthetic entry (sum of evicted rows —
-- accumulated totals stay EXACT, see internal/aggregate).
CREATE TABLE IF NOT EXISTS dedup_state (
  fuente        TEXT NOT NULL,
  id            TEXT NOT NULL,     -- message.id (H1) o '__consolidated__'
  input_tokens      INTEGER NOT NULL DEFAULT 0,
  output_tokens     INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,   -- cache_read_input_tokens (H3)
  cache_creation_tokens INTEGER NOT NULL DEFAULT 0, -- cache_creation_input_tokens (H3)
  ord           INTEGER NOT NULL,  -- FIFO order within the source (front = MIN(ord))
  PRIMARY KEY (fuente, id)
);
-- the FIFO front per source (cap eviction: ORDER BY ord LIMIT n).
CREATE INDEX IF NOT EXISTS idx_dedup_state_ord ON dedup_state(fuente, ord);

-- DEFINITION DISCOVERY (v1.18 — spec «descubrimiento de definiciones» v0.1,
-- adopted with the owner's adjustments; Camino 1/paso 1). LOCAL-ONLY like
-- agent_locations: these tables hold cleartext local paths
-- (definition_occurrences.path) and user-written text (definitions.description)
-- that NEVER travel (samples, attrs, sync_outbox, default export — the
-- path_policy governs the export; these tables are outside it). The §9.2
-- canary sweeps them for SECRETS and SANCTIONS definition_occurrences.path as
-- a local-only exception (the path lives ONLY there, like agent_locations).
-- Logical identity = (kind, name) from the frontmatter (RN-09, spec 6.1); a
-- physical copy is an occurrence with its HMAC-SHA256 fingerprint (hash.key —
-- NOT comparable across machines, privacy/P7). The STATE (waiting / in use /
-- huérfana / variant / moved) is DERIVED at read time, NEVER stored (spec §2.1).

-- definitions: the logical identity of a definition (kind + declared name).
CREATE TABLE IF NOT EXISTS definitions (
  kind        TEXT NOT NULL,    -- agent | skill (v1.18 subset; instruction/mcp later phases)
  name        TEXT NOT NULL,    -- declared name (frontmatter); logical identity with kind (RN-09)
  description TEXT,             -- LOCAL-ONLY user-written text (may be sensitive; not exported by default, P2); NULL = none
  first_seen  INTEGER NOT NULL, -- epoch ms
  last_seen   INTEGER NOT NULL,
  PRIMARY KEY (kind, name)
);

-- definition_occurrences: ONE physical copy of a definition (a file/folder
-- found in a source). path + source_path are LOCAL-ONLY cleartext (canary-
-- sanctioned, like agent_locations.working_directory). The fingerprint enables
-- change/move detection (same fingerprint, new path = MOVED, spec 6.1).
CREATE TABLE IF NOT EXISTS definition_occurrences (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  kind         TEXT NOT NULL,
  name         TEXT NOT NULL,        -- logical identity (definitions)
  path         TEXT NOT NULL,        -- LOCAL-ONLY cleartext path (never travels; canary-sanctioned)
  harness      TEXT NOT NULL,        -- opencode | claude-code | "" (declared, harness-agnostic)
  scope        TEXT NOT NULL,        -- global | project | declared
  project      TEXT NOT NULL DEFAULT '', -- LOCAL-ONLY display label (the status sections group by it; canary-sanctioned like path)
  source_path  TEXT,                 -- LOCAL-ONLY: the source root it was found under
  fingerprint  TEXT NOT NULL,        -- HMAC-SHA256 (hash.key) over normalized content (files) / ordered tree (skill folders)
  size_bytes   INTEGER NOT NULL DEFAULT 0,
  mtime_ms     INTEGER NOT NULL DEFAULT 0,
  certainty    TEXT NOT NULL,        -- alta | media | candidato (spec §2)
  read_status  TEXT NOT NULL,        -- ok | unreadable | candidate | too_large (spec §5.2)
  first_seen   INTEGER NOT NULL,
  last_seen    INTEGER NOT NULL,
  absent_since INTEGER,              -- NULL = present; epoch ms when it vanished (retention marks it, spec §7)
  UNIQUE (kind, name, path)
);
CREATE INDEX IF NOT EXISTS idx_def_occ_name ON definition_occurrences(kind, name);
CREATE INDEX IF NOT EXISTS idx_def_occ_fp ON definition_occurrences(fingerprint);

-- definition_links: a session USED a definition (spec §6.3). origin: measured
-- (the session metadata names the agent/skill — opencode session_v2.agent) or
-- estimated (inferred, marked with its reason). Logical FK to agents (NO
-- REFERENCES: agents is pruned first, like agent_locations). LOCAL-ONLY.
CREATE TABLE IF NOT EXISTS definition_links (
  kind       TEXT NOT NULL,
  name       TEXT NOT NULL,
  agent_id   TEXT NOT NULL,   -- the session that used it (agents.agent_id, identity contract v1)
  harness    TEXT NOT NULL,
  origin     TEXT NOT NULL,   -- measured | estimated
  first_seen INTEGER NOT NULL,
  last_seen  INTEGER NOT NULL,
  PRIMARY KEY (kind, name, agent_id)
);
`

// Mode is the buffer opening mode (§5, D5).
type Mode int

const (
	// ModeWriter opens in WAL mode as the ONLY writer (daemon or one-shot
	// CLI with an OS-level lock, C2 — the lock is on daemon.lock, NEVER on
	// SQLite). One connection remains open.
	ModeWriter Mode = iota
	// ModeReadOnly opens mode=ro for the CLI (D5): WAL allows concurrent
	// readers without blocking the writer. busy_timeout 2000 ms.
	ModeReadOnly
)

// ErrReadOnly is returned when a write is attempted on a read-only
// connection.
var ErrReadOnly = errors.New("store: read-only connection (mode=ro, D5) — only the unique writer writes the buffer (C2)")

// Store is the local SQLite buffer <datadir>/buffer.db (§5). Step 4
// (TODO(M1.4)) adds the sample-writing logic; this provides the schema +
// idempotent initialization/migration + schema_version verification +
// transaction helpers.
type Store struct {
	path string
	mode Mode
	db   *sql.DB
}

// Open opens the buffer in the requested mode and leaves the schema verified
// (§5): for the writer, idempotent DDL initialization + schema_version; for
// the reader, schema_version verification with a clear error on mismatch.
func Open(path string, mode Mode) (*Store, error) {
	var u url.URL
	u.Scheme = "file"
	// Authoritative URI form on Windows: /C:/...
	u.Path = "/" + filepath.ToSlash(path)

	q := url.Values{}
	switch mode {
	case ModeWriter:
		// The writer locks at transaction start, not on the first write.
		q.Set("_txlock", "immediate")
		for _, p := range []string{
			"busy_timeout(" + fmt.Sprint(busyTimeoutMs) + ")", // §5: 2000 ms
			// WAL: concurrent CLI readers without blocking (D5).
			"journal_mode(WAL)",
			// WAL + NORMAL: reasonable durability without an fsync per commit.
			"synchronous(NORMAL)",
			"foreign_keys(ON)", // samples/rollup reference agents
			// §5: incremental_vacuum + auto_vacuum=incremental.
			"auto_vacuum(INCREMENTAL)",
		} {
			q.Add("_pragma", p)
		}
	case ModeReadOnly:
		q.Set("mode", "ro") // D5: the CLI consumes the buffer directly, read-only
		q.Add("_pragma", "busy_timeout("+fmt.Sprint(busyTimeoutMs)+")")
	default:
		return nil, fmt.Errorf("store: unknown opening mode %d", mode)
	}
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store: opening %s: %w", path, err)
	}
	s := &Store{path: path, mode: mode, db: db}
	if mode == ModeWriter {
		// ONLY writer (§5): one connection; C2 — the daemon lock is at the
		// OS level on daemon.lock, never a SQLite lock.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		// CLI readers: WAL permits concurrency; a few connections suffice.
		db.SetMaxOpenConns(2)
	}

	switch mode {
	case ModeWriter:
		if err := s.init(); err != nil {
			db.Close()
			return nil, err
		}
	case ModeReadOnly:
		// A file:...?mode=ro on a nonexistent database fails on first use;
		// ping + version verification produce the clear error in Open.
		if err := db.Ping(); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: buffer %s cannot be opened in read-only mode (does it exist? D2: a live database requires readable .db/-wal/-shm files): %w", path, err)
		}
		if err := s.verifyVersion(); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

// init runs the idempotent DDL (§5) and sets (or verifies) schema_version in
// meta. It returns a clear error if the buffer version does not match (§5).
func (s *Store) init() error {
	// Does the buffer already exist? (contract tables + meta). A new buffer
	// has none; an existing one is verified BEFORE anything is changed.
	var existingTables int
	if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('meta','agents','samples','samples_rollup','cursors','commands','sync_outbox','schema_observations')`).Scan(&existingTables); err != nil {
		return fmt.Errorf("store: inspecting sqlite_master: %w", err)
	}
	if existingTables == 0 {
		// New buffer: §5 DDL + schema_version, all before serving data.
		if _, err := s.db.Exec(ddl); err != nil {
			return fmt.Errorf("store: applying §5 DDL to %s: %w", s.path, err)
		}
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('schema_version', ?)`, SchemaVersion); err != nil {
			return fmt.Errorf("store: inserting schema_version: %w", err)
		}
		// The identity contract (Task 7/I6) also applies to FRESH buffers:
		// the key exists outside the migration (no migration writes it).
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('identity_version', '1')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
			return fmt.Errorf("store: inserting identity_version: %w", err)
		}
		if err := ensureInstanceID(s.db); err != nil {
			return err
		}
		return nil
	}
	// Existing buffer: the version is verified FIRST (clear error if it does
	// not match or is missing, §5); the idempotent DDL runs afterward
	// (ensuring tables/indexes missing from a light migration).
	var v string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: buffer %s has no schema_version row in meta — buffer from an unrecognized version (§5)", s.path)
		}
		return fmt.Errorf("store: buffer %s has tables but no readable schema_version (%v) — buffer from an unrecognized version (§5)", s.path, err)
	}
	switch v {
	case SchemaVersion:
		// Current version.
	case "1.2", "1.3", "1.4", "1.5", "1.6", "1.7", "1.8", "1.9":
		// MIGRATION (v1.6/v1.7/schema v1.5/v1.18): 1.2 → 1.3 adds the
		// agent_locations table (CREATE TABLE IF NOT EXISTS in the DDL
		// below). 1.3 → 1.4 (and 1.2 → 1.4 directly) re-keys the identity
		// contract (Task 7/I4): legacy rows
		// 'harness:<safe-source>:<native>' → 'harness:<native>', merging
		// duplicates WITHOUT losing samples. 1.4 → 1.5 (Task re-scoped 5)
		// only ADDS the dedup_sources/dedup_state tables (idempotent DDL,
		// below): no existing data is touched; legacy dedup-state DATA
		// arrives through the parser_state.json migration at daemon startup
		// (internal/aggregate, Load). 1.5 → 1.6 (v1.18, definition discovery)
		// only ADDS definitions/definition_occurrences/definition_links
		// (idempotent DDL, below): no existing data is touched. 1.6 → 1.7
		// only ADDS the LOCAL-ONLY column agent_locations.title and 1.7 →
		// 1.8 the LOCAL-ONLY agent_locations.subagent (ALTER TABLE below
		// when the table already exists): no existing data is touched or
		// rewritten in any of these steps.
	default:
		return fmt.Errorf("store: schema_version mismatch in %s: buffer %q, supported %q — use the scout version that created the buffer or migrate it (§5)", s.path, v, SchemaVersion)
	}
	// The 1.8 → 1.9 outbox migration must run BEFORE the new DDL: the DDL
	// creates indexes on columns (acked_at, outbox_id) the old table lacks.
	if v != SchemaVersion {
		if err := migrateOutboxV19(s.db); err != nil {
			return fmt.Errorf("store: outbox migration 1.8 → 1.9 on %s: %w", s.path, err)
		}
	}
	if _, err := s.db.Exec(ddl); err != nil {
		return fmt.Errorf("store: applying §5 DDL to %s: %w", s.path, err)
	}
	if v != SchemaVersion {
		// Migration applied: identity (I4, only pre-1.4 buffers) and recording
		// the new version.
		if v == "1.2" {
			// The idempotent DDL does NOT add columns to an existing table:
			// a 1.2 buffer may lack the columns that v1.5/v1.6 add to agents
			// (version/project_hash/parent_agent_id) — ALTER TABLE ADD COLUMN
			// is guaranteed (introspection O4/C1).
			if err := ensureAgentCols(s.db); err != nil {
				return fmt.Errorf("store: agents columns for the 1.2 buffer in %s: %w", s.path, err)
			}
		}
		// 1.6 → 1.7 / 1.7 → 1.8 (and older buffers whose agent_locations
		// already exists): the idempotent DDL does not add columns to an
		// existing table.
		if err := ensureLocationCols(s.db); err != nil {
			return fmt.Errorf("store: agent_locations columns for the buffer in %s: %w", s.path, err)
		}
		merged, err := migrateIdentity(s.db)
		if err != nil {
			return fmt.Errorf("store: identity migration 1.2/1.3 → 1.4 on %s: %w", s.path, err)
		}
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('identity_version', '1')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
			return fmt.Errorf("store: meta.identity_version: %w", err)
		}
		if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES ('identity_migrated', ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, fmt.Sprint(merged)); err != nil {
			return fmt.Errorf("store: meta.identity_migrated: %w", err)
		}
		if _, err := s.db.Exec(`UPDATE meta SET value = ? WHERE key = 'schema_version'`, SchemaVersion); err != nil {
			return fmt.Errorf("store: updating schema_version after migration: %w", err)
		}
	}
	if err := ensureInstanceID(s.db); err != nil {
		return err
	}
	return nil
}

// ensureAgentCols adds missing optional columns to agents (1.2 buffers:
// version/project_hash/parent_agent_id). ALTER TABLE ADD COLUMN in SQLite:
// columns are added at the end with NULL — compatible with the upsert.
func ensureAgentCols(db *sql.DB) error {
	hasColumn := map[string]bool{}
	crows, err := db.Query(`PRAGMA table_info(agents)`)
	if err != nil {
		return fmt.Errorf("store: PRAGMA table_info(agents): %w", err)
	}
	for crows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if crows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) == nil {
			hasColumn[name] = true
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
		if hasColumn[c.name] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE agents ADD COLUMN ` + c.name + ` ` + c.ddl); err != nil {
			return fmt.Errorf("store: ALTER TABLE agents ADD COLUMN %s: %w", c.name, err)
		}
	}
	return nil
}

// ensureLocationCols adds the optional LOCAL-ONLY columns introduced after a
// table already existed (1.6 → 1.7: agent_locations.title; 1.7 → 1.8:
// agent_locations.subagent). ALTER TABLE ADD COLUMN is guaranteed by SQLite
// introspection (O4/C1).
func ensureLocationCols(db *sql.DB) error {
	has := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(agent_locations)`)
	if err != nil {
		return fmt.Errorf("store: PRAGMA table_info(agent_locations): %w", err)
	}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) == nil {
			has[name] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(has) == 0 {
		return nil
	}
	for _, c := range []string{"title", "subagent"} {
		if has[c] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE agent_locations ADD COLUMN ` + c + ` TEXT`); err != nil {
			return fmt.Errorf("store: ALTER TABLE agent_locations ADD COLUMN %s: %w", c, err)
		}
	}
	return nil
}

// verifyVersion verifies schema_version for a reader (clear error if it does
// not match or is missing). It tolerates "1.2"/"1.3"/"1.4"/"1.5"/"1.6"/"1.7"
// buffers that have NOT been migrated (v1.6/v1.7/Task re-scoped 5/v1.18: the
// migration runs in the writer): agent_locations reads tolerate an absent
// table (LoadAgentLocations), the definition-discovery reads (v1.18)
// tolerate their absent tables, a 1.6 buffer lacks agent_locations.title and
// a 1.7 buffer lacks agent_locations.subagent (LoadAgentLocations tolerates
// the missing columns), and legacy ids are presented as-is until the writer
// re-keys them (I4). The dedup_* tables are WRITE tables (only the daemon
// touches them): a reader never queries them.
func (s *Store) verifyVersion() error {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: buffer %s has no schema_version in meta (§5)", s.path)
	case err != nil:
		return fmt.Errorf("store: reading schema_version from %s: %w", s.path, err)
	case v != SchemaVersion && v != "1.2" && v != "1.3" && v != "1.4" && v != "1.5" && v != "1.6" && v != "1.7" && v != "1.8" && v != "1.9":
		return fmt.Errorf("store: schema_version mismatch in %s: buffer %q, supported %q — use the scout version that created the buffer or migrate it (§5)", s.path, v, SchemaVersion)
	}
	return nil
}

// Path returns the buffer path.
func (s *Store) Path() string { return s.path }

// Mode returns the opening mode.
func (s *Store) Mode() Mode { return s.mode }

// DB exposes the underlying connection for diagnostic queries (doctor,
// §9.2 privacy canary) and step 4-5 read access.
// Writes happen ONLY through WithTx (unique writer, C2).
func (s *Store) DB() *sql.DB { return s.db }

// Close closes the connection.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// WithTx runs fn inside a transaction for the unique writer with an atomic
// commit; an error from fn rolls back and propagates. In read-only mode it
// returns ErrReadOnly.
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

// GetMeta reads a meta key (§5). It returns sql.ErrNoRows if the key is
// absent.
func (s *Store) GetMeta(key string) (string, error) {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v); err != nil {
		return "", err
	}
	return v, nil
}

// SetMeta writes (upserts) a meta key (§5): schema_version, host_id,
// hash_key_id, daemon_lock_file, daemon_pid, install_uid, last_reconcile.
// It requires the writer.
func (s *Store) SetMeta(key, value string) error {
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
		return err
	})
}
