package parse

// The sqlite_table_scan strategy (§3.1, v1.5 with C1–C5, G1–G2): session
// SQLite owned by another harness (opencode.db) in READ-ONLY mode, with:
//
//   (a/k) runtime PRAGMA table_info introspection + ordered candidate columns
//         → READING PLAN; missing critical → UNKNOWN schema_drift;
//         missing optional → empty field. The version criterion is REPLACED by
//         the HASH of the observed schema against fixtures (schema_unverified,
//         A1/§9.5) — never by the harness version (D7).
//   (b/G1) read rules as TESTS: URI mode=ro + busy_timeout; access to
//         -wal/-shm; immutable=1 PROHIBITED (explicit rejection); never copy
//         .db without its -wal; never checkpoint/VACUUM/journal_mode.
//   (p/G2) closed harness: -wal WITHOUT -shm → UNKNOWN source_unreadable +
//         deferred retry; PROHIBITED to create/recover the -shm; WAL data is
//         never reported as fresh. Chosen behavior (fail-closed): it is not
//         even attempted to open it; what modernc would do with a direct ro
//         open is documented [TO VERIFY] in the G2 test.
//   (l/R16) extraction INSIDE SQLite with json_extract IN the SQL itself; if
//         the driver does not support it → surgical fallback by default
//         (column projection + parsing in Go of ONLY the declared keys with
//         an allowlist). Content is never persisted.
//   (m/C3) hard deny: the LOAD RULE lives in manifest.Validate; here it is
//         re-verified (defense in depth) that there are no secret tables.
//   (n/C4) v2 tables only (opencode): frozen session/message/part tables are
//         PROHIBITED (duplicate ses_ ids → no duplication, O3/R14).
//   (o)    explicit projection ALWAYS (never SELECT *): there is 14 MB JSON in
//         kv and 14k+ text in part.data (O5).
//   (j/O7) epoch-ms timestamps → explicit conversion (msToTime).
//   E1/D5  states derived per session (OK/WARNING/CRITICAL agent_turn_failed/
//         UNKNOWN) with config thresholds (Thresholds).
//   R14    tokens/cost: aggregate source = session_v2 columns ONLY;
//         session_message is a time series only (never double-count).
//   D6/X2  parent_agent_id from parent_id (NULL = root).

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	_ "modernc.org/sqlite" // pure-Go driver (ADR-0001, D1); registered for side effects

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
)

// busyTimeoutMsSQLite: design default (§3.1 b): 2000 ms.
const busyTimeoutMsSQLite = 2000

// jsonModeXxx: JSON extraction modes (R16/C2).
const (
	JSONModeExtract  = "json_extract"      // json_extract IN the SQL (content never enters memory)
	JSONModeSurgical = "surgical_fallback" // plan B: projection + surgical parsing in Go of only the declared keys
)

// Thresholds are the thresholds of the state contract (§1.5/§7) that the
// strategy uses to derive E1. Design defaults; the real wiring comes from
// config.toml (stale_after, active_threshold) with steps 4-5 (§12).
type Thresholds struct {
	// ActiveAfter: recent source activity (§2.1: default 90 s).
	ActiveAfter time.Duration
	// StaleAfter: window in which a turn counts as "recent"
	// (WARNING for running parts without progress; CRITICAL for
	// idle_outcome=failed in a recent turn, E1; §1.5 C1).
	StaleAfter time.Duration
}

// DefaultThresholds: design defaults (§2.1, §7).
func DefaultThresholds() Thresholds {
	return Thresholds{ActiveAfter: 90 * time.Second, StaleAfter: 15 * time.Minute}
}

// SQLiteJSONKey is a declared surgical key (C2): field name →
// source column (default "data") + JSON path (e.g. "$.tokens.input").
type SQLiteJSONKey struct {
	Column string
	Path   string
}

// SQLiteTableSpec is a table declaration from the manifest (§3.3 v1.5).
type SQLiteTableSpec struct {
	Columns     map[string][]string      `yaml:"columns"`             // C1: data → ORDERED list of candidate columns
	Optional    []string                 `yaml:"optional,omitempty"`  // C1: anything NOT listed here is CRITICAL (missing → schema_drift)
	JSONExtract map[string]SQLiteJSONKey `yaml:"-"`                   // C2: surgical keys (shorthand "$.p" = data column)
	JSONKeys    []string                 `yaml:"json_keys,omitempty"` // C2/C3: key allowlist (if only the list is declared)
}

// SQLiteScanParams are the manifest params (§3.3).
type SQLiteScanParams struct {
	DB                  string                     `yaml:"db"`
	ReadOnlyURI         string                     `yaml:"read_only_uri,omitempty"`
	Introspect          bool                       `yaml:"introspect,omitempty"`
	ColumnsAsCandidates bool                       `yaml:"columns_as_candidates,omitempty"`
	JSONExtract         bool                       `yaml:"json_extract,omitempty"`
	JSONExtractFallback string                     `yaml:"json_extract_fallback,omitempty"`
	TokensSource        string                     `yaml:"tokens_source,omitempty"`
	Tables              map[string]SQLiteTableSpec `yaml:"tables"`
}

// ScanOptions parameterizes an individual Scan.
type ScanOptions struct {
	// ForceJSONExtract forces the extraction mode (R16: plan A / plan B
	// equivalence tests). nil = autodetection with a probe.
	ForceJSONExtract *bool
	// KnownSchemaHashes: hashes of known fixtures (schema_observations,
	// A1/§9.5). v1.17: CERTIFICATION information only (SchemaKnown + doctor) —
	// an unknown hash does NOT gate the state (the mechanical verification:
	// critical columns present + clean read, does).
	KnownSchemaHashes map[string]struct{}
}

// SQLiteSession is the v2 session row with its metrics (allowlist) and its
// derived E1 state.
type SQLiteSession struct {
	SessionID        string
	ParentSessionID  string // raw parent_id (D6); empty = root
	ProjectID        string
	Directory        string // FORWARD slashes even on Windows (O1) — do not normalize
	Version          string
	Agent            string
	ModelID          string // from session_v2.model JSON (real-world finding O5)
	ModelProvider    string
	ModelVariant     string  // [TO VERIFY] presence of variant across builds
	Cost             float64 // D4: 0.0 is VALID DATA
	TokensInput      int64
	TokensOutput     int64
	TokensReasoning  int64
	TokensCacheRead  int64
	TokensCacheWrite int64
	TimeCreated      int64 // epoch ms (O7)
	TimeUpdated      int64
	TimeBusy         int64
	TimeIdle         int64
	IdleOutcome      string
	PartsRunning     int
	ToolCalls        int
	SeqLast          int64
	Par              model.EstadoConMotivo // inseparable state+reason (§1.5)
	Confidence       model.Confidence
}

// SQLiteAgentRecord is what step 4 will persist in agents (§5): the
// root→subagent relationship travels in ParentAgentID (D6/X2; empty = NULL = root).
type SQLiteAgentRecord struct {
	AgentID       string
	Harness       string
	Version       string
	ProjectHash   string // local HMAC (§6.2): NEVER project_id in cleartext
	ParentAgentID string // empty = NULL = root session (X2)
	FirstSeen     int64  // epoch ms
	LastSeen      int64
}

// SQLiteSidecars records the observation of the live DB's sidecars (O7/D2).
type SQLiteSidecars struct {
	DB  bool
	WAL bool
	SHM bool
}

// SQLiteScanResult is the result of a Scan of the strategy.
type SQLiteScanResult struct {
	Root        string
	DBPath      string // ABSOLUTE: ONLY in-memory pipeline diagnostics; NEVER persisted in cleartext (C4)
	Filename    string // relative name of the .db within the root (source-safe, C4)
	Sidecars    SQLiteSidecars
	SchemaHash  string
	SchemaKnown bool // the hash matches a known fixture (opts.KnownSchemaHashes)
	// MissingCritical: missing critical "table" or "table.column" (C1).
	MissingCritical []string
	// SchemaIssue: "" | model.ReasonSchemaDrift (v1.17: ONLY real breakage —
	// missing critical; an unknown hash does NOT set it, it sets SchemaKnown=false).
	SchemaIssue      model.StatusReason
	SourceUnreadable bool
	UnreadableDetail string
	DeferredRetry    bool // deferred retry during reconciliation (G2/R10)
	JSONMode         string
	Sessions         []SQLiteSession
	Samples          []model.Sample
	Agents           []SQLiteAgentRecord
	Cursors          map[string]int64 // maximum rowid per table read (cursor per source, §5)
}

// SQLiteScan is the strategy parameterized by a validated manifest.
type SQLiteScan struct {
	manifest manifest.Manifest
	params   SQLiteScanParams
	th       Thresholds
}

var jsonKeyNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// NewSQLiteScan constructs the strategy from a validated manifest (§3.1).
// The manifest has already passed the load rule (hard deny C3, C4); here it is
// re-verified (defense in depth) and the params are decoded.
func NewSQLiteScan(m manifest.Manifest, th Thresholds) (*SQLiteScan, error) {
	if m.Strategy != StrategySQLiteTableScan {
		return nil, fmt.Errorf("parse: manifest %s with strategy %q is not sqlite_table_scan", m.Harness, m.Strategy)
	}
	// Hard deny (C3/m) and frozen tables (C4): in-depth re-verification.
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("parse: invalid manifest %s: %w", m.Harness, err)
	}
	if m.States != "" && m.States != manifest.StatesOpenCodeE1 {
		return nil, fmt.Errorf("parse: unsupported states %q (v1.5 E1)", m.States)
	}

	// params: YAML round-trip for strict decoding.
	pb, err := yaml.Marshal(m.Params)
	if err != nil {
		return nil, fmt.Errorf("parse: params not serializable: %w", err)
	}
	var raw struct {
		DB                  string               `yaml:"db"`
		ReadOnlyURI         string               `yaml:"read_only_uri"`
		Introspect          bool                 `yaml:"introspect"`
		ColumnsAsCandidates bool                 `yaml:"columns_as_candidates"`
		JSONExtract         bool                 `yaml:"json_extract"`
		JSONExtractFallback string               `yaml:"json_extract_fallback"`
		TokensSource        string               `yaml:"tokens_source"`
		Tables              map[string]yaml.Node `yaml:"tables"`
	}
	dec := yaml.NewDecoder(strings.NewReader(string(pb)))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse: invalid sqlite_table_scan params: %w", err)
	}
	if strings.TrimSpace(raw.DB) == "" {
		return nil, fmt.Errorf("parse: params.db required (§3.3)")
	}
	if raw.Tables == nil || len(raw.Tables) == 0 {
		return nil, fmt.Errorf("parse: params.tables required (§3.3)")
	}
	// G1: the declared URI requires mode=ro and immutable=1 is PROHIBITED
	// (explicit rejection if present, §3.1 b/d).
	if raw.ReadOnlyURI != "" {
		if !strings.Contains(raw.ReadOnlyURI, "mode=ro") {
			return nil, fmt.Errorf("parse: read_only_uri %q without mode=ro (G1: read-only, §3.1)", raw.ReadOnlyURI)
		}
		if strings.Contains(strings.ToLower(raw.ReadOnlyURI), "immutable") {
			return nil, fmt.Errorf("parse: read_only_uri %q with immutable=1 — PROHIBITED on live DBs (G1/D2)", raw.ReadOnlyURI)
		}
	}
	if raw.TokensSource != "" && raw.TokensSource != "session_v2_columns" {
		return nil, fmt.Errorf("parse: unknown tokens_source %q (R14: session_v2_columns)", raw.TokensSource)
	}
	if raw.JSONExtractFallback != "" && raw.JSONExtractFallback != "surgical" {
		return nil, fmt.Errorf("parse: unknown json_extract_fallback %q (C2: surgical)", raw.JSONExtractFallback)
	}
	if _, ok := raw.Tables["session_v2"]; !ok && m.Harness == "opencode" {
		return nil, fmt.Errorf("parse: opencode requires the session_v2 table (R14: aggregate source)")
	}

	tables := make(map[string]SQLiteTableSpec, len(raw.Tables))
	for name, node := range raw.Tables {
		spec, err := decodeTableSpec(name, node)
		if err != nil {
			return nil, err
		}
		if len(spec.Columns) == 0 {
			return nil, fmt.Errorf("parse: table %s without columns (C1)", name)
		}
		tables[name] = spec
	}
	if th == (Thresholds{}) {
		th = DefaultThresholds()
	}
	return &SQLiteScan{manifest: m, params: SQLiteScanParams{
		DB: raw.DB, ReadOnlyURI: raw.ReadOnlyURI, Introspect: raw.Introspect,
		ColumnsAsCandidates: raw.ColumnsAsCandidates, JSONExtract: raw.JSONExtract,
		JSONExtractFallback: raw.JSONExtractFallback, TokensSource: raw.TokensSource,
		Tables: tables,
	}, th: th}, nil
}

// decodeTableSpec decodes a table spec while tolerating the manifest's
// json_extract shorthand: string "$.p" → {column: "data", path: "$.p"};
// map {column, path}.
func decodeTableSpec(name string, node yaml.Node) (SQLiteTableSpec, error) {
	var raw struct {
		Columns     map[string][]string  `yaml:"columns"`
		Optional    []string             `yaml:"optional"`
		JSONExtract map[string]yaml.Node `yaml:"json_extract"`
		JSONKeys    []string             `yaml:"json_keys"`
	}
	if err := node.Decode(&raw); err != nil {
		return SQLiteTableSpec{}, fmt.Errorf("parse: table %s: %w", name, err)
	}
	spec := SQLiteTableSpec{Columns: raw.Columns, Optional: raw.Optional}
	if len(raw.JSONKeys) > 0 && len(raw.JSONExtract) == 0 {
		// C3: json_keys as a key allowlist → surgical parsing with identity
		// paths ("$.key") over data.
		spec.JSONExtract = make(map[string]SQLiteJSONKey, len(raw.JSONKeys))
		for _, k := range raw.JSONKeys {
			spec.JSONExtract[k] = SQLiteJSONKey{Column: "data", Path: "$." + k}
		}
	}
	if len(raw.JSONExtract) > 0 {
		spec.JSONExtract = make(map[string]SQLiteJSONKey, len(raw.JSONExtract))
	}
	for field, n := range raw.JSONExtract {
		if !jsonKeyNameRe.MatchString(field) {
			return SQLiteTableSpec{}, fmt.Errorf("parse: table %s: json_extract key %q is not a safe alias", name, field)
		}
		var key SQLiteJSONKey
		if n.Kind == yaml.ScalarNode {
			key = SQLiteJSONKey{Column: "data", Path: n.Value}
		} else {
			var m map[string]string
			if err := n.Decode(&m); err != nil {
				return SQLiteTableSpec{}, fmt.Errorf("parse: table %s: json_extract %q: %w", name, field, err)
			}
			key = SQLiteJSONKey{Column: m["column"], Path: m["path"]}
		}
		if key.Column == "" {
			key.Column = "data"
		}
		if !strings.HasPrefix(key.Path, "$") {
			return SQLiteTableSpec{}, fmt.Errorf("parse: table %s: json_extract %q: path %q does not start with $", name, field, key.Path)
		}
		spec.JSONExtract[field] = key
	}
	return spec, nil
}

// Scan runs an extraction cycle over the given root (the root directory that
// contains the .db, §3.3). red is MANDATORY (§6.2: nothing enters the buffer
// without passing through redact). now fixes the "now" for state derivation
// (fixtures use a frozen now for determinism).
//
// Errors DO NOT abort the contract: except for internal errors (params/red),
// an unreadable source produces a result with UNKNOWN source_unreadable and a
// deferred retry (§1.5, R10) — the honesty of UNKNOWN (ADR-0008).
func (s *SQLiteScan) Scan(ctx context.Context, root string, now time.Time, red *redact.Redactor, opts ScanOptions) (*SQLiteScanResult, error) {
	if red == nil {
		return nil, fmt.Errorf("parse: redactor mandatory (§6.2: everything goes through redact)")
	}
	dbPath := filepath.Join(root, s.params.DB)
	res := &SQLiteScanResult{
		Root:     root,
		DBPath:   dbPath,
		Filename: filepath.ToSlash(s.params.DB),
		Cursors:  map[string]int64{},
	}

	// Sidecar observation (O7/D2): the live DB in WAL mode exists as a trio.
	walExists := fileExists(dbPath + "-wal")
	shmExists := fileExists(dbPath + "-shm")
	res.Sidecars = SQLiteSidecars{DB: fileExists(dbPath), WAL: walExists, SHM: shmExists}

	if !res.Sidecars.DB {
		res.SourceUnreadable = true
		res.DeferredRetry = true
		res.UnreadableDetail = fmt.Sprintf("missing db: %s", s.params.DB)
		return res, nil
	}
	// G2 (closed harness): -wal present WITHOUT -shm → UNKNOWN source_unreadable
	// + deferred retry; PROHIBITED to create/recover the -shm (that would write
	// to the harness tree), and WAL data is never reported as fresh. Chosen
	// behavior (fail-closed): the file is not even opened. [TO VERIFY] RESOLVED
	// EMPIRICALLY (test TestG2HarnessCerrado, probe in a temporary copy):
	// modernc.org/sqlite with mode=ro directly over -wal without -shm OPENS the
	// DB, CREATES the -shm (wal-index recovery), and READS the 58 WAL rows —
	// in other words, it would write to the harness tree and report a source
	// whose process is dead as readable. Therefore the strategy does NOT
	// delegate to the driver: the sidecar pre-check is the barrier (note:
	// upstream C-SQLite returns SQLITE_READONLY_RECOVERY; the difference is
	// driver-specific and is re-verified by CI).
	if walExists && !shmExists {
		res.SourceUnreadable = true
		res.DeferredRetry = true
		res.UnreadableDetail = "-wal present without -shm (harness closed, G2): a readonly reader cannot open the WAL without a wal-index and the -shm is NOT recovered (writing in the harness tree is PROHIBITED)"
		return res, nil
	}

	db, _, err := openReadOnlySQLite(dbPath)
	if err != nil {
		res.SourceUnreadable = true
		res.DeferredRetry = true
		res.UnreadableDetail = err.Error()
		return res, nil
	}
	defer db.Close()

	// R16/C2: JSON1 probe in the driver. VERIFIED on the host (the probe
	// returns 1: the modernc amalgamation is compiled with JSON1); the
	// surgical plan B remains as a fallback, and the CI test re-verifies it
	// per platform. Without JSON1 → plan B by default (the design does NOT
	// depend on the check without verifying it).
	useJSON1 := false
	if s.params.JSONExtract {
		useJSON1 = probeJSON1(db)
	}
	if opts.ForceJSONExtract != nil {
		useJSON1 = *opts.ForceJSONExtract && s.params.JSONExtract
	}
	if useJSON1 {
		res.JSONMode = JSONModeExtract
	} else if s.jsonKeysTotal() > 0 {
		res.JSONMode = JSONModeSurgical
	}

	// (a/k) Introspection + reading plan.
	plan, err := s.buildPlan(db)
	if err != nil {
		res.SourceUnreadable = true
		res.UnreadableDetail = err.Error()
		return res, nil
	}
	res.MissingCritical = plan.MissingCritical
	res.SchemaHash = plan.SchemaHash
	_, res.SchemaKnown = opts.KnownSchemaHashes[res.SchemaHash]
	// GATE OF THE STATE (v1.17, owner decision): the mechanical verification
	// decides — missing critical column/table = known breakage = UNKNOWN
	// schema_drift. An UNKNOWN hash NO LONGER gates the state (old A1 rule):
	// the shape can grow with harmless columns (opencode adds them inline,
	// O4) without breaking anything the parser needs; certification of the
	// shape is AUDIT information (SchemaKnown + schema_observations + doctor),
	// not a state gate. The state is derived from the data that IS readable
	// and mechanically verified (§1.5 principle 6, v1.17).
	if len(plan.MissingCritical) > 0 {
		res.SchemaIssue = model.ReasonSchemaDrift // C1: missing critical = known breakage
	}

	// (n/C4) double check: never opencode frozen tables.
	for name := range s.params.Tables {
		for _, frozen := range manifest.FrozenTables() {
			if s.manifest.Harness == "opencode" && name == frozen {
				return nil, fmt.Errorf("parse: frozen table %q reached the reader (C4)", name)
			}
		}
	}

	// Reads (explicit projection (o), rowid cursor, R14).
	sessions, err := s.readSessions(ctx, db, plan, useJSON1)
	if err != nil {
		res.SourceUnreadable = true
		res.UnreadableDetail = err.Error()
		return res, nil
	}
	series, cursors, err := s.readSeries(ctx, db, plan, useJSON1)
	if err != nil {
		res.SourceUnreadable = true
		res.UnreadableDetail = err.Error()
		return res, nil
	}
	res.Cursors = cursors

	// Derived E1 state + samples + agent records (D6/X2).
	nowMs := now.UnixMilli()
	confidence := model.Confidence(s.manifest.Confidence)
	if confidence == "" {
		confidence = model.ConfidenceEstimated
	}
	// v1 identity (§5, Assignment 7/I1): agent_id = harness + ':' + native id.
	// The source-safe identifier (relative name of the .db, C4) is no longer
	// part of the identity: the SAME native session must produce the SAME
	// agent_id on any OS/version — the agents PK prevents the second row (I2)
	// and the upsert merges. The source remains as DATA (cursors key).
	agentIDOf := func(sessID string) string {
		return s.manifest.Harness + ":" + sessID
	}
	parentAgent := map[string]string{} // session_id → agent_id (for D6)
	for i := range sessions {
		parentAgent[sessions[i].SessionID] = agentIDOf(sessions[i].SessionID)
	}
	for i := range sessions {
		sess := &sessions[i]
		applySeries(sess, series)
		sess.Confidence = confidence
		if res.SchemaIssue != "" {
			// §1.5: UNKNOWN is honesty — the derived state is NOT invented
			// when the READ is broken (missing critical column / unreadable
			// source); readable metrics still travel (§1.1 principle 6).
			// v1.17: an uncertified shape (unknown hash, healthy read) does
			// NOT land here — the state IS derived (the data is real).
			// The reason is the issue's typed StatusReason (construction
			// without a reason is impossible).
			sess.Par = model.UnknownMotivado(res.SchemaIssue)
		} else {
			sess.Par = deriveEstadoE1(sess, nowMs, s.th)
		}

		fields := s.sessionFields(*sess, res, plan)
		redacted := red.Redact(fields)
		sample, agent, err := s.assemble(*sess, res, now, redacted, agentIDOf)
		if err != nil {
			return nil, err
		}
		res.Sessions = append(res.Sessions, *sess)
		res.Samples = append(res.Samples, sample)
		res.Agents = append(res.Agents, agent)
	}
	// D6/X2: resolve parent_agent_id against the agents read (NULL = root;
	// dangling parent → NULL: the relationship is declared only with a
	// verified parent).
	for i := range res.Agents {
		sess := res.Sessions[i]
		if sess.ParentSessionID == "" {
			res.Agents[i].ParentAgentID = "" // NULL = root (X2)
			continue
		}
		if pid, ok := parentAgent[sess.ParentSessionID]; ok {
			res.Agents[i].ParentAgentID = pid
		}
	}
	return res, nil
}

// sessionFields produces the session's field map (before redaction): ONLY
// fields from the manifest allowlist (§6.2 layer 1) — content is never
// present here (the manifest's surgical JSON keys never include content).
// Missing OPTIONAL columns (C1) produce an EMPTY field (absent from the
// map), never a false 0: "missing optional → empty field".
func (s *SQLiteScan) sessionFields(sess SQLiteSession, res *SQLiteScanResult, plan *readingPlan) map[string]any {
	hasCol := func(dataName string) bool {
		_, ok := plan.chosen["session_v2"][dataName]
		return ok
	}
	f := map[string]any{
		"id":              sess.SessionID,
		"version":         sess.Version,
		"agent":           sess.Agent,
		"model":           sess.ModelID, // model name (allowlist §6.2)
		"model_id":        sess.ModelID,
		"model_provider":  sess.ModelProvider,
		"model_variant":   sess.ModelVariant, // [TO VERIFY] presence across builds
		"cost_usd":        sess.Cost,         // D4: 0.0 = valid data
		"tokens_input":    sess.TokensInput,
		"tokens_output":   sess.TokensOutput,
		"time_created":    sess.TimeCreated, // epoch ms (O7)
		"time_updated":    sess.TimeUpdated,
		"time_busy":       sess.TimeBusy,
		"time_idle":       sess.TimeIdle,
		"idle_outcome":    sess.IdleOutcome,
		"parent_agent_id": "", // D6/X2: root → NULL
		"parts_running":   sess.PartsRunning,
		"tool_calls":      sess.ToolCalls,
		"seq_last":        sess.SeqLast,
		"schema_hash":     res.SchemaHash,
		"tokens_source":   s.params.TokensSource, // R14
	}
	// Optional fields (C1): only if the column exists in the reading plan.
	if hasCol("tokens_reasoning") {
		f["tokens_reasoning"] = sess.TokensReasoning
	}
	if hasCol("tokens_cache_read") {
		f["tokens_cache_read"] = sess.TokensCacheRead
	}
	if hasCol("tokens_cache_write") {
		f["tokens_cache_write"] = sess.TokensCacheWrite
	}
	// hash (§6.2): directory/project_id pass through redact → *_hash (local
	// HMAC; never in cleartext). directory uses FORWARD slashes (O1) — do not
	// normalize.
	f["directory"] = sess.Directory
	f["project_id"] = sess.ProjectID
	if sess.ParentSessionID != "" {
		// D6/X2: parent_agent_id = native id of the parent (allowed by §6.2:
		// native session ids); resolution to the parent's agent_id occurs
		// after the scan (AgentRecord.ParentAgentID; NULL = root).
		f["parent_agent_id"] = sess.ParentSessionID
	}
	return f
}

// assemble constructs the sample (§1.5/§5) and agent record (§5) from the
// ALREADY redacted output (everything passes through redact, §6.2).
func (s *SQLiteScan) assemble(sess SQLiteSession, res *SQLiteScanResult, now time.Time, redacted map[string]any, agentIDOf func(string) string) (model.Sample, SQLiteAgentRecord, error) {
	agentID := agentIDOf(sess.SessionID)
	sample := model.Sample{
		AgentID:    agentID,
		Ts:         now.UnixMilli(),
		Confidence: sess.Confidence,
		Attrs:      map[string]any{},
	}
	sample.Aplicar(sess.Par) // state+reason of the typed pair (§1.5)
	if v, ok := redacted["model"].(string); ok {
		sample.Model = v
	}
	tin, _ := numOf(redacted, "tokens_input")
	tout, _ := numOf(redacted, "tokens_output")
	total := tin + tout // R14: sample tokens = session_v2 aggregates (in+out)
	if tin != 0 || tout != 0 {
		sample.Tokens = &total
	}
	// attrs = redacted MINUS what lives in dedicated columns (§5): model
	// (samples.model) and hashes (agents.project_hash / local correlation).
	// The token breakdown DOES remain in attrs (§5: breakdown in attrs).
	for k, v := range redacted {
		switch k {
		case "model", "directory_hash", "project_id_hash":
			continue
		}
		sample.Attrs[k] = v
	}
	if err := sample.Validate(); err != nil {
		return model.Sample{}, SQLiteAgentRecord{}, fmt.Errorf("parse: sample from %s violates the contract: %w", agentID, err)
	}
	agent := SQLiteAgentRecord{
		AgentID:     agentID,
		Harness:     s.manifest.Harness,
		Version:     sess.Version,
		ProjectHash: strOf(redacted, "project_id_hash"), // §6.2: never project_id in cleartext
		FirstSeen:   sess.TimeCreated,
		LastSeen:    sess.TimeUpdated,
	}
	return sample, agent, nil
}

// --- E1 state derivation (v1.5, D5/C5, §2.2) ---

// deriveEstadoE1 derives the state of an opencode session from its own
// measured data (confidence: measured, D4). The thresholds come from
// Thresholds (config: stale_after / active_threshold, §7):
//
//	OK       running parts with recent progress, recent activity, or a
//	         turn that ended with succeeded (or a historical session at rest).
//	WARNING  running parts without progress (time_updated) for more than
//	         stale_after.
//	CRITICAL idle_outcome=failed in a recent turn — its OWN reason
//	         agent_turn_failed (failure of the AGENT, not the observer; the
//	         basis is measured in the harness DB and does NOT depend on the
//	         R12 process↔session link).
//	UNKNOWN  decided by schema issues BEFORE calling here (§1.5).
//
// EVALUATION ORDER (review note): PartsRunning is evaluated BEFORE
// idle_outcome=failed → a recent failed turn with stuck parts reports
// WARNING (running_sin_avance) and masks the CRITICAL agent_turn_failed.
// Trade-off accepted deliberately: while there are running parts, the session
// is "still in progress", and the earlier failure is not elevated above that
// signal. The reordering (CRITICAL first) is decided in step 4 ONLY if the
// fixtures justify it; today the behavior is documented, not changed.
// The return value is model.EstadoConMotivo: a non-OK state WITHOUT a reason
// is impossible to construct (§1.5).
func deriveEstadoE1(sess *SQLiteSession, nowMs int64, th Thresholds) model.EstadoConMotivo {
	fresh := func(ts int64) bool { return ts > 0 && nowMs-ts <= th.StaleAfter.Milliseconds() }
	switch {
	case sess.PartsRunning > 0:
		if fresh(sess.TimeUpdated) {
			return model.OKMotivado("turno_en_curso")
		}
		// Running parts without WAL/session progress beyond the threshold.
		return model.WarningMotivado("running_sin_avance")
	case sess.IdleOutcome == "failed" && (fresh(sess.TimeIdle) || fresh(sess.TimeUpdated)):
		return model.CriticalMotivado("agent_turn_failed") // own E1 reason (D5)
	case fresh(sess.TimeUpdated) && sess.IdleOutcome == "":
		return model.OKMotivado("actividad_reciente")
	case sess.IdleOutcome == "succeeded":
		return model.OKMotivado("turno_succeeded")
	default:
		// Historical session with nothing in progress: legitimate rest (§1.5 OK).
		return model.OKMotivado("historica")
	}
}

// --- Read-only access (G1) ---

// openReadOnlySQLite opens the foreign DB EXCLUSIVELY in ro mode with
// busy_timeout (§3.1 a-b). The URI that is used is ALWAYS constructed by this
// function; the one declared in the manifest is documentary and was validated
// in New (mode=ro present, immutable absent).
func openReadOnlySQLite(dbPath string) (*sql.DB, string, error) {
	// ALWAYS make it absolute: the authoritative URI form is /C:/... and a
	// relative path prefixed with "/" would resolve incorrectly (CANTOPEN 14).
	abs, aerr := filepath.Abs(dbPath)
	if aerr != nil {
		return nil, "", fmt.Errorf("parse: DB path cannot be made absolute %q: %w", dbPath, aerr)
	}
	u := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(abs)} // authoritative form on Windows (store §5)
	q := url.Values{}
	q.Set("mode", "ro") // (a) READ ONLY — never rw
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMsSQLite))
	u.RawQuery = q.Encode()
	uri := u.String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, uri, fmt.Errorf("parse: sql.Open %s: %w", uri, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, uri, fmt.Errorf("parse: DB %s not readable in mode=ro (live DB without accessible -wal/-shm?, D2/R10): %w", filepath.Base(dbPath), err)
	}
	return db, uri, nil
}

// assertReadOnlySQL is the G1 guard (§3.1 c): EVERY statement executed by the
// strategy passes through here. Only SELECT and PRAGMA table_info; never
// pragmas that write, checkpoints, or VACUUM/journal_mode (prohibition (c)).
// Write keywords are checked by PREFIX (manifest identifiers may contain
// "update"/"create" as part of a name: e.g. the time_updated column), and
// SELECTs are additionally checked for risky clauses
// (RETURNING / INTO / multi-statement).
func assertReadOnlySQL(q string) error {
	if strings.TrimSpace(q) == "" {
		return fmt.Errorf("parse: empty statement (G1 §3.1 c)")
	}
	s := strings.ToLower(strings.TrimSpace(q))
	if strings.Contains(s, ";") {
		return fmt.Errorf("parse: prohibited multi-statement (G1 §3.1 c)")
	}
	switch {
	case strings.HasPrefix(s, "pragma table_info("):
		return nil // introspection (a/k): the only permitted PRAGMA form
	case strings.HasPrefix(s, "select"):
		for _, frag := range []string{
			"wal_checkpoint", "vacuum", "journal_mode", "returning", " into ",
		} {
			if strings.Contains(s, frag) {
				return fmt.Errorf("parse: prohibited statement (G1 §3.1 c: never writes/checkpoints) — contains %q", frag)
			}
		}
		return nil
	}
	return fmt.Errorf("parse: statement outside the readonly vocabulary (only SELECT / PRAGMA table_info): %q", truncForError(q))
}

func truncForError(q string) string {
	if len(q) > 60 {
		return q[:60] + "…"
	}
	return q
}

// probeJSON1 (R16/C2): does the driver expose SQLite's JSON functions?
// modernc.org/sqlite compiles the amalgamation with JSON1 — VERIFIED on the
// host (the probe returns 1; the R16 test re-verifies it per platform); the
// surgical plan B remains the default fallback until confirmed on the 3 CI
// platforms.
func probeJSON1(db *sql.DB) bool {
	var v sql.NullString
	err := db.QueryRow(`SELECT json_extract('{}','$.a')`).Scan(&v)
	return err == nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// CopySQLiteSnapshot copies a foreign SQLite DB TOGETHER with its sidecars
// (G1, O7): if -wal exists, it is ALWAYS copied with the .db — never a
// .db-only snapshot (that loses ALL the WAL: 17 MB of recent data on the
// real host, O7). The -shm is copied only if it exists (its absence is the
// destination's G2 case, not the snapshot's). This is the utility for
// fixture/doctor capture; the live parser NEVER copies: it reads the DB in
// situ in mode=ro.
//
// RISK (review note): the copy is NOT atomic — the THREE files are copied
// sequentially, so a live harness writer BETWEEN copies can desynchronize
// .db/-wal (a different commit boundary in each file). Therefore it is used
// only for fixture/doctor capture (a controlled moment), never in the live
// parser path; the resulting snapshot is validated by shape/cardinality, not
// by byte-for-byte equivalence.
func CopySQLiteSnapshot(srcDir, dstDir, dbName string) error {
	src := filepath.Join(srcDir, dbName)
	if !fileExists(src) {
		return fmt.Errorf("parse: snapshot: %s does not exist", src)
	}
	if !fileExists(src + "-wal") {
		// DB already checkpointed: the .db is complete; direct copy.
		return copyFile(filepath.Join(dstDir, dbName), src)
	}
	// Live DB in WAL mode: the THREE files travel together (G1: never .db without -wal).
	for _, suf := range []string{"", "-wal", "-shm"} {
		path := src + suf
		if suf == "-shm" && !fileExists(path) {
			continue // source's G2: -shm absent; the snapshot inherits that state
		}
		if !fileExists(path) {
			return fmt.Errorf("parse: snapshot: missing %s%s (live DB requires .db/-wal/-shm, D2)", dbName, suf)
		}
		if err := copyFile(filepath.Join(dstDir, dbName+suf), path); err != nil {
			return fmt.Errorf("parse: snapshot %s%s: %w", dbName, suf, err)
		}
	}
	return nil
}

func copyFile(dst, src string) error {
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

// msToTime converts an epoch-ms timestamp (O7: all time_* columns in
// opencode are epoch-ms) to time.Time. ts <= 0 → zero (not populated).
func msToTime(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ts)
}

// --- Reading plan (a/k, C1/D7) ---

type readingPlan struct {
	// observed: table → column → declared type (PRAGMA table_info).
	observed map[string]map[string]string
	// chosen: table → data → resolved column (first existing candidate).
	chosen map[string]map[string]string
	// missingCritical: "table" or "table.column" (C1).
	MissingCritical []string
	// SchemaHash: SHA-256 of the observed shape of the DECLARED tables
	// (name + sorted columns:type) — the criterion that REPLACES
	// `versions` (C1/A1; never by the harness version).
	SchemaHash string
}

func (s *SQLiteScan) buildPlan(db *sql.DB) (*readingPlan, error) {
	plan := &readingPlan{observed: map[string]map[string]string{}, chosen: map[string]map[string]string{}}
	var hashInput strings.Builder
	tableNames := make([]string, 0, len(s.params.Tables))
	for name := range s.params.Tables {
		tableNames = append(tableNames, name)
	}
	sort.Strings(tableNames)
	for _, table := range tableNames {
		if err := assertReadOnlySQL(`PRAGMA table_info(` + table + `)`); err != nil {
			return nil, err
		}
		rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
		if err != nil {
			return nil, fmt.Errorf("parse: PRAGMA table_info(%s): %w", table, err)
		}
		cols := map[string]string{}
		for rows.Next() {
			var cid int
			var name, ctype string
			var notnull int
			var dflt sql.NullString
			var pk int
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				rows.Close()
				return nil, fmt.Errorf("parse: PRAGMA table_info(%s): %w", table, err)
			}
			cols[name] = strings.ToUpper(ctype)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("parse: PRAGMA table_info(%s): %w", table, err)
		}
		plan.observed[table] = cols

		// Hash of the observed schema (A1): columns sorted with their type.
		colNames := make([]string, 0, len(cols))
		for c := range cols {
			colNames = append(colNames, c)
		}
		sort.Strings(colNames)
		hashInput.WriteString(table)
		hashInput.WriteString("\x00")
		for _, c := range colNames {
			hashInput.WriteString(c)
			hashInput.WriteString(":")
			hashInput.WriteString(cols[c])
			hashInput.WriteString("\x01")
		}

		// C1: candidate-column resolution → reading plan.
		spec := s.params.Tables[table]
		chosen := map[string]string{}
		dataNames := make([]string, 0, len(spec.Columns))
		for d := range spec.Columns {
			dataNames = append(dataNames, d)
		}
		sort.Strings(dataNames)
		for _, dataName := range dataNames {
			for _, cand := range spec.Columns[dataName] {
				if _, ok := cols[cand]; ok {
					chosen[dataName] = cand
					break
				}
			}
			if chosen[dataName] == "" {
				if isOptional(spec.Optional, dataName) {
					continue // C1: missing optional → empty field
				}
				plan.MissingCritical = append(plan.MissingCritical, table+"."+dataName)
			}
		}
		// The json_extract source columns must also exist (C2).
		jsonFields := make([]string, 0, len(spec.JSONExtract))
		for f := range spec.JSONExtract {
			jsonFields = append(jsonFields, f)
		}
		sort.Strings(jsonFields)
		for _, f := range jsonFields {
			col := spec.JSONExtract[f].Column
			if _, ok := cols[col]; !ok {
				plan.MissingCritical = append(plan.MissingCritical, table+"."+col)
			}
		}
		plan.chosen[table] = chosen
	}
	sum := sha256.Sum256([]byte(hashInput.String()))
	plan.SchemaHash = hex.EncodeToString(sum[:])
	return plan, nil
}

func isOptional(optional []string, name string) bool {
	for _, o := range optional {
		if o == name {
			return true
		}
	}
	return false
}

func (s *SQLiteScan) jsonKeysTotal() int {
	n := 0
	for _, spec := range s.params.Tables {
		n += len(spec.JSONExtract)
	}
	return n
}
