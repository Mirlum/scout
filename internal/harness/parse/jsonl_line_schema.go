package parse

// Estrategia jsonl_line_schema (§3.1, v1.5; H1–H6 v1.3): transcripts JSONL de
// claude-code (`~/.claude/projects/<slug>/<session-uuid>.jsonl`), con:
//
//   (R13a) parseo STREAMING por offset: el archivo se lee incrementalmente
//          desde el cursor guardado; JAMÁS se carga el archivo entero (líneas
//          de cientos de KB/MB con contenido completo son normales);
//   (R13)  tolerancia por línea: BOM inicial y CRLF/LF sin romper offsets;
//          última línea truncada (append concurrente) → descartada y
//          re-parseada en la próxima pasada (cursor al inicio de la línea);
//          línea no-JSON → ParseError con offset+hash, JAMÁS la línea cruda
//          (D1); sesión con RESUME reabierta (mismo uuid) → el cursor por
//          archivo continúa;
//   (H1)   deduplicación CRÍTICA de `usage` por `dedup_key` (message.id):
//          un turno API = N líneas `assistant` con el MISMO usage — sumar
//          naive multiplica por el nº de bloques (error de orden de
//          magnitud); el extractor agrupa y se queda con el ÚLTIMO valor
//          visto. El estado dedup es ACUMULADO por fuente: un delta que
//          parte un turno entre dos pasadas sigue deduplicando correcto;
//   (H3)   rutas de campos reales: `message.model`, `message.usage.*`
//          (input/output/cache_read/cache_creation) con CANDIDATAS ordenadas
//          (C1); `cwd` solo como insumo del project_hash (HMAC, H4 — jamás
//          persistido en claro); `agent_id` fuente-segura (C4: jamás slug);
//   (H2)   subagentes `<session-uuid>/subagents/agent-<agentId>.jsonl`
//          (isSidechain: true) como fuentes adicionales del mismo harness;
//          su ausencia es DATO, no error; el vínculo padre→hijo usa
//          `toolUseResult.agentId` (parent_agent_id);
//          `sourceToolAssistantUUID` NO es el puntero de spawn;
//   (H5)   sin registro terminal: "terminado" = mtime (llega del watcher,
//          paso 4); a nivel parser la vida se deriva de los timestamps de
//          las líneas; tipos bookkeeping conocidos → NO inflan
//          unknown_lines; tipos verdaderamente desconocidos → cuentan
//          (insumo de schema_drift);
//   (H6d)  filtro de non-transcripts: solo `*.jsonl` nombre-uuid; otros
//          archivos del dir del slug tolerados sin alarmar;
//   (A1)   SHA-256 del SHAPE observado (claves aplanadas por tipo de
//          entrada) contra los fixtures conocidos → schema_unverified /
//          schema_drift.
//
// Frontera igual que sqlite_table_scan: la salida es Sample/AgentRecord +
// info de cursor (offset/uuid/file-id) — SIN persistencia (paso 4, §12).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
)

// AgentRecord es lo que el paso 4 persistirá en agents (§5) — el mismo
// esquema de sqlite_table_scan (nombre histórico de M1.3).
type AgentRecord = SQLiteAgentRecord

// jsonlUnknownRatioThreshold (§9.5): tasa de líneas no reconocidas sobre este
// umbral → UNKNOWN schema_drift.
const jsonlUnknownRatioThreshold = 0.5

// jsonlShapeDepth: profundidad máx del aplanado de claves para el shape
// observado (message.usage.input_tokens queda a profundidad 3).
const jsonlShapeDepth = 4

// jsonlSubagentsPattern: ÚNICO patrón extra_paths soportado (H2, claude-code).
var jsonlSubagentsPattern = regexp.MustCompile(`^<session-uuid>/subagents/agent-<agentId>\.jsonl$`)

// jsonlUUIDCore: núcleo uuid (36 chars, guiones en las posiciones canónicas).
// El filtro H6d: los transcripts son `<uuid>.jsonl` y los dirs de subagentes
// `<uuid>/`; cualquier otro nombre del dir del slug se TOLERA sin alarmar.
var jsonlUUIDCore = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isUUIDFile(name string) bool {
	return strings.HasSuffix(name, ".jsonl") && jsonlUUIDCore.MatchString(strings.TrimSuffix(name, ".jsonl"))
}

func isUUIDDir(name string) bool { return jsonlUUIDCore.MatchString(name) }

// JSONLUsage son los CUATRO contadores enteros del usage (H3, §2.1):
// input_tokens, output_tokens, cache_read_input_tokens,
// cache_creation_input_tokens.
type JSONLUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
}

// Add suma usages YA DEDUPADOS (H1: nunca se suman líneas crudas del mismo
// message.id — solo un valor por id).
func (u JSONLUsage) Add(o JSONLUsage) JSONLUsage {
	return JSONLUsage{
		InputTokens:         u.InputTokens + o.InputTokens,
		OutputTokens:        u.OutputTokens + o.OutputTokens,
		CacheReadTokens:     u.CacheReadTokens + o.CacheReadTokens,
		CacheCreationTokens: u.CacheCreationTokens + o.CacheCreationTokens,
	}
}

// JSONLSourceState es el estado dedup acumulado de UNA fuente (archivo) entre
// pasadas (H1 entre deltas: un turno API repartido entre dos pasadas sigue
// deduplicando correcto). El paso 4 lo persiste junto al cursor — el parser
// NO persiste (frontera igual que opencode).
//
// Crecimiento del estado (v1.5, presupuesto §9.4): `Usage` retiene
// ~100 B/turno/fuente SIN evicción en el parser — el precio de los totales
// acumulados en sesiones con resume (H5), donde un mismo transcript abarca
// días o miles de turnos y cada id debe seguir deduplicando (el último valor
// por message.id gana). La política de cap/compaction vive en el wiring del
// paso 4 (internal/aggregate, DECISIÓN del paquete): cap POR FUENTE (512,
// consolidación FIFO en `__consolidated__` — los totales siguen EXACTOS),
// cap GLOBAL a escala Store (config aggregate.dedup_state_total_cap: se
// consolidan primero las fuentes menos recientemente activas — el estado
// persistido NO necesita el histórico completo por fuente, solo las
// entradas recientes + totales, porque los acumulados que alimentan las
// deltas derivan de la última muestra persistida, §6.1/C5) y
// RECONSTRUCCIÓN del mapa tras cada consolidación (la evicción no devuelve
// los buckets de un mapa Go: factor dominante del residente a escala).
// Con esas cotas el estado queda acotado por más que crezca el host; el
// parser solo produce el estado.
type JSONLSourceState struct {
	Fuente string `json:"fuente"` // ruta relativa al root (nombre-uuid; sin slug ni cwd, C4/H4)
	// Usage: dedup por message.id (H1) — ÚLTIMO valor visto por id, acumulado.
	Usage map[string]JSONLUsage `json:"usage"`
	// FirstSeenMS/LastSeenMS: timestamps de las líneas (epoch ms); el resume
	// REABRE el mismo archivo (H5): el rango puede abarcar días.
	FirstSeenMS   int64  `json:"first_seen_ms"`
	LastSeenMS    int64  `json:"last_seen_ms"`
	LastTimestamp string `json:"last_timestamp,omitempty"` // ISO 8601 cruda de la última línea con timestamp
	Model         string `json:"model,omitempty"`
	Version       string `json:"version,omitempty"` // del CLI que escribió la línea — insumo de drift (H3)
	CWD           string `json:"cwd,omitempty"`     // insumo del hash (H4): jamás persistido en claro (viaja solo por redact)
	SessionID     string `json:"session_id,omitempty"`
	// SpawnedAgents: agentIds sembrados por ESTA fuente (toolUseResult.agentId
	// — el vínculo padre→subagente VERIFICADO, H2; sourceToolAssistantUUID no).
	SpawnedAgents map[string]struct{} `json:"spawned_agents,omitempty"`
	ToolCalls     int                 `json:"tool_calls"` // bloques tool_use (SOLO conteo, jamás contenido)
}

// cloneState copia el estado (el estado del caller jamás se muta en sitio).
func cloneState(st *JSONLSourceState) *JSONLSourceState {
	if st == nil {
		return nil
	}
	out := *st
	out.Usage = make(map[string]JSONLUsage, len(st.Usage))
	for k, v := range st.Usage {
		out.Usage[k] = v
	}
	out.SpawnedAgents = make(map[string]struct{}, len(st.SpawnedAgents))
	for k := range st.SpawnedAgents {
		out.SpawnedAgents[k] = struct{}{}
	}
	return &out
}

// mergeStates fusiona la pasada nueva sobre el estado acumulado anterior
// (H1: el último valor de cada message.id gana, dentro y entre pasadas).
func mergeStates(prior, pass *JSONLSourceState) *JSONLSourceState {
	if prior == nil {
		return cloneState(pass)
	}
	out := cloneState(prior)
	if pass == nil {
		return out
	}
	for k, v := range pass.Usage {
		out.Usage[k] = v // ÚLTIMO VALOR GANA (H1)
	}
	if pass.FirstSeenMS > 0 && (out.FirstSeenMS == 0 || pass.FirstSeenMS < out.FirstSeenMS) {
		out.FirstSeenMS = pass.FirstSeenMS
	}
	if pass.LastSeenMS > out.LastSeenMS {
		out.LastSeenMS = pass.LastSeenMS
	}
	if pass.LastTimestamp != "" {
		out.LastTimestamp = pass.LastTimestamp
	}
	if pass.Model != "" {
		out.Model = pass.Model
	}
	if pass.Version != "" {
		out.Version = pass.Version
	}
	if pass.CWD != "" {
		out.CWD = pass.CWD
	}
	if pass.SessionID != "" {
		out.SessionID = pass.SessionID
	}
	for k := range pass.SpawnedAgents {
		out.SpawnedAgents[k] = struct{}{}
	}
	out.ToolCalls += pass.ToolCalls
	return out
}

// sumUsage suma los valores DEDUPADOS (H1): un valor por message.id.
func sumUsage(usage map[string]JSONLUsage) JSONLUsage {
	var total JSONLUsage
	for _, u := range usage {
		total = total.Add(u)
	}
	return total
}

// JSONLScanParams son los params del manifiesto (§3.3 v1.5) decodificados.
type JSONLScanParams struct {
	Glob           string   // "*.jsonl" (H6d)
	DedupKey       string   // "message.id" (H1)
	UsageAt        string   // "message.usage" (H3)
	AssistantModel []string // candidatas C1 (p. ej. [message.model])
	AssistantUsage []string // candidatas C1 (p. ej. [message.usage, usage])
	UserKind       string   // "doble-semantica" (H5)
	KnownDiscarded []string // tipos bookkeeping que NO inflan unknown_lines (H5)
}

// JSONLScanOptions parametrizan un Scan individual.
type JSONLScanOptions struct {
	// Cursors: fuente-segura → offset de la pasada anterior (R13a). nil =
	// primera pasada (offset 0). El resume REABRE el mismo archivo (H5): el
	// cursor continúa; un archivo reescrito por debajo del cursor →
	// re-parse completo desde 0 con estado fresco.
	Cursors map[string]int64
	// States: estado dedup acumulado por fuente (H1 entre pasadas). nil =
	// primera pasada.
	//
	// Es un CALLBACK, no un mapa: el parser pide el estado SOLO de las
	// fuentes cuyo estado necesita (las que muestrea o las que fusiona).
	// Cargar un estado cuesta al llamador una consulta a la base, y bajo
	// una tormenta de eventos las fuentes cuyos bytes NO cambiaron son la
	// mayoría: pedirlas todas era el coste dominante del daemon (§9.4). El
	// callback DEBE ser idempotente (puede llamarse más de una vez por
	// misma rel).
	States func(rel string) *JSONLSourceState
	// Only: the sources to scan, as rels relative to the root (slash). nil =
	// the whole target (the periodic cycle). The EVENT path passes only the
	// sources the watcher reported: re-scanning the whole slug dir on every
	// event was the storm amplification (§9.4 budget — the untouched
	// sources of the dir were stat'ed, opened and closed for nothing).
	//
	// The sources are built from the rels (no directory listing): the
	// watcher already knows which file changed.
	Only []string
	// KnownSchemaHashes: hashes de fixtures conocidos (schema_observations,
	// A1/§9.5). nil = nada verificado aún → schema_unverified. NOTA
	// DOCUMENTAL (ORD v1.3): con fixtures documentales el wiring real pasa
	// SOLO hashes de captura real → `doctor` reporta schema_unverified hasta
	// capturar claude-code (§9.3 nota honesta).
	KnownSchemaHashes map[string]struct{}
	// OnlyChanged: emit samples and agent records ONLY for the sources that
	// produced new data. The periodic reconciliation cycle keeps emitting one
	// sample per session per cycle (§6.1); the EVENT path does not need to:
	// a source whose data did not change would carry the same accumulated
	// values, and writing them again costs a row per source — in a storm of
	// 50 events/s over 1000 sessions that was the dominant cost of the
	// daemon (§9.4 budget).
	OnlyChanged bool
}

// JSONLFileResult es el resultado por fuente (archivo): cursor + contadores.
type JSONLFileResult struct {
	Fuente        string   // ruta relativa al root (nombre-uuid; sin slug ni cwd — C4/H4)
	SessionID     string   // id-nativo: session-uuid (raíz) o agentId (subagente)
	Sidechain     bool     // H2: isSidechain true en subagents/
	AgentID       string   // '<harness>:<fuente-segura>:<id-nativo>' (C4)
	ParentAgentID string   // resuelto vía toolUseResult.agentId del PADRE (H2); vacío = raíz o sin enlace verificado
	Offset        int64    // cursor final: offset del próximo byte a leer (R13a)
	Inode         string   // file-id del OS (Windows: file-id NTFS nativo vía GetFileInformationByHandle — [A VERIFICAR] cerrado en el paso 4, a9dfc1b/ffb752b)
	Truncated     bool     // última línea truncada descartada (R13d): re-parse en la próxima pasada
	UnknownLines  int      // tipos NO declarados (insumo de schema_drift, H5)
	ParseErrors   []string // errores D1 seguros (offset+hash; jamás la línea cruda)
	SpawnedAgents []string // agentIds sembrados por esta fuente (ordenados; determinista)
	Unreadable    bool     // la fuente no pudo abrirse → UNKNOWN source_unreadable (§1.5)
	// NoNewData: the source has no bytes beyond the cursor — it was opened
	// for readability but NOT parsed (budget fast path, §9.4). The accumulated
	// state (H1) is unchanged, so the daemon does not re-ingest it.
	NoNewData bool
	// Changed: the source produced NEW data in this pass (at least one
	// complete JSON line, or the file was rewritten under the cursor). Only
	// a changed source needs a sample: the accumulated values of an
	// unchanged source are identical, and re-writing them costs a row per
	// source (the dominant cost of the event path under a storm, §9.4).
	Changed bool
	// Gone: the source disappeared (transcript rotation) between the event
	// and the scan. It is NOT unreadable: there is nothing to parse, no
	// cursor and no sample. The reconciliation forgets it (D9).
	Gone bool

	parsed     int  // líneas JSON válidas procesadas (para el ratio del drift)
	resetState bool // archivo reescrito bajo el cursor → el estado previo no aplica
}

// JSONLScanResult es el resultado de un Scan de la estrategia.
type JSONLScanResult struct {
	Root string
	// Schema (A1): hash del shape observado vs fixtures conocidos.
	SchemaHash   string
	SchemaKnown  bool
	SchemaIssue  model.StatusReason // "" | schema_drift | schema_unverified
	UnknownRatio float64
	Files        []JSONLFileResult
	Samples      []model.Sample
	Agents       []AgentRecord
	Cursors      map[string]int64             // fuente-segura → offset final (paso 4)
	States       map[string]*JSONLSourceState // estado dedup acumulado (H1) para el paso 4
	Tolerated    []string                     // non-transcripts tolerados sin alarmar (H6d)
	Inodes       map[string]string            // fuente-segura → file-id (paso 4)
	// Budget counters (§9.4): what this pass actually did.
	// FilesSkipped: sources with no bytes beyond the cursor (not parsed).
	// StatesCloned: accumulated states copied (H1 merge) — the metric that
	// shows whether the storm amplification is gone.
	FilesSkipped int
	StatesCloned int
	// ParsedLines: complete JSON lines parsed in this pass. A pass that
	// parsed NO line observed NO shape: its schema hash is the hash of the
	// EMPTY shape set, which is not an observation of the harness (the
	// daemon uses this to avoid recording a fake shape observation per
	// event, §9.4/§9.5).
	ParsedLines int
	// SourceUnreadable: el ROOT del dir de proyecto es ilegible (§1.5).
	SourceUnreadable bool
	UnreadableDetail string // diagnóstico en memoria; sin rutas sensibles
}

// JSONLScan es la estrategia parametrizada por un manifiesto validado.
type JSONLScan struct {
	manifest manifest.Manifest
	params   JSONLScanParams
	th       Thresholds
}

// NewJSONLScan construye la estrategia desde un manifiesto validado (§3.1).
// El manifiesto ya pasó la regla de carga (deny dura C3); aquí se decodifican
// los params estrictamente y se re-verifican las reglas H1/H3/H4/H6d/H2.
func NewJSONLScan(m manifest.Manifest, th Thresholds) (*JSONLScan, error) {
	if m.Strategy != StrategyJSONLLineSchema {
		return nil, fmt.Errorf("parse: manifiesto %s con strategy %q no es jsonl_line_schema", m.Harness, m.Strategy)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("parse: manifiesto %s inválido: %w", m.Harness, err)
	}
	pb, err := yaml.Marshal(m.Params)
	if err != nil {
		return nil, fmt.Errorf("parse: params no serializables: %w", err)
	}
	var raw struct {
		Glob     string               `yaml:"glob"`
		DedupKey string               `yaml:"dedup_key"`
		UsageAt  string               `yaml:"usage_at"`
		Entries  map[string]yaml.Node `yaml:"entries"`
	}
	dec := yaml.NewDecoder(strings.NewReader(string(pb)))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse: params de jsonl_line_schema inválidos: %w", err)
	}
	if raw.Glob != "*.jsonl" {
		return nil, fmt.Errorf("parse: glob %q — jsonl_line_schema exige \"*.jsonl\" nombre-uuid (H6d: non-transcripts tolerados)", raw.Glob)
	}
	if strings.TrimSpace(raw.DedupKey) == "" {
		return nil, fmt.Errorf("parse: params.dedup_key requerido (H1: dedup del usage por message.id)")
	}
	if strings.HasPrefix(raw.DedupKey, "$") || strings.Contains(raw.DedupKey, "[") {
		return nil, fmt.Errorf("parse: dedup_key %q fuera del vocabulario (ruta de claves dotted, p. ej. message.id)", raw.DedupKey)
	}
	if strings.TrimSpace(raw.UsageAt) == "" {
		return nil, fmt.Errorf("parse: params.usage_at requerido (H3: usage NO es top-level en claude-code)")
	}

	params := JSONLScanParams{Glob: raw.Glob, DedupKey: raw.DedupKey, UsageAt: raw.UsageAt}
	assistantSeen := false
	for name, node := range raw.Entries {
		switch name {
		case "assistant":
			assistantSeen = true
			var spec struct {
				Model []string `yaml:"model"`
				Usage []string `yaml:"usage"`
			}
			if err := strictEntryDecode(name, node, &spec); err != nil {
				return nil, err
			}
			if len(spec.Model) == 0 || len(spec.Usage) == 0 {
				return nil, fmt.Errorf("parse: entries.assistant exige candidatas model/usage (C1/H3)")
			}
			for _, c := range append(append([]string{}, spec.Model...), spec.Usage...) {
				if strings.HasPrefix(c, "$") || strings.Contains(c, "[") {
					return nil, fmt.Errorf("parse: candidata %q fuera del vocabulario (rutas dotted, C1)", c)
				}
			}
			params.AssistantModel = spec.Model
			params.AssistantUsage = spec.Usage
		case "user":
			var spec struct {
				Kind string `yaml:"kind"`
			}
			if err := strictEntryDecode(name, node, &spec); err != nil {
				return nil, err
			}
			if spec.Kind != "doble-semantica" {
				return nil, fmt.Errorf("parse: entries.user.kind %q desconocido (H5: doble-semantica prompt vs tool_result)", spec.Kind)
			}
			params.UserKind = spec.Kind
		case "known_discarded":
			var list []string
			if err := node.Decode(&list); err != nil {
				return nil, fmt.Errorf("parse: entries.known_discarded: %w", err)
			}
			params.KnownDiscarded = list
		default:
			return nil, fmt.Errorf("parse: entries.%q desconocida (declaradas: assistant, user, known_discarded — H5)", name)
		}
	}
	if !assistantSeen {
		return nil, fmt.Errorf("parse: entries.assistant requerida (H3: model/usage de claude-code)")
	}
	foundUsageAt := false
	for _, c := range params.AssistantUsage {
		if c == params.UsageAt {
			foundUsageAt = true
		}
	}
	if !foundUsageAt {
		return nil, fmt.Errorf("parse: usage_at %q no está entre las candidatas de usage %v (C1/H3)", params.UsageAt, params.AssistantUsage)
	}
	// H4 (defensa en profundidad): el insumo del project_hash es el cwd.
	if !containsStr(m.Hash, "cwd") {
		return nil, fmt.Errorf("parse: hash %v sin \"cwd\" (H4: project_hash desde el CWD de las líneas, JAMÁS desde el slug)", m.Hash)
	}
	// Defensa: si lo extraído no está en allow, redact lo descartaría en
	// silencio (§6.2) — el manifiesto debe declarar las rutas H3 críticas.
	for _, need := range []string{"message.model",
		"message.usage.input_tokens", "message.usage.output_tokens",
		"message.usage.cache_read_input_tokens", "message.usage.cache_creation_input_tokens"} {
		if !containsStr(m.Allow, need) {
			return nil, fmt.Errorf("parse: allow sin %q — la extracción H3 se descartaría en la frontera (§6.2)", need)
		}
	}
	// H2: extra_paths con el patrón subagents/ (ÚNICO soportado).
	for _, p := range m.ExtraPaths {
		if !jsonlSubagentsPattern.MatchString(p) {
			return nil, fmt.Errorf("parse: extra_paths %q — jsonl_line_schema soporta SOLO %q (H2: subagents/ de claude-code)", p, jsonlSubagentsPattern.String())
		}
	}
	if th == (Thresholds{}) {
		th = DefaultThresholds()
	}
	return &JSONLScan{manifest: m, params: params, th: th}, nil
}

// strictEntryDecode decodifica un nodo YAML de entries rechazando claves no
// declaradas (validación estricta §3.1).
func strictEntryDecode(name string, node yaml.Node, out any) error {
	var probe map[string]yaml.Node
	if err := node.Decode(&probe); err != nil {
		return fmt.Errorf("parse: entries.%s: %w", name, err)
	}
	for k := range probe {
		switch k {
		case "model", "usage", "kind":
		default:
			return fmt.Errorf("parse: entries.%s.%q no declarada (validación estricta §3.1)", name, k)
		}
	}
	if err := node.Decode(out); err != nil {
		return fmt.Errorf("parse: entries.%s: %w", name, err)
	}
	return nil
}

func containsStr(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

// jsonlSource es una fuente descubierta en el dir del slug.
type jsonlSource struct {
	rel       string // ruta relativa al root (fuente-segura, C4/H4)
	abs       string
	native    string // session-uuid (raíz) o agentId (subagente)
	sidechain bool
}

// agentIDJSONL construye el agent_id (contrato de identidad v1, §5, Encargo 7/
// I1): 'harness:<id-nativo>'. La fuente-segura (ruta relativa hasheada, C4)
// dejó de ser parte de la identidad — variaba entre OS/versiones y duplicaba
// agentes; sigue viva como DATO (clave de cursors/dedup). El id-nativo de un
// subagente es '<session-uuid>/<agentId>' (nativeJSONL): agentId NO es único
// entre sesiones; el uuid del padre es un identificador NATIVO de sesión
// (hex canónico del layout H2), jamás una ruta de máquina.
func agentIDJSONL(harness, native string) string {
	return harness + ":" + native
}

// nativeJSONL compone el id-nativo de identidad de UNA fuente: raíz =
// session-uuid; subagente = '<session-uuid-padre>/<agentId>' (I3). El uuid del
// padre sale del LAYOUT del harness (H2: `<session-uuid>/subagents/…`) — el
// MISMO uuid que verifica el enlace spawn del padre (toolUseResult.agentId).
// NO se usa el sessionId de las líneas del subagente: puede no coincidir con
// el dir tras copias/reanudaciones del transcript (hallazgo del test del
// Encargo 7); el uuid del dir es el identificador NATIVO de la sesión padre.
func nativeJSONL(so jsonlSource) string {
	if !so.sidechain {
		return so.native
	}
	if i := strings.IndexByte(so.rel, '/'); i > 0 {
		return so.rel[:i] + "/" + so.native
	}
	return so.native
}

// enumerate lists the sources of a target dir (H6d: the non-transcripts are
// tolerated without alarming; H2: the <session-uuid>/subagents/ dir holds
// the subagent transcripts).
func (s *JSONLScan) enumerate(root string, res *JSONLScanResult) []jsonlSource {
	dirEntries, err := os.ReadDir(root)
	if err != nil {
		res.SourceUnreadable = true
		res.UnreadableDetail = "dir de proyecto ilegible"
		return nil
	}
	var sources []jsonlSource
	byName := map[string]os.DirEntry{}
	names := make([]string, 0, len(dirEntries))
	for _, e := range dirEntries {
		names = append(names, e.Name())
		byName[e.Name()] = e
	}
	sort.Strings(names)
	for _, name := range names {
		de := byName[name]
		if !isUUIDFile(name) && !isUUIDDir(name) {
			// H6d: solo `*.jsonl` nombre-uuid; el resto se TOLERA sin alarmar.
			res.Tolerated = append(res.Tolerated, name)
			continue
		}
		if de.IsDir() {
			if !isUUIDDir(name) {
				res.Tolerated = append(res.Tolerated, name)
				continue
			}
			// H2: dir del session-uuid → subagentes del mismo harness; su
			// ausencia es DATO (H6e): un dir sin subagents/ no es error.
			subDir := filepath.Join(root, name, "subagents")
			subEntries, serr := os.ReadDir(subDir)
			if serr != nil {
				continue
			}
			var subNames []string
			for _, se := range subEntries {
				if se.IsDir() {
					continue
				}
				sn := se.Name()
				if !strings.HasPrefix(sn, "agent-") || !strings.HasSuffix(sn, ".jsonl") {
					res.Tolerated = append(res.Tolerated, name+"/subagents/"+sn)
					continue
				}
				subNames = append(subNames, sn)
			}
			sort.Strings(subNames)
			for _, sn := range subNames {
				agentID := strings.TrimSuffix(strings.TrimPrefix(sn, "agent-"), ".jsonl")
				sources = append(sources, jsonlSource{
					rel:       name + "/subagents/" + sn,
					abs:       filepath.Join(subDir, sn),
					native:    agentID,
					sidechain: true,
				})
			}
			continue
		}
		// Archivo de sesión raíz (isSidechain false — H2: las builds 2.1.x no
		// intercalan sidechains en el archivo principal). id-nativo = uuid
		// (sin extensión); el cursor/agent_id es por ARCHIVO, jamás por slug
		// (H4).
		sources = append(sources, jsonlSource{
			rel:    name,
			abs:    filepath.Join(root, name),
			native: strings.TrimSuffix(name, ".jsonl"),
		})
	}
	return sources
}

// RelsWithRoots returns the rels plus the ROOT session of every reported
// subagent: the parent → child link (H2) comes from the root's accumulated
// state, and the root file is not necessarily the file that changed.
//
// The daemon uses it to load the cursors and the states of EXACTLY the
// sources the event path scans (not every source of the target dir).
func RelsWithRoots(rels []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(rels))
	add := func(rel string) {
		if rel == "" {
			return
		}
		if _, dup := seen[rel]; dup {
			return
		}
		seen[rel] = struct{}{}
		out = append(out, rel)
	}
	for _, rel := range rels {
		add(rel)
		// H2: the root session of a subagent transcript.
		if i := strings.Index(rel, "/subagents/"); i > 0 {
			add(rel[:i] + ".jsonl")
		}
	}
	sort.Strings(out)
	return out
}

// sourcesFromRels builds the sources of the rels reported by the watcher
// (EVENT path). The H6d filter still applies (only uuid-named transcripts
// are sources); a rel that does not match is ignored (the watcher may
// report a file that is not a transcript).
func sourcesFromRels(root string, rels []string) []jsonlSource {
	var out []jsonlSource
	for _, rel := range RelsWithRoots(rels) {
		if so, ok := sourceFromRel(root, rel); ok {
			out = append(out, so)
		}
	}
	return out
}

// sourceFromRel builds one source from its rel (slash) inside the target
// dir, applying the H6d filter (uuid-named transcripts only).
func sourceFromRel(root, rel string) (jsonlSource, bool) {
	parts := strings.Split(rel, "/")
	switch len(parts) {
	case 1:
		name := parts[0]
		if !isUUIDFile(name) {
			return jsonlSource{}, false
		}
		return jsonlSource{
			rel:    name,
			abs:    filepath.Join(root, name),
			native: strings.TrimSuffix(name, ".jsonl"),
		}, true
	case 3:
		if parts[1] != "subagents" || !isUUIDDir(parts[0]) {
			return jsonlSource{}, false
		}
		name := parts[2]
		if !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".jsonl") {
			return jsonlSource{}, false
		}
		return jsonlSource{
			rel:       rel,
			abs:       filepath.Join(root, filepath.FromSlash(rel)),
			native:    strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl"),
			sidechain: true,
		}, true
	}
	return jsonlSource{}, false
}

// Scan ejecuta un ciclo de extracción sobre el root dado (un dir de proyecto
// con slug, que contiene `<session-uuid>.jsonl` y opcionalmente
// `<session-uuid>/subagents/agent-<agentId>.jsonl`, §3.3). red es OBLIGATORIO
// (§6.2: nada sale del extractor sin pasar por redact). now fija el "ahora"
// de la derivación de estados (fixtures con now congelado: deterministas).
//
// Los errores NO abortan el contrato: un dir ilegible produce un resultado
// con SourceUnreadable y las líneas corruptas son ParseErrors D1 — la
// honestidad del UNKNOWN (ADR-0008, §1.5).
func (s *JSONLScan) Scan(root string, now time.Time, red *redact.Redactor, opts JSONLScanOptions) (*JSONLScanResult, error) {
	if red == nil {
		return nil, fmt.Errorf("parse: redactor obligatorio (§6.2: todo pasa por redact)")
	}
	res := &JSONLScanResult{
		Root:    root,
		Cursors: map[string]int64{},
		States:  map[string]*JSONLSourceState{},
		Inodes:  map[string]string{},
	}

	// 1) Listado del dir del slug (H6d: non-transcripts tolerados sin alarmar).
	//
	// EVENT path (opts.Only): the sources are the ones the watcher reported
	// — the directory listing is NOT read (the watcher already knows which
	// file changed; listing + stat'ing every file of the dir on every event
	// was the storm amplification, §9.4 budget).
	var sources []jsonlSource
	if len(opts.Only) > 0 {
		sources = sourcesFromRels(root, opts.Only)
	} else {
		sources = s.enumerate(root, res)
	}

	// 2) Streaming por offset por fuente (R13a); shape observado (A1).
	shapes := map[string]map[string]struct{}{}
	fileResults := map[string]*JSONLFileResult{}
	var totalParsed, totalUnknown int
	// Los estados pedidos en esta pasada (el callback puede llamarse dos
	// veces por la misma rel: la fusión y el vínculo padre→hijo).
	asked := map[string]*JSONLSourceState{}
	priorOf := func(rel string) *JSONLSourceState {
		if opts.States == nil {
			return nil
		}
		if st, ok := asked[rel]; ok {
			return st
		}
		st := opts.States(rel)
		asked[rel] = st
		return st
	}
	hasSidechain := false
	for _, so := range sources {
		if so.sidechain {
			hasSidechain = true
		}
		start := int64(0)
		if opts.Cursors != nil {
			if c, ok := opts.Cursors[so.rel]; ok {
				start = c
			}
		}
		st, fr := s.processFile(so, start, shapes)
		if fr.Gone {
			// The source vanished between the event and the scan (transcript
			// rotation): it is GONE, not unreadable — no cursor, no sample.
			// The reconciliation forgets the vanished sources (D9).
			continue
		}
		fileResults[so.rel] = fr
		totalParsed += fr.parsed
		totalUnknown += fr.UnknownLines

		// 3) Fusión con el estado acumulado (H1 entre pasadas). Un archivo
		// reescrito por debajo del cursor reinicia el estado (resetState).
		//
		// El estado acumulado se pide SOLO cuando hace falta:
		//   - la fuente se MUESTREA (sus attrs llevan los acumulados): el
		//     ciclo periódico muestrea todas (§6.1), el event path solo
		//     las que cambiaron;
		//   - la fuente produjo datos NUEVOS (la fusión, H1).
		// Una fuente sin datos nuevos conserva su estado intacto: pedirlo
		// costaba una consulta a la base por fuente y la fusión copiaba
		// todo el mapa de usage — el coste dominante de la tormenta
		// (§9.4).
		var merged *JSONLSourceState
		switch {
		case fr.resetState:
			merged = st
		case fr.NoNewData || fr.parsed == 0:
			// Nothing new was parsed: the accumulated state (H1) did NOT
			// change — reuse the caller's state WITHOUT copying it (the
			// copy is one map entry per message.id). The state is NOT
			// mutated in place: the daemon does not re-ingest an unchanged
			// source.
			//
			// The periodic cycle samples EVERY source (§6.1): its sample
			// carries the accumulated values, so the state is needed. The
			// event path samples only the CHANGED sources: this one is not
			// sampled, so its state is NOT asked for (a DB query per source
			// was the dominant cost of the storm, §9.4).
			if !opts.OnlyChanged {
				if prior := priorOf(so.rel); prior != nil {
					merged = prior
				} else {
					merged = st
				}
			} else {
				merged = st
			}
		default:
			if prior := priorOf(so.rel); prior != nil {
				merged = mergeStates(prior, st)
				res.StatesCloned++
			} else {
				merged = st
			}
		}
		res.States[so.rel] = merged
		if fr.NoNewData {
			res.FilesSkipped++
		}
		res.Cursors[so.rel] = fr.Offset
		res.Inodes[so.rel] = fr.Inode
	}

	// 4) Hash del schema observado (A1) + drift/unverified.
	res.SchemaHash = schemaHashJSONL(shapes)
	res.ParsedLines = totalParsed
	_, res.SchemaKnown = opts.KnownSchemaHashes[res.SchemaHash]
	if totalParsed > 0 {
		res.UnknownRatio = float64(totalUnknown) / float64(totalParsed)
	}
	switch {
	case res.UnknownRatio > jsonlUnknownRatioThreshold:
		res.SchemaIssue = model.ReasonSchemaDrift // §9.5: tasa de líneas no reconocidas sobre umbral
	case !res.SchemaKnown:
		// A1: hash sin fixture conocido — también cuando no se registró
		// ningún hash (nil = nada verificado → schema_unverified; NOTA
		// DOCUMENTAL ORD v1.3: así lo reportará doctor hasta captura real).
		res.SchemaIssue = model.ReasonSchemaUnverified
	}

	// 5) Vínculo padre→subagente (H2): toolUseResult.agentId del PADRE →
	// parent_agent_id del subagente (solo con enlace VERIFICADO; parent
	// colgante → vacío, como D6/X2).
	spawnedBy := map[string]string{} // agentId sembrado → agent_id de la raíz
	for _, so := range sources {
		if so.sidechain {
			continue
		}
		st := res.States[so.rel]
		if hasSidechain && (st == nil || len(st.SpawnedAgents) == 0) {
			// The root session did not change in this pass: the agents it
			// spawned live in its ACCUMULATED state (H1) — ask for it. Only
			// when the pass includes a subagent: otherwise the link is not
			// needed and asking would cost a DB query per source (the
			// storm, §9.4).
			st = priorOf(so.rel)
		}
		if st != nil {
			rootAgent := agentIDJSONL(s.manifest.Harness, nativeJSONL(so))
			for spawned := range st.SpawnedAgents {
				if _, dup := spawnedBy[spawned]; !dup {
					spawnedBy[spawned] = rootAgent
				}
			}
		}
	}

	// 6) Muestras + registros de agents (orden determinista por fuente).
	rels := make([]string, 0, len(fileResults))
	for rel := range fileResults {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	byRel := map[string]jsonlSource{}
	for _, so := range sources {
		byRel[so.rel] = so
	}
	nowMs := now.UnixMilli()
	for _, rel := range rels {
		so := byRel[rel]
		fr := fileResults[rel]
		st := res.States[rel]
		agentID := agentIDJSONL(s.manifest.Harness, nativeJSONL(so))
		fr.AgentID = agentID
		fr.SessionID = so.native
		fr.Sidechain = so.sidechain
		parent := ""
		if so.sidechain {
			if pid, ok := spawnedBy[so.native]; ok {
				parent = pid
			}
		}
		fr.ParentAgentID = parent
		fr.SpawnedAgents = sortedSet(st.SpawnedAgents)
		// Changed: the source produced NEW data in this pass (at least one
		// complete JSON line, or the file was rewritten under the cursor).
		fr.Changed = fr.parsed > 0 || fr.resetState
		// res.Files keeps ONE entry per source discovered (R13a: cursor por
		// fuente) — the parser reports what it saw, not what it wrote.
		res.Files = append(res.Files, *fr)
		// Event path (OnlyChanged): a source whose data did NOT change (an
		// append that is not a complete line yet, a file nobody touched) does
		// NOT get a sample — its accumulated values are identical, and one
		// row per source was the dominant cost of the daemon under a storm
		// (§9.4). The periodic cycle still emits one sample per session
		// (§6.1).
		if opts.OnlyChanged && !fr.Changed {
			continue
		}
		fields := s.sourceFields(st, so.sidechain, so.native)
		redacted := red.Redact(fields)
		sample, agent, err := s.assemble(st, fr, res, nowMs, agentID, parent, redacted)
		if err != nil {
			return nil, err
		}
		res.Samples = append(res.Samples, sample)
		res.Agents = append(res.Agents, agent)
	}
	return res, nil
}

// sourceFields produce el mapa de campos (pre-redact) de la fuente: SOLO
// claves de la allowlist del manifiesto (§6.2 capa 1) — el contenido jamás
// está aquí (message.content/toolUseResult.stdout nunca se extraen). Las
// métricas de usage son los valores DEDUPADOS acumulados (H1).
func (s *JSONLScan) sourceFields(st *JSONLSourceState, sidechain bool, native string) map[string]any {
	f := map[string]any{
		"isSidechain": sidechain,
	}
	if st.SessionID != "" {
		f["sessionId"] = st.SessionID // sessionId nativo (raíz: uuid del archivo; subagente: el de la raíz, fuente verificada)
	} else {
		f["sessionId"] = native // id-nativo (raíz: session-uuid; subagente: agentId, H2)
	}
	if st.LastTimestamp != "" {
		f["timestamp"] = st.LastTimestamp // ISO 8601 con ms y Z (H3)
	}
	if st.Version != "" {
		f["version"] = st.Version // del CLI que escribió la línea (insumo de drift)
	}
	if sidechain {
		f["agentId"] = native // agentId = nombre de archivo (H2)
	}
	if st.Model != "" {
		f["message.model"] = st.Model // H3: el modelo NO es top-level
	}
	if len(st.Usage) > 0 {
		u := sumUsage(st.Usage) // H1: un valor por message.id (último gana)
		f["message.usage.input_tokens"] = u.InputTokens
		f["message.usage.output_tokens"] = u.OutputTokens
		f["message.usage.cache_read_input_tokens"] = u.CacheReadTokens
		f["message.usage.cache_creation_input_tokens"] = u.CacheCreationTokens
	}
	if st.CWD != "" {
		f["cwd"] = st.CWD // H4: insumo del hash — redact lo convierte a cwd_hash
	}
	return f
}

// assemble construye la muestra (§1.5/§5) y el registro de agents (§5) desde
// la salida YA redactada (todo pasa por redact, §6.2). Los attrs llevan
// SOLO métricas: valores redactados + contadores DERIVADOS por el parser
// (turns/tool_calls/unknown_lines/parse_errors/schema_hash) — enteros y
// enums, jamás contenido (§5, tope 8 KB verificado por Validate).
func (s *JSONLScan) assemble(st *JSONLSourceState, fr *JSONLFileResult, res *JSONLScanResult, nowMs int64, agentID, parent string, redacted map[string]any) (model.Sample, AgentRecord, error) {
	sample := model.Sample{
		AgentID: agentID,
		Ts:      nowMs,
		// Confidence: los tokens/modelo se leen DIRECTAMENTE del transcript
		// (valores medidos de la fuente; el costo es otra cosa — cost_source:
		// none, H3).
		Confidence: model.ConfidenceMeasured,
		Attrs:      map[string]any{},
	}
	// Estado (§1.5): el schema issue decide PRIMERO (honestidad — el estado
	// derivado NO se inventa cuando el shape no es confiable); si no, la vida
	// se deriva de los timestamps de las líneas (H5: sin registro terminal;
	// "terminado" = mtime, que llega del watcher en el paso 4). El par
	// EstadoConMotivo hace imposible un estado no-OK sin motivo.
	var par model.EstadoConMotivo
	switch {
	case fr.Unreadable:
		par = model.UnknownMotivado(model.ReasonSourceUnreadable)
	case res.SchemaIssue != "":
		par = model.UnknownMotivado(res.SchemaIssue)
	case st.LastSeenMS > 0 && nowMs-st.LastSeenMS <= s.th.ActiveAfter.Milliseconds():
		par = model.OKMotivado("actividad_reciente")
	default:
		// Sesión sin actividad dentro del umbral: reposo legítimo (§1.5 OK:
		// "sin actividad esperada: el agente terminó su turno").
		par = model.OKMotivado("historica")
	}
	sample.Aplicar(par)
	if v, ok := redacted["message.model"].(string); ok {
		sample.Model = v
	}
	in := numOfFlat(redacted, "message.usage.input_tokens")
	out := numOfFlat(redacted, "message.usage.output_tokens")
	if in != 0 || out != 0 {
		total := in + out // tokens de la muestra = in+out DEDUPADOS (H1)
		sample.Tokens = &total
	}
	// attrs = métricas de allow (normalizadas) + contadores derivados.
	attrs := sample.Attrs
	if in != 0 || out != 0 {
		attrs["tokens_input"] = in
		attrs["tokens_output"] = out
	}
	if cr := numOfFlat(redacted, "message.usage.cache_read_input_tokens"); cr != 0 {
		attrs["tokens_cache_read"] = cr
	}
	if cc := numOfFlat(redacted, "message.usage.cache_creation_input_tokens"); cc != 0 {
		attrs["tokens_cache_creation"] = cc
	}
	if v, ok := redacted["timestamp"].(string); ok {
		attrs["last_timestamp"] = v
	}
	if v, ok := redacted["version"].(string); ok {
		attrs["version"] = v
	}
	if b, ok := redacted["isSidechain"].(bool); ok {
		attrs["is_sidechain"] = b // H2
	}
	if v, ok := redacted["sessionId"].(string); ok {
		attrs["session_id"] = v
	}
	attrs["turns"] = len(st.Usage)     // turnos API dedupados (H1)
	attrs["tool_calls"] = st.ToolCalls // SOLO conteo (§6.2)
	attrs["unknown_lines"] = fr.UnknownLines
	attrs["parse_errors"] = len(fr.ParseErrors)
	attrs["schema_hash"] = res.SchemaHash
	if parent != "" {
		attrs["parent_agent_id"] = parent // H2/D6: vínculo verificado
	}
	if err := sample.Validate(); err != nil {
		return model.Sample{}, AgentRecord{}, fmt.Errorf("parse: muestra de %s viola el contrato: %w", agentID, err)
	}
	agent := AgentRecord{
		AgentID:       agentID,
		Harness:       s.manifest.Harness,
		Version:       st.Version,                  // del CLI que escribió la línea (H3)
		ProjectHash:   strOf(redacted, "cwd_hash"), // H4: HMAC del CWD — jamás cwd ni slug en claro
		ParentAgentID: parent,                      // H2/D6: vacío = raíz o sin enlace verificado
		FirstSeen:     st.FirstSeenMS,              // el resume reabre el mismo archivo (H5)
		LastSeen:      st.LastSeenMS,
	}
	return sample, agent, nil
}

// processFile procesa UNA fuente en streaming por offset (R13a) desde start,
// acumula el estado de la pasada y el shape observado global (A1).
//
// UNA sola apertura por fuente: el mismo handle da el tamaño (fstat), el
// file-id (el del SO, sin una segunda apertura) y el contenido. Antes eran
// hasta cinco syscalls por fuente (existencia + tamaño + file-id + apertura
// de lectura): bajo una tormenta de eventos (50 eventos/s) el coste por
// fuente era el dominante del daemon (§9.4).
func (s *JSONLScan) processFile(so jsonlSource, start int64, shapes map[string]map[string]struct{}) (*JSONLSourceState, *JSONLFileResult) {
	fr := &JSONLFileResult{Fuente: so.rel}
	st := &JSONLSourceState{Fuente: so.rel, Usage: map[string]JSONLUsage{}, SpawnedAgents: map[string]struct{}{}}

	f, oerr := os.Open(so.abs) // SOLO lectura; jamás escritura en el árbol del harness
	if oerr != nil {
		if os.IsNotExist(oerr) {
			// La fuente desapareció (rotación del transcript): está GONE,
			// no ilegible — no hay nada que parsear, ni cursor, ni
			// muestra. La reconciliación la olvida (D9).
			fr.Gone = true
			return st, fr
		}
		fr.Unreadable = true
		fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error en fuente %s: %s", so.rel, readErrCause(oerr)))
		fr.Offset = start // nada leído: la próxima pasada reintenta desde aquí
		return st, fr
	}
	fi, serr := f.Stat()
	if serr != nil {
		f.Close()
		fr.Unreadable = true
		fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error en fuente %s: %s", so.rel, readErrCause(serr)))
		fr.Offset = start
		return st, fr
	}
	fr.Inode = fileIDOf(f, fi)
	size := fi.Size()
	// Guarda de reescritura: el archivo encogió por DEBAJO del cursor
	// (truncado/rotado) → re-parse completo desde 0 con estado fresco (el
	// estado dedup anterior ya no aplica a un archivo reescrito; el
	// file-id/inodo del paso 4 detecta además el cambio de archivo).
	if start > size {
		start = 0
		fr.resetState = true
	}

	// Budget fast path (§9.4): the source has NO bytes beyond the cursor —
	// there is nothing to parse. The file IS open (an unreadable source
	// must be reported as UNKNOWN source_unreadable, §1.5) but neither the
	// line reader nor its 64 KB buffer is created: in an event storm the
	// daemon re-scans the whole slug dir while only one file changed, so
	// opening + buffering the untouched ones was pure amplification (the
	// dominant cost of the storm scenario).
	if start == size {
		f.Close()
		fr.NoNewData = true
		fr.Offset = start
		return st, fr
	}

	lr, err := newLineReader(f, start, size-start)
	if err != nil {
		f.Close()
		fr.Unreadable = true
		fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error en fuente %s: %s", so.rel, readErrCause(err)))
		fr.Offset = start // nada leído: la próxima pasada reintenta desde aquí
		return st, fr
	}
	defer lr.close()

	var passToolCalls int
	passSpawned := map[string]struct{}{}
	offset := start
	for {
		ch, rerr := lr.next()
		if rerr != nil {
			if rerr != io.EOF {
				// Error de lectura a mitad de archivo (no EOF): fuente
				// parcialmente ilegible → UNKNOWN source_unreadable (§1.5),
				// lo leído no se reporta como confiable.
				fr.Unreadable = true
				fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error en fuente %s: %s", so.rel, readErrCause(rerr)))
			}
			break
		}
		offset = ch.End
		if len(strings.TrimSpace(string(ch.Raw))) == 0 {
			continue // línea vacía: no cuenta ni infla
		}
		var obj map[string]any
		jerr := json.Unmarshal(ch.Raw, &obj)
		if jerr != nil {
			if !ch.Complete {
				// R13d: última línea truncada (append concurrente) → se
				// descarta y el cursor vuelve al INICIO de la línea para
				// re-parsearla en la próxima pasada. Silencioso: no es dato
				// corrupto, es un append a medias.
				fr.Truncated = true
				offset = ch.Start
				break
			}
			// D1 (§6.2): ParseError con offset + hash del elemento, JAMÁS la
			// línea cruda (vía habitual de fuga de contenido a logs).
			pe := redact.NewParseError(ch.Start, ch.Raw, jerr)
			fr.ParseErrors = append(fr.ParseErrors, pe.Error())
			continue
		}
		fr.parsed++
		recordShape(shapes, obj)

		// Tipo de entrada (H5): user/assistant/system estructurales (fuente
		// verificada); known_discarded bookkeeping NO infla; desconocidos
		// cuentan (insumo de schema_drift).
		ty, _ := obj["type"].(string)
		switch {
		case ty == "user" || ty == "assistant" || ty == "system":
		case containsStr(s.params.KnownDiscarded, ty):
			// bookkeeping conocido-pero-descartado (H5): sin métricas
		default:
			fr.UnknownLines++
		}

		// Contexto (todas las líneas): solo claves de allow (§6.2).
		if v, ok := obj["timestamp"].(string); ok && v != "" {
			st.LastTimestamp = v
			if ms, perr := parseTimestamp(v); perr == nil {
				if st.FirstSeenMS == 0 || ms < st.FirstSeenMS {
					st.FirstSeenMS = ms
				}
				if ms > st.LastSeenMS {
					st.LastSeenMS = ms
				}
			}
		}
		if v, ok := obj["sessionId"].(string); ok && v != "" {
			st.SessionID = v
		}
		if v, ok := obj["version"].(string); ok && v != "" {
			st.Version = v // del CLI que escribió la línea (H3, insumo de drift)
		}
		if v, ok := obj["cwd"].(string); ok && v != "" {
			st.CWD = v // insumo del hash H4: jamás persistido en claro
		}

		// H2: spawn del padre (toolUseResult.agentId — el vínculo
		// VERIFICADO; sourceToolAssistantUUID NO es el puntero). En las
		// líneas de subagente, sessionId es el de la RAÍZ (fuente
		// verificada) y agentId = nombre de archivo (native, ya resuelto).
		if !so.sidechain {
			if tr, ok := obj["toolUseResult"].(map[string]any); ok {
				if aid, ok := tr["agentId"].(string); ok && aid != "" {
					passSpawned[aid] = struct{}{}
				}
			}
		}

		// H3: message.model con candidatas (C1) — último no-vacío.
		if mv := firstCandidateString(obj, s.params.AssistantModel); mv != "" {
			st.Model = mv
		}
		// H1: usage dedup por dedup_key — ÚLTIMO VALOR GANA.
		if uo := firstCandidateMap(obj, s.params.AssistantUsage); uo != nil {
			u := JSONLUsage{
				InputTokens:         asInt64(uo["input_tokens"]),
				OutputTokens:        asInt64(uo["output_tokens"]),
				CacheReadTokens:     asInt64(uo["cache_read_input_tokens"]),
				CacheCreationTokens: asInt64(uo["cache_creation_input_tokens"]),
			}
			key := ""
			if kv := jsonlPathGet(obj, s.params.DedupKey); kv != nil {
				key, _ = kv.(string)
			}
			if key == "" {
				// Sin message.id (builds viejas [A VERIFICAR]): la línea es
				// su propio grupo — jamás dedup entre turnos distintos.
				key = fmt.Sprintf("#offset:%d", ch.Start)
			}
			st.Usage[key] = u
		}
		// Conteo de tool_use (SOLO conteo: el contenido jamás se extrae, §6.2).
		passToolCalls += countToolUse(obj)
	}
	fr.Offset = offset
	for aid := range passSpawned {
		st.SpawnedAgents[aid] = struct{}{}
	}
	st.ToolCalls = passToolCalls
	return st, fr
}

// readErrCause clasifica un error de apertura SIN exponer la ruta (los
// errores de os.Open incluyen la ruta absoluta en claro: C4/H4 prohíben el
// slug en ningún log — la causa queda genérica y la posición, en rel).
func readErrCause(err error) string {
	switch {
	case os.IsNotExist(err):
		return "transcript ausente"
	case os.IsPermission(err):
		return "permisos de lectura denegados"
	default:
		return "transcript ilegible"
	}
}

// --- Shape observado (A1) ---

// recordShape aplan las claves de la línea (profundidad jsonlShapeDepth,
// arrays sin descender) y las registra por tipo de entrada.
func recordShape(shapes map[string]map[string]struct{}, obj map[string]any) {
	ty, _ := obj["type"].(string)
	set := shapes[ty]
	if set == nil {
		set = map[string]struct{}{}
		shapes[ty] = set
	}
	flattenKeys(obj, "", 1, set)
}

func flattenKeys(obj map[string]any, prefix string, depth int, out map[string]struct{}) {
	for k, v := range obj {
		name := k
		if prefix != "" {
			name = prefix + "." + k
		}
		out[name] = struct{}{}
		if m, ok := v.(map[string]any); ok && depth < jsonlShapeDepth {
			flattenKeys(m, name, depth+1, out)
		}
	}
}

// schemaHashJSONL: SHA-256 del shape observado (tipo → claves aplanadas
// ordenadas) — el criterio que REEMPLAZA a `versions` (C1/A1).
func schemaHashJSONL(shapes map[string]map[string]struct{}) string {
	types := make([]string, 0, len(shapes))
	for t := range shapes {
		types = append(types, t)
	}
	sort.Strings(types)
	var b strings.Builder
	for _, t := range types {
		b.WriteString(t)
		b.WriteString("\x00")
		keys := make([]string, 0, len(shapes[t]))
		for k := range shapes[t] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(k)
			b.WriteString("\x01")
		}
		b.WriteString("\x02")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// --- Navegación de claves (rutas dotted con candidatas, C1/H3) ---

// jsonlPathGet baja por una ruta "message.id" dentro del objeto de la línea.
func jsonlPathGet(obj map[string]any, path string) any {
	cur := any(obj)
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[seg]
		if !ok {
			return nil
		}
	}
	return cur
}

// firstCandidateMap devuelve el primer candidato que existe como objeto
// (C1: candidatas ORDENADAS por presencia; p. ej. [message.usage, usage]).
func firstCandidateMap(obj map[string]any, candidates []string) map[string]any {
	for _, path := range candidates {
		if v, ok := jsonlPathGet(obj, path).(map[string]any); ok {
			return v
		}
	}
	return nil
}

// firstCandidateString: primer candidato string no vacío (C1).
func firstCandidateString(obj map[string]any, candidates []string) string {
	for _, path := range candidates {
		if v, ok := jsonlPathGet(obj, path).(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// countToolUse cuenta los bloques type=tool_use del message.content del
// assistant (SOLO conteo — el contenido jamás se extrae, §6.2).
func countToolUse(obj map[string]any) int {
	msg, ok := obj["message"].(map[string]any)
	if !ok {
		return 0
	}
	blocks, ok := msg["content"].([]any)
	if !ok {
		return 0
	}
	n := 0
	for _, b := range blocks {
		if m, ok := b.(map[string]any); ok && m["type"] == "tool_use" {
			n++
		}
	}
	return n
}

// parseTimestamp parsea el ISO 8601 con ms y Z de las líneas (H3).
func parseTimestamp(v string) (int64, error) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return 0, err
	}
	return t.UnixMilli(), nil
}

// sortedSet ordena los elementos de un set (determinismo de goldens).
func sortedSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// numOfFlat lee un valor numérico de un mapa YA redactado con clave plana
// (dotted). Devuelve 0 si el campo no está.
func numOfFlat(m map[string]any, k string) int64 {
	return asInt64(m[k])
}
