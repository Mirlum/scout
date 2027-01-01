package parse

// jsonl_brain strategy (§3.1, §3.3): Antigravity's "brain" layout. One
// conversation = one uuid-named directory under `<root>/<session_dir>/`, each
// holding a plain JSONL transcript at a FIXED relative path (the manifest
// `params.transcript`, e.g. `.system_generated/logs/transcript.jsonl`).
//
// Unlike jsonl_line_schema (claude-code):
//   - the SESSION id is the DIRECTORY name (`brain/<uuid>`), not a uuid-named
//     file;
//   - the role is carried by `source` (MODEL/SYSTEM/USER_EXPLICIT), the step
//     kind by `type` (GENERIC/PLANNER_RESPONSE/USER_INPUT/SYSTEM_MESSAGE/…);
//   - token counters are TOP-LEVEL integers (input_tokens/output_tokens/
//     cache_read_tokens) and are PER-STEP — they SUM across the session
//     (there is no claude-code "one turn = N lines with the SAME usage" to
//     dedup), so no dedup-key machinery is needed;
//   - the timestamp is `created_at` (RFC3339); the transcript has NO
//     title/location/model/cost (those live in Antigravity's side stores:
//     title/workspace in `agyhub_summaries_proto.pb`, model in
//     `conversations/<uuid>.db`'s `gen_metadata` blob — see
//     jsonl_brain_meta.go). When those sources are absent the fields stay
//     empty (honest UNKNOWN); cost is never available → cost_source: none.
//
// The parser reads the WHOLE transcript of each session every pass (the same
// "full read" model as sqlite_table_scan): Antigravity transcripts are
// hundreds of KB, and the session totals are cumulative — the deltas against
// the previous baseline are computed by the caller (§6.1). No per-file
// cursor or dedup state is persisted. The boundary is the same as the other
// strategies: output is Sample/AgentRecord, ALREADY redacted (everything goes
// through redact, §6.2).

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
)

// JSONLBrainScanParams are the manifest params (§3.3) decoded.
type JSONLBrainScanParams struct {
	SessionDir string `yaml:"session_dir"` // "brain": subdir holding one dir per session
	Transcript string `yaml:"transcript"`  // ".system_generated/logs/transcript.jsonl" (rel to each session dir)
	// Subagents: optional dir relative to each session dir holding the parent's
	// verified parent→child link records (`<child-uuid>.json` with
	// `conversationId` = child brain uuid). Missing dir = no links (honest).
	Subagents string `yaml:"subagents"`
	Timestamp string `yaml:"timestamp"` // "created_at" (the line timestamp key)
	Roles     struct {
		Model  []string `yaml:"model"`  // source values → model/assistant
		User   []string `yaml:"user"`   // source values → human prompt
		System []string `yaml:"system"` // source values → system
	} `yaml:"roles"`
	Tokens struct {
		Input     []string `yaml:"input"`      // candidates for input tokens
		Output    []string `yaml:"output"`     // candidates for output tokens
		CacheRead []string `yaml:"cache_read"` // candidates for cache-read tokens
	} `yaml:"tokens"`
	// Metadata (optional, LOCAL-ONLY source metadata; both relative to root):
	// the app-level summaries protobuf (title + workspace) and the directory
	// holding per-conversation SQLite DBs (model).
	Metadata struct {
		Summaries     string `yaml:"summaries"`     // e.g. "agyhub_summaries_proto.pb"
		Conversations string `yaml:"conversations"` // e.g. "conversations"
	} `yaml:"metadata"`
	// Turn declares the transcript's completed-turn marker (verified on the
	// host 2026-12-30): the LAST step of a finished turn is a MODEL
	// PLANNER_RESPONSE with status DONE and NO tool_calls. Any other final
	// step (a pending tool step, a PLANNER_RESPONSE that still carries
	// tool_calls, or the user's prompt with no reply yet) is NOT a confirmed
	// completed turn → the recency fallback applies (actividad_reciente /
	// historica; honest, never invented).
	Turn struct {
		DoneSource string `yaml:"done_source"` // "MODEL"
		DoneType   string `yaml:"done_type"`   // "PLANNER_RESPONSE"
		DoneStatus string `yaml:"done_status"` // "DONE"
	} `yaml:"turn"`
}

// JSONLBrainScanOptions parameterize an individual Scan.
type JSONLBrainScanOptions struct {
	// KnownSchemaHashes: hashes of known fixtures (schema_observations, A1).
	KnownSchemaHashes map[string]struct{}
}

// JSONLBrainFileResult is the per-session result.
type JSONLBrainFileResult struct {
	Fuente    string // rel path to the root (slash): "<session_dir>/<uuid>" (C4)
	SessionID string // native id: the directory uuid
	AgentID   string // '<harness>:<uuid>' (C4)
	// ParentAgentID: resolved '<harness>:<parent-uuid>' ONLY from a verified
	// parent link (parent's subagents/<child>.json + child session present in
	// this root); empty = root or unresolved/dangling link (D6/X2/H2 analog).
	ParentAgentID string
	// Subagent: LOCAL-ONLY display name (descriptor role, else typeName) of a
	// verified child link; "" = not a verified subagent or no descriptor. It
	// is never projected into samples/attrs/display_name/--json/export.
	Subagent string
	// Local-only source metadata (never goes into samples/attrs): the real
	// session title and decoded workspace path from the summaries protobuf
	// (LOCAL-ONLY like agent_locations), and the model slug from the
	// conversation SQLite metadata ("" = unknown; also projected into the
	// sample's allowlisted model field when present).
	Title     string
	Workspace string
	Model     string
}

// JSONLBrainScanResult is the result of a strategy Scan.
type JSONLBrainScanResult struct {
	Root        string
	SchemaHash  string
	SchemaKnown bool
	// SchemaIssue: "" | schema_drift (the unrecognized-role rate over the
	// threshold, §9.5). An unknown hash does NOT gate the state (v1.17).
	SchemaIssue      model.StatusReason
	UnknownRatio     float64
	ParsedLines      int
	Files            []JSONLBrainFileResult
	Samples          []model.Sample
	Agents           []AgentRecord
	SourceUnreadable bool
	UnreadableDetail string
}

// JSONLBrainScan is the strategy parameterized by a validated manifest.
type JSONLBrainScan struct {
	manifest manifest.Manifest
	params   JSONLBrainScanParams
	th       Thresholds
}

// NewJSONLBrainScan builds the strategy from a validated manifest (§3.1).
// The manifest already passed the load rule (hard deny C3); here the params
// are decoded strictly and the vocabulary is re-verified.
func NewJSONLBrainScan(m manifest.Manifest, th Thresholds) (*JSONLBrainScan, error) {
	if m.Strategy != StrategyJSONLBrain {
		return nil, fmt.Errorf("parse: manifest %s with strategy %q is not jsonl_brain", m.Harness, m.Strategy)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("parse: invalid manifest %s: %w", m.Harness, err)
	}
	pb, err := yaml.Marshal(m.Params)
	if err != nil {
		return nil, fmt.Errorf("parse: params not serializable: %w", err)
	}
	var p JSONLBrainScanParams
	dec := yaml.NewDecoder(strings.NewReader(string(pb)))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("parse: invalid jsonl_brain params: %w", err)
	}
	if strings.TrimSpace(p.SessionDir) == "" {
		return nil, fmt.Errorf("parse: params.session_dir required (§3.3)")
	}
	if strings.TrimSpace(p.Transcript) == "" {
		return nil, fmt.Errorf("parse: params.transcript required (§3.3)")
	}
	if strings.TrimSpace(p.Timestamp) == "" {
		return nil, fmt.Errorf("parse: params.timestamp required (§3.3)")
	}
	if len(p.Roles.Model) == 0 || len(p.Roles.User) == 0 {
		return nil, fmt.Errorf("parse: params.roles.model and params.roles.user required (§3.3)")
	}
	if len(p.Tokens.Input) == 0 || len(p.Tokens.Output) == 0 {
		return nil, fmt.Errorf("parse: params.tokens.input and params.tokens.output required (§3.3)")
	}
	// Defense (§6.2): what is extracted must be in allow, or redact drops it
	// silently at the boundary.
	for _, need := range []string{"timestamp", "input_tokens", "output_tokens"} {
		if !containsStr(m.Allow, need) {
			return nil, fmt.Errorf("parse: allow without %q — the jsonl_brain extraction would be dropped at the boundary (§6.2)", need)
		}
	}
	if strings.TrimSpace(p.Metadata.Conversations) != "" && !containsStr(m.Allow, "model") {
		return nil, fmt.Errorf("parse: allow without %q — the jsonl_brain conversation metadata model would be dropped at the boundary (§6.2)", "model")
	}
	// Completed-turn marker: defaults are the verified Antigravity shape
	// (MODEL PLANNER_RESPONSE DONE with no tool_calls); a manifest may override.
	if strings.TrimSpace(p.Turn.DoneSource) == "" {
		p.Turn.DoneSource = "MODEL"
	}
	if strings.TrimSpace(p.Turn.DoneType) == "" {
		p.Turn.DoneType = "PLANNER_RESPONSE"
	}
	if strings.TrimSpace(p.Turn.DoneStatus) == "" {
		p.Turn.DoneStatus = "DONE"
	}
	if th == (Thresholds{}) {
		th = DefaultThresholds()
	}
	return &JSONLBrainScan{manifest: m, params: p, th: th}, nil
}

// brainSourceState is the accumulated metrics of ONE session transcript.
type brainSourceState struct {
	LastTimestamp   string
	FirstSeenMS     int64
	LastSeenMS      int64
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	ModelSteps      int // number of MODEL lines (turns)
	ToolCalls       int
	// Last step of the transcript (source/type/status + pending tool_calls):
	// the real fields that tell whether the last turn ended with a completed
	// assistant response (v1.19: turno_succeeded vs historica).
	LastSource    string
	LastType      string
	LastStatus    string
	LastToolCalls int
}

// sessionReading is the intermediate result of reading one transcript: the
// accumulated state + the counters of the pass + the unreadable flag.
type sessionReading struct {
	fr         JSONLBrainFileResult
	st         *brainSourceState
	parsed     int
	unknown    int
	unreadable bool
	detail     string
}

// Scan runs an extraction cycle over the given root (`~/.gemini/antigravity`):
// it lists `<root>/<session_dir>/<uuid>/` dirs and parses each transcript.
// red is MANDATORY (§6.2). now fixes "now" for state derivation (fixtures).
func (s *JSONLBrainScan) Scan(root string, now time.Time, red *redact.Redactor, opts JSONLBrainScanOptions) (*JSONLBrainScanResult, error) {
	if red == nil {
		return nil, fmt.Errorf("parse: redactor mandatory (§6.2)")
	}
	res := &JSONLBrainScanResult{Root: root}

	sessionRoot := filepath.Join(root, s.params.SessionDir)
	entries, err := os.ReadDir(sessionRoot)
	if err != nil {
		res.SourceUnreadable = true
		res.UnreadableDetail = "unreadable session dir"
		return res, nil
	}

	shapes := map[string]map[string]struct{}{}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && isUUIDDir(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	// 0) Local-only side metadata (best effort): title/workspace from the
	// summaries protobuf, read ONCE per root (shared across sessions).
	summaries := s.readBrainSummaries(root)
	// Verified parent→child links (D6/X2/H2): the PARENT's
	// `.system_generated/subagents/<child>.json` records name the child brain
	// uuid (plus its LOCAL-ONLY descriptor name). Only links whose parent and
	// child BOTH exist in this root and are unambiguous are resolved;
	// dangling/ambiguous links stay root.
	parentByChild := s.readBrainSubagentLinks(sessionRoot, names)

	// 1) Read every session's transcript (streaming), accumulating its state
	// and the global observed shape.
	readings := make([]sessionReading, 0, len(names))
	var totalParsed, totalUnknown int
	for _, uuid := range names {
		transcript := filepath.Join(sessionRoot, uuid, filepath.FromSlash(s.params.Transcript))
		rd := s.processSession(transcript, uuid, shapes)
		rd.fr.AgentID = agentIDJSONL(s.manifest.Harness, uuid)
		rd.fr.SessionID = uuid
		if link, ok := parentByChild[uuid]; ok {
			rd.fr.ParentAgentID = link.ParentAgentID
			rd.fr.Subagent = link.Subagent
		}
		rd.fr.Title, rd.fr.Workspace, rd.fr.Model = s.sessionMetadata(root, uuid, summaries)
		readings = append(readings, rd)
		res.Files = append(res.Files, rd.fr)
		totalParsed += rd.parsed
		totalUnknown += rd.unknown
		if rd.unreadable {
			res.SourceUnreadable = true
			if res.UnreadableDetail == "" {
				res.UnreadableDetail = rd.detail
			}
		}
	}

	// 2) Shape certification (A1) + drift gate (v1.17).
	res.SchemaHash = schemaHashJSONL(shapes)
	res.ParsedLines = totalParsed
	_, res.SchemaKnown = opts.KnownSchemaHashes[res.SchemaHash]
	if totalParsed > 0 {
		res.UnknownRatio = float64(totalUnknown) / float64(totalParsed)
	}
	if res.UnknownRatio > jsonlUnknownRatioThreshold {
		res.SchemaIssue = model.ReasonSchemaDrift
	}

	// 3) Assemble the samples and agent records (the states depend on the DRIFT
	// gate computed above + the per-session unreadable flag).
	nowMs := now.UnixMilli()
	for _, rd := range readings {
		fields := map[string]any{}
		if rd.st.LastTimestamp != "" {
			fields["timestamp"] = rd.st.LastTimestamp
		}
		if rd.st.InputTokens != 0 || rd.st.OutputTokens != 0 || rd.st.CacheReadTokens != 0 {
			fields["input_tokens"] = rd.st.InputTokens
			fields["output_tokens"] = rd.st.OutputTokens
			fields["cache_read_tokens"] = rd.st.CacheReadTokens
		}
		if rd.fr.Model != "" {
			// allowlisted field (§6.2): crosses redact and lands in samples.model
			fields["model"] = rd.fr.Model
		}
		redacted := red.Redact(fields)
		sample, agent, err := s.assemble(rd, res.SchemaIssue, nowMs, redacted)
		if err != nil {
			return nil, err
		}
		res.Samples = append(res.Samples, sample)
		res.Agents = append(res.Agents, agent)
	}
	return res, nil
}

// processSession reads ONE transcript streaming (bufio) and accumulates the
// state + the observed shape. It never loads the whole file in one buffer
// (the content lines can be large); content/tool args are NEVER projected.
func (s *JSONLBrainScan) processSession(transcript, uuid string, shapes map[string]map[string]struct{}) sessionReading {
	rd := sessionReading{
		fr: JSONLBrainFileResult{Fuente: filepath.ToSlash(s.params.SessionDir) + "/" + uuid},
		st: &brainSourceState{},
	}

	f, oerr := os.Open(transcript) // read-only; never writing in the harness tree
	if oerr != nil {
		if os.IsNotExist(oerr) {
			// a session dir without a transcript is DATA, not an error: it is
			// skipped (it has no sample; nothing was read).
			return rd
		}
		rd.unreadable = true
		rd.detail = "unreadable transcript"
		return rd
	}
	defer f.Close()

	known := make(map[string]bool, len(s.params.Roles.Model)+len(s.params.Roles.User)+len(s.params.Roles.System))
	for _, v := range s.params.Roles.Model {
		known[v] = true
	}
	for _, v := range s.params.Roles.User {
		known[v] = true
	}
	for _, v := range s.params.Roles.System {
		known[v] = true
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024) // content lines can be large
	for sc.Scan() {
		raw := sc.Bytes()
		if len(strings.TrimSpace(string(raw))) == 0 {
			continue
		}
		var obj map[string]any
		if jerr := json.Unmarshal(raw, &obj); jerr != nil {
			continue // D1: non-JSON line discarded at the boundary (never the raw line)
		}
		rd.parsed++
		recordShape(shapes, obj)

		// Role classification (the drift input): a source outside the declared
		// roles counts as unknown.
		src, _ := obj["source"].(string)
		if src == "" || !known[src] {
			rd.unknown++
		}
		if containsStr(s.params.Roles.Model, src) {
			rd.st.ModelSteps++
		}

		// Timestamp (the line key, e.g. created_at): RFC3339.
		if ts, _ := obj[s.params.Timestamp].(string); ts != "" {
			rd.st.LastTimestamp = ts
			if ms, perr := parseTimestamp(ts); perr == nil {
				if rd.st.FirstSeenMS == 0 || ms < rd.st.FirstSeenMS {
					rd.st.FirstSeenMS = ms
				}
				if ms > rd.st.LastSeenMS {
					rd.st.LastSeenMS = ms
				}
			}
		}

		rd.st.InputTokens += firstCandidateNum(obj, s.params.Tokens.Input)
		rd.st.OutputTokens += firstCandidateNum(obj, s.params.Tokens.Output)
		rd.st.CacheReadTokens += firstCandidateNum(obj, s.params.Tokens.CacheRead)

		// tool_calls COUNT only (never args/content, §6.2).
		nToolCalls := 0
		if tc, ok := obj["tool_calls"].([]any); ok {
			nToolCalls = len(tc)
			rd.st.ToolCalls += nToolCalls
		}
		// Remember the LAST parsed step (file order) to derive the turn
		// outcome in assemble: only its declared scalars, never content.
		rd.st.LastSource, _ = obj["source"].(string)
		rd.st.LastType, _ = obj["type"].(string)
		rd.st.LastStatus, _ = obj["status"].(string)
		rd.st.LastToolCalls = nToolCalls
	}
	return rd
}

// turnSucceeded reports whether the transcript's LAST step is a completed
// final assistant response: source/type/status match the manifest's `turn`
// marker (MODEL PLANNER_RESPONSE DONE) and the step carries NO pending
// tool_calls. Verified on the host (2026-12-30): every finished Antigravity
// session ends with such a step; an interrupted turn ends mid-tool (tool
// step or a PLANNER_RESPONSE with tool_calls) or on the user's prompt.
// Anything else is NOT a confirmed success (the recency fallback decides).
func (s *JSONLBrainScan) turnSucceeded(st *brainSourceState) bool {
	return st.LastSource == s.params.Turn.DoneSource &&
		st.LastType == s.params.Turn.DoneType &&
		st.LastStatus == s.params.Turn.DoneStatus &&
		st.LastToolCalls == 0
}

// firstCandidateNum returns the first numeric candidate present in the line.
func firstCandidateNum(obj map[string]any, candidates []string) int64 {
	for _, path := range candidates {
		if v := jsonlPathGet(obj, path); v != nil {
			if n := asInt64(v); n != 0 {
				return n
			}
		}
	}
	return 0
}

// assemble builds the sample (§1.5/§5) and the agent record (§5) from the
// ALREADY redacted output. Attrs carry ONLY metrics (§6.2): redacted values +
// exact counters (integers) — no content. schemaIssue gates the state (drift
// honesty) BEFORE the recency derivation.
func (s *JSONLBrainScan) assemble(rd sessionReading, schemaIssue model.StatusReason, nowMs int64, redacted map[string]any) (model.Sample, AgentRecord, error) {
	sample := model.Sample{
		AgentID:    rd.fr.AgentID,
		Ts:         nowMs,
		Confidence: model.ConfidenceMeasured, // tokens read directly from the transcript
		Attrs:      map[string]any{},
	}
	var par model.EstadoConMotivo
	switch {
	case rd.unreadable:
		par = model.UnknownMotivado(model.ReasonSourceUnreadable)
	case schemaIssue != "":
		par = model.UnknownMotivado(schemaIssue)
	case s.turnSucceeded(rd.st):
		// The last turn ended with the model's completed final response
		// (real transcript fields: see turnSucceeded). Same reason as
		// opencode's idle_outcome=succeeded.
		par = model.OKMotivado("turno_succeeded")
	case rd.st.LastSeenMS > 0 && nowMs-rd.st.LastSeenMS <= s.th.ActiveAfter.Milliseconds():
		par = model.OKMotivado("actividad_reciente")
	default:
		par = model.OKMotivado("historica")
	}
	sample.Aplicar(par)
	if v, ok := redacted["model"].(string); ok {
		sample.Model = v // dedicated samples.model column (not duplicated in attrs)
	}

	in := numOfFlat(redacted, "input_tokens")
	out := numOfFlat(redacted, "output_tokens")
	cr := numOfFlat(redacted, "cache_read_tokens")
	if in != 0 || out != 0 {
		total := in + out
		sample.Tokens = &total
	}
	attrs := sample.Attrs
	if in != 0 || out != 0 {
		attrs["tokens_input"] = in
		attrs["tokens_output"] = out
	}
	if cr != 0 {
		attrs["tokens_cache_read"] = cr
	}
	if v, ok := redacted["timestamp"].(string); ok {
		attrs["last_timestamp"] = v
	}
	attrs["session_id"] = rd.fr.SessionID
	if rd.fr.ParentAgentID != "" {
		attrs["parent_agent_id"] = rd.fr.ParentAgentID // D6/X2/H2: verified link
	}
	attrs["turns"] = rd.st.ModelSteps
	attrs["tool_calls"] = rd.st.ToolCalls
	if err := sample.Validate(); err != nil {
		return model.Sample{}, AgentRecord{}, fmt.Errorf("parse: sample from %s violates the contract: %w", rd.fr.AgentID, err)
	}
	agent := AgentRecord{
		AgentID:       rd.fr.AgentID,
		Harness:       s.manifest.Harness,
		ParentAgentID: rd.fr.ParentAgentID, // empty = root or unverified link
		FirstSeen:     rd.st.FirstSeenMS,
		LastSeen:      rd.st.LastSeenMS,
	}
	return sample, agent, nil
}
