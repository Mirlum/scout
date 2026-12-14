package parse

// Estrategia sqlite_table_scan (§3.1, v1.5 con C1–C5, G1–G2): SQLite de sesión
// ajena (opencode.db) en SOLO LECTURA, con:
//
//   (a/k) introspección PRAGMA table_info en runtime + columnas-candidatas
//         ordenadas → PLAN DE LECTURA; crítica faltante → UNKNOWN schema_drift;
//         opcional faltante → campo vacío. Criterio de versión REEMPLAZADO por
//         el HASH del schema observado contra fixtures (schema_unverified,
//         A1/§9.5) — jamás por versión del harness (D7).
//   (b/G1) reglas de lectura como TESTS: URI mode=ro + busy_timeout; acceso a
//         -wal/-shm; immutable=1 PROHIBIDO (rechazo explícito); jamás copiar
//         .db sin su -wal; jamás checkpoint/VACUUM/journal_mode.
//   (p/G2) harness cerrado: -wal SIN -shm → UNKNOWN source_unreadable +
//         reintento diferido; PROHIBIDO crear/recuperar el -shm; los datos del
//         WAL jamás se reportan como frescos. Comportamiento elegido (fail-
//         closed): ni siquiera se intenta abrir; lo que modernc haría con una
//         apertura ro directa queda documentado [A VERIFICAR] en el test G2.
//   (l/R16) extracción DENTRO de SQLite con json_extract EN la propia SQL; si
//         el driver no lo soporta → fallback quirúrgico por defecto
//         (proyección de columnas + parseo en Go de SOLO las claves declaradas
//         con allowlist). El contenido jamás persiste.
//   (m/C3) deny dura: la REGLA DE CARGA vive en manifest.Validate; aquí se
//         re-verifica (defensa en profundidad) que no haya tablas de secretos.
//   (n/C4) solo tablas v2 (opencode): session/message/part congeladas
//         PROHIBIDAS (ids ses_ duplicados → no-duplicación, O3/R14).
//   (o)    proyección explícita SIEMPRE (jamás SELECT *): hay JSON de 14 MB en
//         kv y textos de 14k+ en part.data (O5).
//   (j/O7) timestamps epoch-ms → conversión explícita (msToTime).
//   E1/D5  estados derivados por sesión (OK/WARNING/CRITICAL agent_turn_failed/
//         UNKNOWN) con umbrales de config (Thresholds).
//   R14    tokens/costo: fuente de agregados = columnas de session_v2 ÚNICAMENTE;
//         session_message solo serie temporal (nunca doble-contar).
//   D6/X2  parent_agent_id desde parent_id (NULL = raíz).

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

	_ "modernc.org/sqlite" // driver puro-Go (ADR-0001, D1); se registra side-effect

	"github.com/duvango/mirlum/internal/harness/manifest"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/redact"
)

// busyTimeoutMsSQLite: default del diseño (§3.1 b): 2000 ms.
const busyTimeoutMsSQLite = 2000

// jsonModeXxx: modos de extracción JSON (R16/C2).
const (
	JSONModeExtract  = "json_extract"      // json_extract EN la SQL (contenido jamás en memoria)
	JSONModeSurgical = "surgical_fallback" // plan B: proyección + parseo quirúrgico en Go de solo claves declaradas
)

// Thresholds son los umbrales del contrato de estados (§1.5/§7) que la
// estrategia usa para derivar E1. Defaults del diseño; el wiring real llega de
// config.toml (stale_after, active_threshold) con los pasos 4-5 (§12).
type Thresholds struct {
	// ActiveAfter: actividad reciente de la fuente (§2.1: default 90 s).
	ActiveAfter time.Duration
	// StaleAfter: ventana en la que un turno cuenta como "reciente"
	// (WARNING por partes running sin avance; CRITICAL por idle_outcome=failed
	// en turno reciente, E1; §1.5 C1).
	StaleAfter time.Duration
}

// DefaultThresholds: defaults del diseño (§2.1, §7).
func DefaultThresholds() Thresholds {
	return Thresholds{ActiveAfter: 90 * time.Second, StaleAfter: 15 * time.Minute}
}

// SQLiteJSONKey es una clave quirúrgica declarada (C2): nombre de campo →
// columna fuente (default "data") + ruta JSON (p. ej. "$.tokens.input").
type SQLiteJSONKey struct {
	Column string
	Path   string
}

// SQLiteTableSpec es la declaración de una tabla del manifiesto (§3.3 v1.5).
type SQLiteTableSpec struct {
	Columns     map[string][]string      `yaml:"columns"`             // C1: dato → lista ORDENADA de columnas candidatas
	Optional    []string                 `yaml:"optional,omitempty"`  // C1: lo NO listado aquí es CRÍTICO (falta → schema_drift)
	JSONExtract map[string]SQLiteJSONKey `yaml:"-"`                   // C2: claves quirúrgicas (shorthand "$.p" = columna data)
	JSONKeys    []string                 `yaml:"json_keys,omitempty"` // C2/C3: allowlist de claves (si solo se declara la lista)
}

// SQLiteScanParams son los params del manifiesto (§3.3).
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

// ScanOptions parametriza un Scan individual.
type ScanOptions struct {
	// ForceJSONExtract fuerza el modo de extracción (R16: tests de
	// equivalencia plan A / plan B). nil = autodetección con probe.
	ForceJSONExtract *bool
	// KnownSchemaHashes: hashes de fixtures conocidos (schema_observations,
	// A1/§9.5). nil = nada verificado aún → schema_unverified.
	KnownSchemaHashes map[string]struct{}
}

// SQLiteSession es la fila de sesión v2 con sus métricas (allowlist) y su
// estado derivado E1.
type SQLiteSession struct {
	SessionID        string
	ParentSessionID  string // parent_id bruto (D6); vacío = raíz
	ProjectID        string
	Directory        string // FORWARD slashes incluso en Windows (O1) — no normalizar
	Version          string
	Agent            string
	ModelID          string // de session_v2.model JSON (hallazgo real O5)
	ModelProvider    string
	ModelVariant     string  // [A VERIFICAR] presencia de variant entre builds
	Cost             float64 // D4: 0.0 es DATO VÁLIDO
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
	Par              model.EstadoConMotivo // estado+motivo inseparables (§1.5)
	Confidence       model.Confidence
}

// SQLiteAgentRecord es lo que el paso 4 persistirá en agents (§5): la relación
// raíz→subagente viaja en ParentAgentID (D6/X2; vacío = NULL = raíz).
type SQLiteAgentRecord struct {
	AgentID       string
	Harness       string
	Version       string
	ProjectHash   string // HMAC local (§6.2): NUNCA project_id en claro
	ParentAgentID string // vacío = NULL = sesión raíz (X2)
	FirstSeen     int64  // epoch ms
	LastSeen      int64
}

// SQLiteSidecars registra la observación de los sidecars de la BD viva (O7/D2).
type SQLiteSidecars struct {
	DB  bool
	WAL bool
	SHM bool
}

// SQLiteScanResult es el resultado de un Scan de la estrategia.
type SQLiteScanResult struct {
	Root        string
	DBPath      string // ABSOLUTA: SOLO diagnóstico en memoria del pipeline; JAMÁS persistida en claro (C4)
	Filename    string // nombre relativo del .db dentro del root (fuente-segura, C4)
	Sidecars    SQLiteSidecars
	SchemaHash  string
	SchemaKnown bool // el hash matchea un fixture conocido (opts.KnownSchemaHashes)
	// MissingCritical: "tabla" o "tabla.columna" críticos faltantes (C1).
	MissingCritical []string
	// SchemaIssue: "" | model.ReasonSchemaDrift | model.ReasonSchemaUnverified.
	SchemaIssue      model.StatusReason
	SourceUnreadable bool
	UnreadableDetail string
	DeferredRetry    bool // reintento diferido por la reconciliación (G2/R10)
	JSONMode         string
	Sessions         []SQLiteSession
	Samples          []model.Sample
	Agents           []SQLiteAgentRecord
	Cursors          map[string]int64 // rowid máx por tabla leída (cursor por fuente, §5)
}

// SQLiteScan es la estrategia parametrizada por un manifiesto validado.
type SQLiteScan struct {
	manifest manifest.Manifest
	params   SQLiteScanParams
	th       Thresholds
}

var jsonKeyNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// NewSQLiteScan construye la estrategia desde un manifiesto validado (§3.1).
// El manifiesto ya pasó la regla de carga (deny dura C3, C4); aquí se
// re-verifica (defensa en profundidad) y se decodifican los params.
func NewSQLiteScan(m manifest.Manifest, th Thresholds) (*SQLiteScan, error) {
	if m.Strategy != StrategySQLiteTableScan {
		return nil, fmt.Errorf("parse: manifiesto %s con strategy %q no es sqlite_table_scan", m.Harness, m.Strategy)
	}
	// Deny dura (C3/m) y tablas congeladas (C4): re-verificación en profundidad.
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("parse: manifiesto %s inválido: %w", m.Harness, err)
	}
	if m.States != "" && m.States != manifest.StatesOpenCodeE1 {
		return nil, fmt.Errorf("parse: states %q no soportado (v1.5 E1)", m.States)
	}

	// params: round-trip YAML para decodificar estrictamente.
	pb, err := yaml.Marshal(m.Params)
	if err != nil {
		return nil, fmt.Errorf("parse: params no serializables: %w", err)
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
		return nil, fmt.Errorf("parse: params de sqlite_table_scan inválidos: %w", err)
	}
	if strings.TrimSpace(raw.DB) == "" {
		return nil, fmt.Errorf("parse: params.db requerido (§3.3)")
	}
	if raw.Tables == nil || len(raw.Tables) == 0 {
		return nil, fmt.Errorf("parse: params.tables requerido (§3.3)")
	}
	// G1: la URI declarada exige mode=ro e immutable=1 está PROHIBIDO
	// (rechazo explícito si aparece, §3.1 b/d).
	if raw.ReadOnlyURI != "" {
		if !strings.Contains(raw.ReadOnlyURI, "mode=ro") {
			return nil, fmt.Errorf("parse: read_only_uri %q sin mode=ro (G1: solo lectura, §3.1)", raw.ReadOnlyURI)
		}
		if strings.Contains(strings.ToLower(raw.ReadOnlyURI), "immutable") {
			return nil, fmt.Errorf("parse: read_only_uri %q con immutable=1 — PROHIBIDO sobre BD vivas (G1/D2)", raw.ReadOnlyURI)
		}
	}
	if raw.TokensSource != "" && raw.TokensSource != "session_v2_columns" {
		return nil, fmt.Errorf("parse: tokens_source %q desconocido (R14: session_v2_columns)", raw.TokensSource)
	}
	if raw.JSONExtractFallback != "" && raw.JSONExtractFallback != "surgical" {
		return nil, fmt.Errorf("parse: json_extract_fallback %q desconocido (C2: surgical)", raw.JSONExtractFallback)
	}
	if _, ok := raw.Tables["session_v2"]; !ok && m.Harness == "opencode" {
		return nil, fmt.Errorf("parse: opencode exige la tabla session_v2 (R14: fuente de agregados)")
	}

	tables := make(map[string]SQLiteTableSpec, len(raw.Tables))
	for name, node := range raw.Tables {
		spec, err := decodeTableSpec(name, node)
		if err != nil {
			return nil, err
		}
		if len(spec.Columns) == 0 {
			return nil, fmt.Errorf("parse: tabla %s sin columns (C1)", name)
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

// decodeTableSpec decodifica el spec de una tabla tolerando el shorthand de
// json_extract del manifiesto: string "$.p" → {column: "data", path: "$.p"};
// mapa {column, path}.
func decodeTableSpec(name string, node yaml.Node) (SQLiteTableSpec, error) {
	var raw struct {
		Columns     map[string][]string  `yaml:"columns"`
		Optional    []string             `yaml:"optional"`
		JSONExtract map[string]yaml.Node `yaml:"json_extract"`
		JSONKeys    []string             `yaml:"json_keys"`
	}
	if err := node.Decode(&raw); err != nil {
		return SQLiteTableSpec{}, fmt.Errorf("parse: tabla %s: %w", name, err)
	}
	spec := SQLiteTableSpec{Columns: raw.Columns, Optional: raw.Optional}
	if len(raw.JSONKeys) > 0 && len(raw.JSONExtract) == 0 {
		// C3: json_keys como allowlist de claves → quirúrgico con rutas
		// identity ("$.key") sobre data.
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
			return SQLiteTableSpec{}, fmt.Errorf("parse: tabla %s: clave json_extract %q no es un alias seguro", name, field)
		}
		var key SQLiteJSONKey
		if n.Kind == yaml.ScalarNode {
			key = SQLiteJSONKey{Column: "data", Path: n.Value}
		} else {
			var m map[string]string
			if err := n.Decode(&m); err != nil {
				return SQLiteTableSpec{}, fmt.Errorf("parse: tabla %s: json_extract %q: %w", name, field, err)
			}
			key = SQLiteJSONKey{Column: m["column"], Path: m["path"]}
		}
		if key.Column == "" {
			key.Column = "data"
		}
		if !strings.HasPrefix(key.Path, "$") {
			return SQLiteTableSpec{}, fmt.Errorf("parse: tabla %s: json_extract %q: ruta %q no empieza por $", name, field, key.Path)
		}
		spec.JSONExtract[field] = key
	}
	return spec, nil
}

// Scan ejecuta un ciclo de extracción sobre el root dado (directorio raíz que
// contiene el .db, §3.3). red es OBLIGATORIO (§6.2: nada entra al buffer sin
// pasar por redact). now fija el "ahora" de la derivación de estados (los
// fixtures usan un now congelado para ser deterministas).
//
// Los errores NO abortan el contrato: salvo errores internos (params/red),
// una fuente ilegible produce un resultado con UNKNOWN source_unreadable y
// reintento diferido (§1.5, R10) — la honestidad del UNKNOWN (ADR-0008).
func (s *SQLiteScan) Scan(ctx context.Context, root string, now time.Time, red *redact.Redactor, opts ScanOptions) (*SQLiteScanResult, error) {
	if red == nil {
		return nil, fmt.Errorf("parse: redactor obligatorio (§6.2: todo pasa por redact)")
	}
	dbPath := filepath.Join(root, s.params.DB)
	res := &SQLiteScanResult{
		Root:     root,
		DBPath:   dbPath,
		Filename: filepath.ToSlash(s.params.DB),
		Cursors:  map[string]int64{},
	}

	// Observación de sidecars (O7/D2): la BD viva en WAL existe como trío.
	walExists := fileExists(dbPath + "-wal")
	shmExists := fileExists(dbPath + "-shm")
	res.Sidecars = SQLiteSidecars{DB: fileExists(dbPath), WAL: walExists, SHM: shmExists}

	if !res.Sidecars.DB {
		res.SourceUnreadable = true
		res.DeferredRetry = true
		res.UnreadableDetail = fmt.Sprintf("db ausente: %s", s.params.DB)
		return res, nil
	}
	// G2 (harness cerrado): -wal presente SIN -shm → UNKNOWN source_unreadable
	// + reintento diferido; PROHIBIDO crear/recuperar el -shm (sería escribir
	// en el árbol del harness) y los datos del WAL jamás se reportan como
	// frescos. Comportamiento elegido (fail-closed): ni siquiera se intenta
	// abrir. [A VERIFICAR] RESUELTO EMPÍRICAMENTE (test TestG2HarnessCerrado,
	// sondeo en copia temporal): modernc.org/sqlite con mode=ro directo sobre
	// -wal sin -shm ABRE la BD, CREA el -shm (recuperación del wal-index) y
	// LEE los 58 rows del WAL — es decir, escribiría en el árbol del harness
	// y reportaría como legible una fuente cuyo proceso está muerto. Por eso
	// la estrategia NO delega en el driver: el pre-check de sidecars es la
	// barrera (nota: el C-SQLite upstream devuelve SQLITE_READONLY_RECOVERY;
	// la diferencia es específica del driver y se re-verifica por CI).
	if walExists && !shmExists {
		res.SourceUnreadable = true
		res.DeferredRetry = true
		res.UnreadableDetail = "-wal presente sin -shm (harness cerrado, G2): un lector readonly no puede abrir WAL sin wal-index y NO se recupera el -shm (PROHIBIDO escribir en el árbol del harness)"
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

	// R16/C2: probe de JSON1 en el driver. VERIFICADO en el host (el probe
	// devuelve 1: la amalgamation de modernc compila con JSON1); el plan B
	// quirúrgico queda como fallback y el test de CI re-verifica por
	// plataforma. Sin JSON1 → plan B por defecto (el diseño NO depende del
	// check sin verificarlo).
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

	// (a/k) Introspección + plan de lectura.
	plan, err := s.buildPlan(db)
	if err != nil {
		res.SourceUnreadable = true
		res.UnreadableDetail = err.Error()
		return res, nil
	}
	res.MissingCritical = plan.MissingCritical
	res.SchemaHash = plan.SchemaHash
	_, res.SchemaKnown = opts.KnownSchemaHashes[res.SchemaHash]
	switch {
	case len(plan.MissingCritical) > 0:
		res.SchemaIssue = model.ReasonSchemaDrift // C1: crítica faltante = rotura conocida
	case !res.SchemaKnown:
		// A1: hash sin fixture conocido — también cuando NO se registró
		// ningún hash (nil = nada verificado aún → schema_unverified).
		res.SchemaIssue = model.ReasonSchemaUnverified
	}

	// (n/C4) doble control: jamás tablas congeladas de opencode.
	for name := range s.params.Tables {
		for _, frozen := range manifest.FrozenTables() {
			if s.manifest.Harness == "opencode" && name == frozen {
				return nil, fmt.Errorf("parse: tabla congelada %q alcanzó el lector (C4)", name)
			}
		}
	}

	// Lecturas (proyección explícita (o), cursor rowid, R14).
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

	// Estado derivado E1 + muestras + registros de agents (D6/X2).
	nowMs := now.UnixMilli()
	confidence := model.Confidence(s.manifest.Confidence)
	if confidence == "" {
		confidence = model.ConfidenceEstimated
	}
	// Identidad v1 (§5, Encargo 7/I1): agent_id = harness + ':' + id nativo.
	// La fuente-segura (nombre relativo del .db, C4) dejó de ser parte de la
	// identidad: la MISMA sesión nativa debe producir el MISMO agent_id en
	// cualquier OS/versión — la PK de agents impide la segunda fila (I2) y
	// el upsert fusiona. La fuente sigue viva como DATO (clave de cursors).
	agentIDOf := func(sessID string) string {
		return s.manifest.Harness + ":" + sessID
	}
	parentAgent := map[string]string{} // session_id → agent_id (para D6)
	for i := range sessions {
		parentAgent[sessions[i].SessionID] = agentIDOf(sessions[i].SessionID)
	}
	for i := range sessions {
		sess := &sessions[i]
		applySeries(sess, series)
		sess.Confidence = confidence
		if res.SchemaIssue != "" {
			// §1.5: UNKNOWN es honestidad — el estado derivado NO se inventa
			// cuando el shape no es confiable; las métricas legibles siguen
			// viajando (§1.1 principio 6). El motivo es el StatusReason
			// tipado del issue (construcción imposible sin motivo).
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
	// D6/X2: resolver parent_agent_id contra los agents leídos (NULL = raíz;
	// parent colgante → NULL: la relación solo se declara con padre verificado).
	for i := range res.Agents {
		sess := res.Sessions[i]
		if sess.ParentSessionID == "" {
			res.Agents[i].ParentAgentID = "" // NULL = raíz (X2)
			continue
		}
		if pid, ok := parentAgent[sess.ParentSessionID]; ok {
			res.Agents[i].ParentAgentID = pid
		}
	}
	return res, nil
}

// sessionFields produce el mapa de campos (pre-redact) de la sesión: SOLO
// campos de la allowlist del manifiesto (§6.2 capa 1) — el contenido jamás
// está aquí (los json keys quirúrgicos del manifiesto nunca incluyen content).
// Las columnas OPCIONALES ausentes (C1) producen campo VACÍO (ausente del
// mapa), nunca un 0 falso: "opcional faltante → campo vacío".
func (s *SQLiteScan) sessionFields(sess SQLiteSession, res *SQLiteScanResult, plan *readingPlan) map[string]any {
	hasCol := func(dataName string) bool {
		_, ok := plan.chosen["session_v2"][dataName]
		return ok
	}
	f := map[string]any{
		"id":              sess.SessionID,
		"version":         sess.Version,
		"agent":           sess.Agent,
		"model":           sess.ModelID, // nombre del modelo (allowlist §6.2)
		"model_id":        sess.ModelID,
		"model_provider":  sess.ModelProvider,
		"model_variant":   sess.ModelVariant, // [A VERIFICAR] presencia entre builds
		"cost_usd":        sess.Cost,         // D4: 0.0 = dato válido
		"tokens_input":    sess.TokensInput,
		"tokens_output":   sess.TokensOutput,
		"time_created":    sess.TimeCreated, // epoch ms (O7)
		"time_updated":    sess.TimeUpdated,
		"time_busy":       sess.TimeBusy,
		"time_idle":       sess.TimeIdle,
		"idle_outcome":    sess.IdleOutcome,
		"parent_agent_id": "", // D6/X2: raíz → NULL
		"parts_running":   sess.PartsRunning,
		"tool_calls":      sess.ToolCalls,
		"seq_last":        sess.SeqLast,
		"schema_hash":     res.SchemaHash,
		"tokens_source":   s.params.TokensSource, // R14
	}
	// Opcionales (C1): solo si la columna existe en el plan de lectura.
	if hasCol("tokens_reasoning") {
		f["tokens_reasoning"] = sess.TokensReasoning
	}
	if hasCol("tokens_cache_read") {
		f["tokens_cache_read"] = sess.TokensCacheRead
	}
	if hasCol("tokens_cache_write") {
		f["tokens_cache_write"] = sess.TokensCacheWrite
	}
	// hash (§6.2): directory/project_id pasan por redact → *_hash (HMAC local;
	// jamás en claro). directory con FORWARD slashes (O1) — no normalizar.
	f["directory"] = sess.Directory
	f["project_id"] = sess.ProjectID
	if sess.ParentSessionID != "" {
		// D6/X2: parent_agent_id = id nativo del padre (permitido por §6.2:
		// ids de sesión nativos); la resolución al agent_id del padre ocurre
		// tras el scan (AgentRecord.ParentAgentID; NULL = raíz).
		f["parent_agent_id"] = sess.ParentSessionID
	}
	return f
}

// assemble construye la muestra (§1.5/§5) y el registro de agents (§5) desde
// la salida YA redactada (todo pasa por redact, §6.2).
func (s *SQLiteScan) assemble(sess SQLiteSession, res *SQLiteScanResult, now time.Time, redacted map[string]any, agentIDOf func(string) string) (model.Sample, SQLiteAgentRecord, error) {
	agentID := agentIDOf(sess.SessionID)
	sample := model.Sample{
		AgentID:    agentID,
		Ts:         now.UnixMilli(),
		Confidence: sess.Confidence,
		Attrs:      map[string]any{},
	}
	sample.Aplicar(sess.Par) // estado+motivo del par tipado (§1.5)
	if v, ok := redacted["model"].(string); ok {
		sample.Model = v
	}
	tin, _ := numOf(redacted, "tokens_input")
	tout, _ := numOf(redacted, "tokens_output")
	total := tin + tout // R14: tokens de la muestra = agregados de session_v2 (in+out)
	if tin != 0 || tout != 0 {
		sample.Tokens = &total
	}
	// attrs = redactado MENOS lo que vive en columnas propias (§5): model
	// (samples.model) y los hashes (agents.project_hash / correlación local).
	// El desglose de tokens SÍ queda en attrs (§5: desglose en attrs).
	for k, v := range redacted {
		switch k {
		case "model", "directory_hash", "project_id_hash":
			continue
		}
		sample.Attrs[k] = v
	}
	if err := sample.Validate(); err != nil {
		return model.Sample{}, SQLiteAgentRecord{}, fmt.Errorf("parse: muestra de %s viola el contrato: %w", agentID, err)
	}
	agent := SQLiteAgentRecord{
		AgentID:     agentID,
		Harness:     s.manifest.Harness,
		Version:     sess.Version,
		ProjectHash: strOf(redacted, "project_id_hash"), // §6.2: jamás project_id en claro
		FirstSeen:   sess.TimeCreated,
		LastSeen:    sess.TimeUpdated,
	}
	return sample, agent, nil
}

// --- Derivación de estado E1 (v1.5, D5/C5, §2.2) ---

// deriveEstadoE1 deriva el estado de una sesión de opencode de sus propios
// datos medidos (confidence: measured, D4). Los umbrales vienen de
// Thresholds (config: stale_after / active_threshold, §7):
//
//	OK       partes running con avance reciente, actividad reciente, o
//	         turno terminado succeeded (o sesión histórica en reposo).
//	WARNING  partes running sin avance (time_updated) por más de stale_after.
//	CRITICAL idle_outcome=failed en un turno reciente — motivo PROPIO
//	         agent_turn_failed (fallo del AGENTE, no del observador; base
//	         medida en la BD del harness, NO depende del vínculo proceso↔sesión
//	         de R12).
//	UNKNOWN  lo deciden los schema issues ANTES de llamar aquí (§1.5).
//
// ORDEN DE EVALUACIÓN (nota de revisión): PartsRunning se evalúa ANTES que
// idle_outcome=failed → un turno fallido reciente con partes colgadas reporta
// WARNING (running_sin_avance) y enmascara el CRITICAL agent_turn_failed.
// Trade-off aceptado a propósito: mientras haya partes running la sesión
// "sigue en curso", y el fallo previo no se eleva por encima de esa señal.
// El reorden (CRITICAL primero) se decide en el paso 4 SOLO si los fixtures
// lo justifican; hoy se documenta el comportamiento, no se cambia.
// El retorno es model.EstadoConMotivo: un estado no-OK SIN motivo es
// imposible de construir (§1.5).
func deriveEstadoE1(sess *SQLiteSession, nowMs int64, th Thresholds) model.EstadoConMotivo {
	fresh := func(ts int64) bool { return ts > 0 && nowMs-ts <= th.StaleAfter.Milliseconds() }
	switch {
	case sess.PartsRunning > 0:
		if fresh(sess.TimeUpdated) {
			return model.OKMotivado("turno_en_curso")
		}
		// Partes running sin avance del WAL/sesión sobre el umbral.
		return model.WarningMotivado("running_sin_avance")
	case sess.IdleOutcome == "failed" && (fresh(sess.TimeIdle) || fresh(sess.TimeUpdated)):
		return model.CriticalMotivado("agent_turn_failed") // motivo propio E1 (D5)
	case fresh(sess.TimeUpdated) && sess.IdleOutcome == "":
		return model.OKMotivado("actividad_reciente")
	case sess.IdleOutcome == "succeeded":
		return model.OKMotivado("turno_succeeded")
	default:
		// Sesión histórica sin nada en curso: reposo legítimo (§1.5 OK).
		return model.OKMotivado("historica")
	}
}

// --- Acceso readonly (G1) ---

// openReadOnlySQLite abre la BD ajena EXCLUSIVAMENTE en modo ro con
// busy_timeout (§3.1 a-b). La URI que se usa SIEMPRE la construye esta
// función; la declarada en el manifiesto es documental y se validó en New
// (mode=ro presente, immutable ausente).
func openReadOnlySQLite(dbPath string) (*sql.DB, string, error) {
	// Absolutiza SIEMPRE: la forma autoritativa de la URI es /C:/... y una
	// ruta relativa con "/" prefijo se resolvería mal (CANTOPEN 14).
	abs, aerr := filepath.Abs(dbPath)
	if aerr != nil {
		return nil, "", fmt.Errorf("parse: ruta de BD no absolutizable %q: %w", dbPath, aerr)
	}
	u := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(abs)} // forma autoritativa en Windows (store §5)
	q := url.Values{}
	q.Set("mode", "ro") // (a) SOLO lectura — jamás rw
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
		return nil, uri, fmt.Errorf("parse: BD %s no legible en mode=ro (¿BD viva sin -wal/-shm accesibles?, D2/R10): %w", filepath.Base(dbPath), err)
	}
	return db, uri, nil
}

// assertReadOnlySQL es el guard G1 (§3.1 c): TODA sentencia que la estrategia
// ejecuta pasa por aquí. Solo SELECT y PRAGMA table_info; jamás pragmas que
// escriben ni checkpoints ni VACUUM/journal_mode (prohibición (c)). Las
// palabras de escritura se chequean por PREFIJO (los identificadores del
// manifiesto pueden contener "update"/"create" como parte del nombre: p. ej.
// la columna time_updated) y los SELECT, además, por cláusulas de riesgo
// (RETURNING / INTO / multi-sentencia).
func assertReadOnlySQL(q string) error {
	if strings.TrimSpace(q) == "" {
		return fmt.Errorf("parse: sentencia vacía (G1 §3.1 c)")
	}
	s := strings.ToLower(strings.TrimSpace(q))
	if strings.Contains(s, ";") {
		return fmt.Errorf("parse: multi-sentencia prohibida (G1 §3.1 c)")
	}
	switch {
	case strings.HasPrefix(s, "pragma table_info("):
		return nil // introspección (a/k): única forma de PRAGMA permitida
	case strings.HasPrefix(s, "select"):
		for _, frag := range []string{
			"wal_checkpoint", "vacuum", "journal_mode", "returning", " into ",
		} {
			if strings.Contains(s, frag) {
				return fmt.Errorf("parse: sentencia prohibida (G1 §3.1 c: jamás escrituras/checkpoints) — contiene %q", frag)
			}
		}
		return nil
	}
	return fmt.Errorf("parse: sentencia fuera del vocabulario readonly (solo SELECT / PRAGMA table_info): %q", truncForError(q))
}

func truncForError(q string) string {
	if len(q) > 60 {
		return q[:60] + "…"
	}
	return q
}

// probeJSON1 (R16/C2): ¿el driver expone las funciones JSON de SQLite?
// modernc.org/sqlite compila la amalgamation con JSON1 — VERIFICADO en el
// host (probe devuelve 1; el test R16 lo re-verifica por plataforma); el plan
// B quirúrgico queda como fallback por defecto hasta confirmar en las 3
// plataformas de CI.
func probeJSON1(db *sql.DB) bool {
	var v sql.NullString
	err := db.QueryRow(`SELECT json_extract('{}','$.a')`).Scan(&v)
	return err == nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// CopySQLiteSnapshot copia una BD SQLite ajena JUNTO con sus sidecars (G1,
// O7): si existe -wal, se copia SIEMPRE junto con el .db — jamás un snapshot
// .db-only (pierde TODO el WAL: 17 MB de datos recientes en el host real, O7).
// El -shm se copia solo si existe (su ausencia es el caso G2 del destino, no
// del snapshot). Es la utilidad para captura de fixtures/doctor; el parser en
// vivo NUNCA copia: lee la BD in situ en mode=ro.
//
// RIESGO (nota de revisión): la copia NO es atómica — los TRES archivos se
// copian secuencialmente, de modo que un escritor vivo del harness ENTRE
// copias puede desincronizar .db/-wal (frontera de commits distinta en cada
// archivo). Por eso solo se usa en captura de fixtures/doctor (momento
// controlado), jamás en la ruta del parser en vivo; el snapshot resultante se
// valida por shape/cardinalidad, no por equivalencia byte a byte.
func CopySQLiteSnapshot(srcDir, dstDir, dbName string) error {
	src := filepath.Join(srcDir, dbName)
	if !fileExists(src) {
		return fmt.Errorf("parse: snapshot: %s no existe", src)
	}
	if !fileExists(src + "-wal") {
		// BD ya checkpointeada: el .db es completo; copia directa.
		return copyFile(filepath.Join(dstDir, dbName), src)
	}
	// BD viva en WAL: los TRES archivos viajan juntos (G1: jamás .db sin -wal).
	for _, suf := range []string{"", "-wal", "-shm"} {
		path := src + suf
		if suf == "-shm" && !fileExists(path) {
			continue // G2 del origen: -shm ausente; el snapshot hereda ese estado
		}
		if !fileExists(path) {
			return fmt.Errorf("parse: snapshot: falta %s%s (BD viva exige .db/-wal/-shm, D2)", dbName, suf)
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

// msToTime convierte un timestamp epoch-ms (O7: todas las columnas time_* de
// opencode son epoch-ms) a time.Time. ts <= 0 → zero (no poblado).
func msToTime(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ts)
}

// --- Plan de lectura (a/k, C1/D7) ---

type readingPlan struct {
	// observed: tabla → columna → tipo declarado (PRAGMA table_info).
	observed map[string]map[string]string
	// chosen: tabla → dato → columna resuelta (primera candidata existente).
	chosen map[string]map[string]string
	// missingCritical: "tabla" o "tabla.columna" (C1).
	MissingCritical []string
	// SchemaHash: SHA-256 del shape observado de las tablas DECLARADAS
	// (nombre + columnas:tipo ordenadas) — el criterio que REEMPLAZA a
	// `versions` (C1/A1; jamás por versión del harness).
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

		// Hash del schema observado (A1): columnas ordenadas con su tipo.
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

		// C1: resolución de columnas-candidatas → plan de lectura.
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
					continue // C1: opcional faltante → campo vacío
				}
				plan.MissingCritical = append(plan.MissingCritical, table+"."+dataName)
			}
		}
		// Las columnas fuente de json_extract también deben existir (C2).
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
