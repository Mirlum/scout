package parse

// The jsonl_line_schema strategy (§3.1, v1.5; H1–H6 v1.3): JSONL transcripts of
// claude-code (`~/.claude/projects/<slug>/<session-uuid>.jsonl`), with:
//
//   (R13a) STREAMING parse by offset: the file is read incrementally from the
//          saved cursor; the whole file is NEVER loaded (lines of hundreds of
//          KB/MB with complete content are normal);
//   (R13)  per-line tolerance: an initial BOM and CRLF/LF without breaking
//          the offsets; the last truncated line (concurrent append) →
//          discarded and re-parsed in the next pass (the cursor goes to the
//          start of the line); a non-JSON line → ParseError with offset+hash,
//          NEVER the raw line (D1); a session with RESUME reopened (same uuid)
//          → the per-file cursor continues;
//   (H1)   CRITICAL deduplication of `usage` by `dedup_key` (message.id): one
//          API turn = N `assistant` lines with the SAME usage — adding them
//          naively multiplies by the number of blocks (an error of order of
//          magnitude); the extractor groups them and keeps the LAST value
//          seen. The dedup state is ACCUMULATED per source: a delta that
//          splits a turn between two passes still deduplicates correctly;
//   (H3)   the real field paths: `message.model`, `message.usage.*`
//          (input/output/cache_read/cache_creation) with ORDERED CANDIDATES
//          (C1); `cwd` only as an input of the project_hash (HMAC, H4 — NEVER
//          persisted in clear text); `agent_id` safe-source (C4: never the
//          slug);
//   (H2)   subagents `<session-uuid>/subagents/agent-<agentId>.jsonl`
//          (isSidechain: true) as additional sources of the same harness;
//          their absence is DATA, not an error; the parent→child link uses
//          `toolUseResult.agentId` (parent_agent_id);
//          `sourceToolAssistantUUID` is NOT the spawn pointer;
//   (H5)   no terminal record: "finished" = mtime (it comes from the watcher,
//          step 4); at the parser level the life is derived from the timestamps
//          of the lines; known bookkeeping types → they do NOT inflate
//          unknown_lines; truly unknown types → they count (an input of
//          schema_drift);
//   (H6d)  the non-transcript filter: only `*.jsonl` with a uuid name; the
//          other files of the slug dir are tolerated without alarming;
//   (A1)   SHA-256 of the observed SHAPE (keys flattened by entry type)
//          against the known fixtures → schema_unverified / schema_drift.
//
// The boundary is the same as sqlite_table_scan: the output is
// Sample/AgentRecord + cursor info (offset/uuid/file-id) — WITHOUT
// persistence (step 4, §12).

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

// AgentRecord is what step 4 will persist in agents (§5) — the same schema as
// sqlite_table_scan (historical name from M1.3).
type AgentRecord = SQLiteAgentRecord

// jsonlUnknownRatioThreshold (§9.5): the rate of unrecognized lines above
// this threshold → UNKNOWN schema_drift.
const jsonlUnknownRatioThreshold = 0.5

// jsonlShapeDepth: max depth of the key flattening for the observed shape
// (message.usage.input_tokens stays at depth 3).
const jsonlShapeDepth = 4

// jsonlSubagentsPattern: the ONLY supported extra_paths pattern (H2,
// claude-code).
var jsonlSubagentsPattern = regexp.MustCompile(`^<session-uuid>/subagents/agent-<agentId>\.jsonl$`)

// jsonlUUIDCore: the uuid core (36 chars, dashes in the canonical positions).
// The H6d filter: the transcripts are `<uuid>.jsonl` and the subagent dirs
// `<uuid>/`; any other name of the slug dir is TOLERATED without alarming.
var jsonlUUIDCore = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isUUIDFile(name string) bool {
	return strings.HasSuffix(name, ".jsonl") && jsonlUUIDCore.MatchString(strings.TrimSuffix(name, ".jsonl"))
}

func isUUIDDir(name string) bool { return jsonlUUIDCore.MatchString(name) }

// JSONLUsage is the FOUR integer counters of usage (H3, §2.1):
// input_tokens, output_tokens, cache_read_input_tokens,
// cache_creation_input_tokens.
type JSONLUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
}

// Add sums ALREADY-DEDUPED usages (H1: raw lines of the same message.id are
// never summed — only one value per id).
func (u JSONLUsage) Add(o JSONLUsage) JSONLUsage {
	return JSONLUsage{
		InputTokens:         u.InputTokens + o.InputTokens,
		OutputTokens:        u.OutputTokens + o.OutputTokens,
		CacheReadTokens:     u.CacheReadTokens + o.CacheReadTokens,
		CacheCreationTokens: u.CacheCreationTokens + o.CacheCreationTokens,
	}
}

// JSONLSourceState is the dedup state accumulated for ONE source (file)
// across passes (H1 across deltas: an API turn split between two passes
// still dedups correctly). Step 4 persists it next to the cursor — the
// parser does NOT persist (same boundary as opencode).
//
// State growth (v1.5, §9.4 budget): `Usage` retains ~100 B/turn/source
// WITHOUT eviction in the parser — the price of accumulated totals in
// sessions with resume (H5), where one transcript spans days or thousands
// of turns and every id must keep deduping (the last value per message.id
// wins). The cap/compaction policy lives in the step 4 wiring
// (internal/aggregate, the package's DECISION): per-SOURCE cap (512, FIFO
// consolidation into `__consolidated__` — totals stay EXACT), Store-scale
// GLOBAL cap (config aggregate.dedup_state_total_cap: least recently
// active sources are consolidated first — the persisted state does NOT
// need the full history per source, only recent entries + totals, because
// the accumulators feeding the deltas derive from the last persisted
// sample, §6.1/C5) and map REBUILD after each consolidation (eviction
// does not return a Go map's buckets: the dominant resident factor at
// scale). With those bounds the state stays bounded no matter how the
// host grows; the parser only produces the state.
type JSONLSourceState struct {
	Fuente string `json:"fuente"` // relative path to the root (uuid name; no slug nor cwd, C4/H4)
	// Usage: dedup by message.id (H1) — LAST value seen per id, accumulated.
	Usage map[string]JSONLUsage `json:"usage"`
	// FirstSeenMS/LastSeenMS: line timestamps (epoch ms); a resume REOPENS
	// the same file (H5): the range can span days.
	FirstSeenMS   int64  `json:"first_seen_ms"`
	LastSeenMS    int64  `json:"last_seen_ms"`
	LastTimestamp string `json:"last_timestamp,omitempty"` // raw ISO 8601 of the last line with a timestamp
	Model         string `json:"model,omitempty"`
	Version       string `json:"version,omitempty"` // of the CLI that wrote the line — drift input (H3)
	CWD           string `json:"cwd,omitempty"`     // hash input (H4): never persisted in clear (travels only through redact)
	SessionID     string `json:"session_id,omitempty"`
	// SpawnedAgents: agentIds seeded by THIS source (toolUseResult.agentId —
	// the VERIFIED parent→subagent link, H2; sourceToolAssistantUUID is not).
	SpawnedAgents map[string]struct{} `json:"spawned_agents,omitempty"`
	ToolCalls     int                 `json:"tool_calls"` // tool_use blocks (COUNT only, never content)
}

// cloneState copies the state (the caller's state is never mutated in place).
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

// mergeStates merges the new pass over the previously accumulated state
// (H1: the last value of each message.id wins, within and across passes).
func mergeStates(prior, pass *JSONLSourceState) *JSONLSourceState {
	if prior == nil {
		return cloneState(pass)
	}
	out := cloneState(prior)
	if pass == nil {
		return out
	}
	for k, v := range pass.Usage {
		out.Usage[k] = v // LAST VALUE WINS (H1)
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

// sumUsage sums the DEDUPED values (H1): one value per message.id.
func sumUsage(usage map[string]JSONLUsage) JSONLUsage {
	var total JSONLUsage
	for _, u := range usage {
		total = total.Add(u)
	}
	return total
}

// JSONLScanParams are the manifest params (§3.3 v1.5) decoded.
type JSONLScanParams struct {
	Glob           string   // "*.jsonl" (H6d)
	DedupKey       string   // "message.id" (H1)
	UsageAt        string   // "message.usage" (H3)
	AssistantModel []string // C1 candidates (e.g. [message.model])
	AssistantUsage []string // C1 candidates (e.g. [message.usage, usage])
	UserKind       string   // "doble-semantica" (H5)
	KnownDiscarded []string // bookkeeping types that do NOT inflate unknown_lines (H5)
}

// JSONLScanOptions parametrize an individual Scan.
type JSONLScanOptions struct {
	// Cursors: safe-source → offset of the previous pass (R13a). nil =
	// first pass (offset 0). A resume REOPENS the same file (H5): the
	// cursor continues; a file rewritten under the cursor → full re-parse
	// from 0 with fresh state.
	Cursors map[string]int64
	// States: dedup state accumulated per source (H1 across passes). nil =
	// first pass.
	//
	// It is a CALLBACK, not a map: the parser asks for the state ONLY of
	// the sources it needs (the ones it samples or merges). Loading a state
	// costs the caller a DB query, and under an event storm the sources
	// whose bytes did NOT change are the majority: asking for all of them
	// was the dominant cost of the daemon (§9.4). The callback MUST be
	// idempotent (it may be called more than once per same rel).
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
	// KnownSchemaHashes: known fixture hashes (schema_observations,
	// A1/§9.5). nil = nothing verified yet → schema_unverified. DOCUMENTAL
	// NOTE (ORD v1.3): with documentary fixtures the real wiring passes
	// ONLY real-capture hashes → `doctor` reports schema_unverified until
	// claude-code is captured (§9.3 honest note).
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

// JSONLFileResult is the per-source (file) result: cursor + counters.
type JSONLFileResult struct {
	Fuente        string   // relative path to the root (uuid name; no slug nor cwd — C4/H4)
	SessionID     string   // native id: session-uuid (root) or agentId (subagent)
	Sidechain     bool     // H2: isSidechain true in subagents/
	AgentID       string   // '<harness>:<safe-source>:<native-id>' (C4)
	ParentAgentID string   // resolved via the PARENT's toolUseResult.agentId (H2); empty = root or no verified link
	Offset        int64    // final cursor: offset of the next byte to read (R13a)
	Inode         string   // OS file-id (Windows: native NTFS file-id via GetFileInformationByHandle — [TO VERIFY] closed in step 4, a9dfc1b/ffb752b)
	Truncated     bool     // last truncated line discarded (R13d): re-parse on the next pass
	UnknownLines  int      // undeclared types (schema_drift input, H5)
	ParseErrors   []string // safe D1 errors (offset+hash; never the raw line)
	SpawnedAgents []string // agentIds seeded by this source (sorted; deterministic)
	Unreadable    bool     // the source could not be opened → UNKNOWN source_unreadable (§1.5)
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

	parsed     int  // valid JSON lines processed (for the drift ratio)
	resetState bool // file rewritten under the cursor → the previous state no longer applies
}

// JSONLScanResult is the result of a strategy Scan.
type JSONLScanResult struct {
	Root string
	// Schema (A1): hash of the observed shape vs known fixtures.
	SchemaHash   string
	SchemaKnown  bool
	SchemaIssue  model.StatusReason // "" | schema_drift | schema_unverified
	UnknownRatio float64
	Files        []JSONLFileResult
	Samples      []model.Sample
	Agents       []AgentRecord
	Cursors      map[string]int64             // safe-source → final offset (step 4)
	States       map[string]*JSONLSourceState // accumulated dedup state (H1) for step 4
	Tolerated    []string                     // tolerated non-transcripts without alarming (H6d)
	Inodes       map[string]string            // safe-source → file-id (step 4)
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
	// SourceUnreadable: the ROOT of the project dir is unreadable (§1.5).
	SourceUnreadable bool
	UnreadableDetail string // in-memory diagnostic; no sensitive paths
}

// JSONLScan is the strategy parameterized by a validated manifest.
type JSONLScan struct {
	manifest manifest.Manifest
	params   JSONLScanParams
	th       Thresholds
}

// NewJSONLScan builds the strategy from a validated manifest (§3.1).
// The manifest already passed the load rule (hard deny C3); here the params
// are decoded strictly and rules H1/H3/H4/H6d/H2 are re-verified.
func NewJSONLScan(m manifest.Manifest, th Thresholds) (*JSONLScan, error) {
	if m.Strategy != StrategyJSONLLineSchema {
		return nil, fmt.Errorf("parse: manifest %s with strategy %q is not jsonl_line_schema", m.Harness, m.Strategy)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("parse: invalid manifest %s: %w", m.Harness, err)
	}
	pb, err := yaml.Marshal(m.Params)
	if err != nil {
		return nil, fmt.Errorf("parse: params not serializable: %w", err)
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
		return nil, fmt.Errorf("parse: invalid jsonl_line_schema params: %w", err)
	}
	if raw.Glob != "*.jsonl" {
		return nil, fmt.Errorf("parse: glob %q — jsonl_line_schema requires uuid-named \"*.jsonl\" (H6d: non-transcripts tolerated)", raw.Glob)
	}
	if strings.TrimSpace(raw.DedupKey) == "" {
		return nil, fmt.Errorf("parse: params.dedup_key required (H1: dedup of usage by message.id)")
	}
	if strings.HasPrefix(raw.DedupKey, "$") || strings.Contains(raw.DedupKey, "[") {
		return nil, fmt.Errorf("parse: dedup_key %q out of vocabulary (dotted key path, e.g. message.id)", raw.DedupKey)
	}
	if strings.TrimSpace(raw.UsageAt) == "" {
		return nil, fmt.Errorf("parse: params.usage_at required (H3: usage is NOT top-level in claude-code)")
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
				return nil, fmt.Errorf("parse: entries.assistant requires model/usage candidates (C1/H3)")
			}
			for _, c := range append(append([]string{}, spec.Model...), spec.Usage...) {
				if strings.HasPrefix(c, "$") || strings.Contains(c, "[") {
					return nil, fmt.Errorf("parse: candidate %q out of vocabulary (dotted paths, C1)", c)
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
				return nil, fmt.Errorf("parse: unknown entries.user.kind %q (H5: doble-semantica prompt vs tool_result)", spec.Kind)
			}
			params.UserKind = spec.Kind
		case "known_discarded":
			var list []string
			if err := node.Decode(&list); err != nil {
				return nil, fmt.Errorf("parse: entries.known_discarded: %w", err)
			}
			params.KnownDiscarded = list
		default:
			return nil, fmt.Errorf("parse: unknown entry %q (declared: assistant, user, known_discarded — H5)", name)
		}
	}
	if !assistantSeen {
		return nil, fmt.Errorf("parse: entries.assistant required (H3: claude-code model/usage)")
	}
	foundUsageAt := false
	for _, c := range params.AssistantUsage {
		if c == params.UsageAt {
			foundUsageAt = true
		}
	}
	if !foundUsageAt {
		return nil, fmt.Errorf("parse: usage_at %q is not among the usage candidates %v (C1/H3)", params.UsageAt, params.AssistantUsage)
	}
	// H4 (defense in depth): the input of the project_hash is the cwd.
	if !containsStr(m.Hash, "cwd") {
		return nil, fmt.Errorf("parse: hash %v without \"cwd\" (H4: project_hash from the lines' CWD, NEVER from the slug)", m.Hash)
	}
	// Defense: if what is extracted is not in allow, redact would drop it
	// silently (§6.2) — the manifest must declare the critical H3 paths.
	for _, need := range []string{"message.model",
		"message.usage.input_tokens", "message.usage.output_tokens",
		"message.usage.cache_read_input_tokens", "message.usage.cache_creation_input_tokens"} {
		if !containsStr(m.Allow, need) {
			return nil, fmt.Errorf("parse: allow without %q — the H3 extraction would be dropped at the boundary (§6.2)", need)
		}
	}
	// H2: extra_paths with the subagents/ pattern (the ONLY supported one).
	for _, p := range m.ExtraPaths {
		if !jsonlSubagentsPattern.MatchString(p) {
			return nil, fmt.Errorf("parse: extra_paths %q — jsonl_line_schema supports ONLY %q (H2: claude-code subagents/)", p, jsonlSubagentsPattern.String())
		}
	}
	if th == (Thresholds{}) {
		th = DefaultThresholds()
	}
	return &JSONLScan{manifest: m, params: params, th: th}, nil
}

// strictEntryDecode decodes an entries YAML node, rejecting undeclared keys
// (strict validation §3.1).
func strictEntryDecode(name string, node yaml.Node, out any) error {
	var probe map[string]yaml.Node
	if err := node.Decode(&probe); err != nil {
		return fmt.Errorf("parse: entries.%s: %w", name, err)
	}
	for k := range probe {
		switch k {
		case "model", "usage", "kind":
		default:
			return fmt.Errorf("parse: entries.%s.%q not declared (strict validation §3.1)", name, k)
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

// jsonlSource is a source discovered in the slug dir.
type jsonlSource struct {
	rel       string // relative path to the root (safe-source, C4/H4)
	abs       string
	native    string // session-uuid (root) or agentId (subagent)
	sidechain bool
}

// agentIDJSONL builds the agent_id (identity contract v1, §5, Assignment 7/
// I1): 'harness:<native-id>'. The safe-source (hashed relative path, C4)
// stopped being part of the identity — it varied across OS/versions and
// duplicated agents; it lives on as DATA (cursors/dedup key). The native id
// of a subagent is '<session-uuid>/<agentId>' (nativeJSONL): agentId is NOT
// unique across sessions; the parent uuid is a NATIVE session identifier
// (canonical hex of the H2 layout), never a machine path.
func agentIDJSONL(harness, native string) string {
	return harness + ":" + native
}

// nativeJSONL composes the identity native id of ONE source: root =
// session-uuid; subagent = '<parent-session-uuid>/<agentId>' (I3). The
// parent uuid comes from the harness LAYOUT (H2: `<session-uuid>/subagents/…`)
// — the SAME uuid that verifies the parent's spawn link
// (toolUseResult.agentId). The subagent's line sessionId is NOT used: it may
// not match the dir after transcript copies/resumes (finding of the
// Assignment 7 test); the dir uuid is the NATIVE identifier of the parent
// session.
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
		res.UnreadableDetail = "unreadable project dir"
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
			// H6d: only uuid-named `*.jsonl`; the rest is TOLERATED without
			// alarming.
			res.Tolerated = append(res.Tolerated, name)
			continue
		}
		if de.IsDir() {
			if !isUUIDDir(name) {
				res.Tolerated = append(res.Tolerated, name)
				continue
			}
			// H2: session-uuid dir → subagents of the same harness; their
			// absence is DATA (H6e): a dir without subagents/ is not an
			// error.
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
		// Root session file (isSidechain false — H2: 2.1.x builds do not
		// interleave sidechains in the main file). native id = uuid
		// (without extension); the cursor/agent_id is per FILE, never per
		// slug (H4).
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

// Scan runs an extraction cycle over the given root (a project dir with a
// slug, containing `<session-uuid>.jsonl` and optionally
// `<session-uuid>/subagents/agent-<agentId>.jsonl`, §3.3). red is MANDATORY
// (§6.2: nothing leaves the extractor without passing through redact). now
// fixes "now" for state derivation (fixtures with frozen now: deterministic).
//
// Errors do NOT abort the contract: an unreadable dir produces a result
// with SourceUnreadable and corrupt lines are D1 ParseErrors — the honesty
// of UNKNOWN (ADR-0008, §1.5).
func (s *JSONLScan) Scan(root string, now time.Time, red *redact.Redactor, opts JSONLScanOptions) (*JSONLScanResult, error) {
	if red == nil {
		return nil, fmt.Errorf("parse: redactor mandatory (§6.2: everything goes through redact)")
	}
	res := &JSONLScanResult{
		Root:    root,
		Cursors: map[string]int64{},
		States:  map[string]*JSONLSourceState{},
		Inodes:  map[string]string{},
	}

	// 1) Listing of the slug dir (H6d: non-transcripts tolerated without
	// alarming).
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

	// 2) Per-source streaming by offset (R13a); observed shape (A1).
	shapes := map[string]map[string]struct{}{}
	fileResults := map[string]*JSONLFileResult{}
	var totalParsed, totalUnknown int
	// The states asked for in this pass (the callback may be called twice
	// for the same rel: the merge and the parent→child link).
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

		// 3) Merge with the accumulated state (H1 across passes). A file
		// rewritten under the cursor resets the state (resetState).
		//
		// The accumulated state is asked for ONLY when needed:
		//   - the source is SAMPLED (its attrs carry the accumulated
		//     values): the periodic cycle samples all (§6.1), the event
		//     path only the changed ones;
		//   - the source produced NEW data (the merge, H1).
		// A source with no new data keeps its state intact: asking for it
		// cost a DB query per source and the merge copied the whole usage
		// map — the dominant cost of the storm (§9.4).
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

	// 4) Hash of the observed schema (A1) + drift/unverified.
	res.SchemaHash = schemaHashJSONL(shapes)
	res.ParsedLines = totalParsed
	_, res.SchemaKnown = opts.KnownSchemaHashes[res.SchemaHash]
	if totalParsed > 0 {
		res.UnknownRatio = float64(totalUnknown) / float64(totalParsed)
	}
	// GATE OF THE STATE (v1.17, owner decision): the mechanical verification
	// decides — an unrecognized-line rate over the threshold = known breakage
	// = UNKNOWN schema_drift. An UNKNOWN hash NO LONGER gates the state (old
	// A1 rule): new line types the parser tolerates do not make the read
	// unreliable; certification of the shape is AUDIT information
	// (SchemaKnown + schema_observations + doctor), not a state gate.
	if res.UnknownRatio > jsonlUnknownRatioThreshold {
		res.SchemaIssue = model.ReasonSchemaDrift // §9.5: unrecognized-line rate over threshold
	}

	// 5) Parent→subagent link (H2): the PARENT's toolUseResult.agentId →
	// the subagent's parent_agent_id (only with a VERIFIED link; dangling
	// parent → empty, as D6/X2).
	spawnedBy := map[string]string{} // spawned agentId → root's agent_id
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

	// 6) Samples + agent records (deterministic order by source).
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
		// res.Files keeps ONE entry per source discovered (R13a: cursor per
		// source) — the parser reports what it saw, not what it wrote.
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

// sourceFields produces the source's field map (pre-redact): ONLY keys from
// the manifest allowlist (§6.2 layer 1) — content is never here
// (message.content/toolUseResult.stdout are never extracted). The usage
// metrics are the accumulated DEDUPED values (H1).
func (s *JSONLScan) sourceFields(st *JSONLSourceState, sidechain bool, native string) map[string]any {
	f := map[string]any{
		"isSidechain": sidechain,
	}
	if st.SessionID != "" {
		f["sessionId"] = st.SessionID // native sessionId (root: file uuid; subagent: the root's, verified source)
	} else {
		f["sessionId"] = native // native id (root: session-uuid; subagent: agentId, H2)
	}
	if st.LastTimestamp != "" {
		f["timestamp"] = st.LastTimestamp // ISO 8601 with ms and Z (H3)
	}
	if st.Version != "" {
		f["version"] = st.Version // of the CLI that wrote the line (drift input)
	}
	if sidechain {
		f["agentId"] = native // agentId = file name (H2)
	}
	if st.Model != "" {
		f["message.model"] = st.Model // H3: the model is NOT top-level
	}
	if len(st.Usage) > 0 {
		u := sumUsage(st.Usage) // H1: one value per message.id (last wins)
		f["message.usage.input_tokens"] = u.InputTokens
		f["message.usage.output_tokens"] = u.OutputTokens
		f["message.usage.cache_read_input_tokens"] = u.CacheReadTokens
		f["message.usage.cache_creation_input_tokens"] = u.CacheCreationTokens
	}
	if st.CWD != "" {
		f["cwd"] = st.CWD // H4: hash input — redact turns it into cwd_hash
	}
	return f
}

// assemble builds the sample (§1.5/§5) and the agent record (§5) from the
// ALREADY redacted output (everything passes through redact, §6.2). Attrs
// carry ONLY metrics: redacted values + counters DERIVED by the parser
// (turns/tool_calls/unknown_lines/parse_errors/schema_hash) — integers and
// enums, never content (§5, 8 KB cap verified by Validate).
func (s *JSONLScan) assemble(st *JSONLSourceState, fr *JSONLFileResult, res *JSONLScanResult, nowMs int64, agentID, parent string, redacted map[string]any) (model.Sample, AgentRecord, error) {
	sample := model.Sample{
		AgentID: agentID,
		Ts:      nowMs,
		// Confidence: tokens/model are read DIRECTLY from the transcript
		// (measured values from the source; cost is another thing —
		// cost_source: none, H3).
		Confidence: model.ConfidenceMeasured,
		Attrs:      map[string]any{},
	}
	// State (§1.5): the schema issue decides FIRST (honesty — the derived
	// state is NOT invented when the shape is unreliable); otherwise life is
	// derived from the line timestamps (H5: no terminal record; "finished" =
	// mtime, which arrives from the watcher in step 4). The EstadoConMotivo
	// pair makes a non-OK state without a reason impossible.
	var par model.EstadoConMotivo
	switch {
	case fr.Unreadable:
		par = model.UnknownMotivado(model.ReasonSourceUnreadable)
	case res.SchemaIssue != "":
		par = model.UnknownMotivado(res.SchemaIssue)
	case st.LastSeenMS > 0 && nowMs-st.LastSeenMS <= s.th.ActiveAfter.Milliseconds():
		par = model.OKMotivado("actividad_reciente")
	default:
		// Session with no activity within the threshold: legitimate rest
		// (§1.5 OK: "no activity expected: the agent finished its turn").
		par = model.OKMotivado("historica")
	}
	sample.Aplicar(par)
	if v, ok := redacted["message.model"].(string); ok {
		sample.Model = v
	}
	in := numOfFlat(redacted, "message.usage.input_tokens")
	out := numOfFlat(redacted, "message.usage.output_tokens")
	if in != 0 || out != 0 {
		total := in + out // sample tokens = DEDUPED in+out (H1)
		sample.Tokens = &total
	}
	// attrs = allow metrics (normalized) + derived counters.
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
	attrs["turns"] = len(st.Usage)     // deduped API turns (H1)
	attrs["tool_calls"] = st.ToolCalls // COUNT only (§6.2)
	attrs["unknown_lines"] = fr.UnknownLines
	attrs["parse_errors"] = len(fr.ParseErrors)
	attrs["schema_hash"] = res.SchemaHash
	if parent != "" {
		attrs["parent_agent_id"] = parent // H2/D6: verified link
	}
	if err := sample.Validate(); err != nil {
		return model.Sample{}, AgentRecord{}, fmt.Errorf("parse: sample from %s violates the contract: %w", agentID, err)
	}
	agent := AgentRecord{
		AgentID:       agentID,
		Harness:       s.manifest.Harness,
		Version:       st.Version,                  // of the CLI that wrote the line (H3)
		ProjectHash:   strOf(redacted, "cwd_hash"), // H4: HMAC of the CWD — never cwd nor slug in clear
		ParentAgentID: parent,                      // H2/D6: empty = root or no verified link
		FirstSeen:     st.FirstSeenMS,              // a resume reopens the same file (H5)
		LastSeen:      st.LastSeenMS,
	}
	return sample, agent, nil
}

// processFile processes ONE source streaming by offset (R13a) from start,
// accumulating the pass state and the global observed shape (A1).
//
// ONE open per source: the same handle gives the size (fstat), the file-id
// (the OS one, without a second open) and the content. There used to be up
// to five syscalls per source (existence + size + file-id + read open):
// under an event storm (50 events/s) the per-source cost dominated the
// daemon (§9.4).
func (s *JSONLScan) processFile(so jsonlSource, start int64, shapes map[string]map[string]struct{}) (*JSONLSourceState, *JSONLFileResult) {
	fr := &JSONLFileResult{Fuente: so.rel}
	st := &JSONLSourceState{Fuente: so.rel, Usage: map[string]JSONLUsage{}, SpawnedAgents: map[string]struct{}{}}

	f, oerr := os.Open(so.abs) // read-only; never writing in the harness tree
	if oerr != nil {
		if os.IsNotExist(oerr) {
			// The source vanished (transcript rotation): it is GONE, not
			// unreadable — nothing to parse, no cursor, no sample. The
			// reconciliation forgets it (D9).
			fr.Gone = true
			return st, fr
		}
		fr.Unreadable = true
		fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error in source %s: %s", so.rel, readErrCause(oerr)))
		fr.Offset = start // nothing read: the next pass retries from here
		return st, fr
	}
	size, inode, serr := statAndFileID(f)
	if serr != nil {
		f.Close()
		fr.Unreadable = true
		fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error in source %s: %s", so.rel, readErrCause(serr)))
		fr.Offset = start
		return st, fr
	}
	fr.Inode = inode
	// Rewrite guard: the file shrank BELOW the cursor (truncated/rotated)
	// → full re-parse from 0 with fresh state (the previous dedup state no
	// longer applies to a rewritten file; step 4's file-id/inode also
	// detects the file change).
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
		fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error in source %s: %s", so.rel, readErrCause(err)))
		fr.Offset = start // nothing read: the next pass retries from here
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
				// Read error mid-file (not EOF): partially unreadable
				// source → UNKNOWN source_unreadable (§1.5), what was read
				// is not reported as reliable.
				fr.Unreadable = true
				fr.ParseErrors = append(fr.ParseErrors, fmt.Sprintf("parse error in source %s: %s", so.rel, readErrCause(rerr)))
			}
			break
		}
		offset = ch.End
		if len(strings.TrimSpace(string(ch.Raw))) == 0 {
			continue // empty line: does not count or inflate
		}
		if !ch.Complete && !canBeJSONObject(ch.Raw) {
			// R13d: last truncated line (concurrent append) → discarded
			// and the cursor goes back to the START of the line to
			// re-parse it on the next pass. Silent: it is not corrupt
			// data, it is a half-done append.
			//
			// The JSON is NOT unmarshalled: a line that cannot be a JSON
			// object would fail to unmarshal anyway (that error IS the
			// truncation), and under an event storm every append leaves
			// exactly that tail — the JSON machinery was pure overhead
			// on the hot path (§9.4 budget).
			fr.Truncated = true
			offset = ch.Start
			break
		}
		var obj map[string]any
		jerr := json.Unmarshal(ch.Raw, &obj)
		if jerr != nil {
			if !ch.Complete {
				// R13d: the line WAS a possible JSON object but it does
				// not parse: it is a truncated append → the cursor goes
				// back to the START of the line (re-parse in the next
				// pass).
				fr.Truncated = true
				offset = ch.Start
				break
			}
			// D1 (§6.2): ParseError with offset + hash of the element,
			// NEVER the raw line (the usual content-leak path into logs).
			pe := redact.NewParseError(ch.Start, ch.Raw, jerr)
			fr.ParseErrors = append(fr.ParseErrors, pe.Error())
			continue
		}
		fr.parsed++
		recordShape(shapes, obj)

		// Entry type (H5): structural user/assistant/system (verified
		// source); known_discarded bookkeeping does NOT inflate; unknown
		// ones count (schema_drift input).
		ty, _ := obj["type"].(string)
		switch {
		case ty == "user" || ty == "assistant" || ty == "system":
		case containsStr(s.params.KnownDiscarded, ty):
			// known-but-discarded bookkeeping (H5): no metrics
		default:
			fr.UnknownLines++
		}

		// Context (all lines): only allow keys (§6.2).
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
			st.Version = v // of the CLI that wrote the line (H3, drift input)
		}
		if v, ok := obj["cwd"].(string); ok && v != "" {
			st.CWD = v // H4 hash input: never persisted in clear text
		}

		// H2: parent spawn (toolUseResult.agentId — the VERIFIED link;
		// sourceToolAssistantUUID is NOT the pointer). In subagent lines,
		// sessionId is the ROOT's (verified source) and agentId = file name
		// (native, already resolved).
		if !so.sidechain {
			if tr, ok := obj["toolUseResult"].(map[string]any); ok {
				if aid, ok := tr["agentId"].(string); ok && aid != "" {
					passSpawned[aid] = struct{}{}
				}
			}
		}

		// H3: message.model with candidates (C1) — last non-empty.
		if mv := firstCandidateString(obj, s.params.AssistantModel); mv != "" {
			st.Model = mv
		}
		// H1: usage dedup by dedup_key — LAST VALUE WINS.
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
				// No message.id (old builds [TO VERIFY]): the line is its
				// own group — never dedup across different turns.
				key = fmt.Sprintf("#offset:%d", ch.Start)
			}
			st.Usage[key] = u
		}
		// tool_use counting (COUNT only: content is never extracted, §6.2).
		passToolCalls += countToolUse(obj)
	}
	fr.Offset = offset
	for aid := range passSpawned {
		st.SpawnedAgents[aid] = struct{}{}
	}
	st.ToolCalls = passToolCalls
	return st, fr
}

// readErrCause classifies an open error WITHOUT exposing the path (os.Open
// errors include the absolute path in clear text: C4/H4 forbid the slug in
// any log — the cause stays generic and the position, in rel).
func readErrCause(err error) string {
	switch {
	case os.IsNotExist(err):
		return "missing transcript"
	case os.IsPermission(err):
		return "read permission denied"
	default:
		return "unreadable transcript"
	}
}

// --- Observed shape (A1) ---

// recordShape flattens the line's keys (depth jsonlShapeDepth, arrays not
// descended) and records them per entry type.
// canBeJSONObject reports whether raw COULD be a JSON object: the parser
// unmarshals every line into a map[string]any, so a line that does not start
// with '{' (after the whitespace that JSON allows) can never unmarshal
// successfully.
//
// It is used ONLY for the truncated tail (R13d): the decision "truncated"
// does not depend on the unmarshal, so the expensive JSON machinery is
// skipped when the answer is already known (§9.4 budget).
func canBeJSONObject(raw []byte) bool {
	i := 0
	for i < len(raw) {
		switch raw[i] {
		case ' ', '\t', '\r', '\n':
			i++
			continue
		}
		break
	}
	return i < len(raw) && raw[i] == '{'
}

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

// schemaHashJSONL: SHA-256 of the observed shape (type → sorted flattened
// keys) — the criterion that REPLACES `versions` (C1/A1).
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

// --- Key navigation (dotted paths with candidates, C1/H3) ---

// jsonlPathGet walks down a "message.id" path inside the line's object.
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

// firstCandidateMap returns the first candidate that exists as an object
// (C1: candidates ORDERED by presence; e.g. [message.usage, usage]).
func firstCandidateMap(obj map[string]any, candidates []string) map[string]any {
	for _, path := range candidates {
		if v, ok := jsonlPathGet(obj, path).(map[string]any); ok {
			return v
		}
	}
	return nil
}

// firstCandidateString: first non-empty string candidate (C1).
func firstCandidateString(obj map[string]any, candidates []string) string {
	for _, path := range candidates {
		if v, ok := jsonlPathGet(obj, path).(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// countToolUse counts the type=tool_use blocks of the assistant's
// message.content (COUNT only — content is never extracted, §6.2).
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

// parseTimestamp parses the lines' ISO 8601 with ms and Z (H3).
func parseTimestamp(v string) (int64, error) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return 0, err
	}
	return t.UnixMilli(), nil
}

// sortedSet sorts the elements of a set (golden determinism).
func sortedSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// numOfFlat reads a numeric value from an ALREADY redacted map with a flat
// (dotted) key. Returns 0 if the field is absent.
func numOfFlat(m map[string]any, k string) int64 {
	return asInt64(m[k])
}
