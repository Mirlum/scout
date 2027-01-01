package parse

// jsonl_rollout strategy (§3.1, §3.3): OpenAI Codex CLI's local session store
// (`~/.codex` by default; v0.180.0 capture 2026-12-31, container + local mock
// Responses API — the shape is produced by the real codex binary).
//
// Layout (one JSONL "rollout" file per thread, date-partitioned):
//
//	<root>/sessions/YYYY/MM/DD/rollout-<local-ts>-<thread-uuid>.jsonl
//	<root>/archived_sessions/rollout-...jsonl            (archived, flat)
//
// Each line is a record envelope `{timestamp, ordinal?, type, payload}`:
//
//	session_meta     first line: id/session_id (thread uuid), cwd, cli_version,
//	                 model_provider, source, parent_thread_id/agent_role/
//	                 agent_nickname (sub-agents only; LOCAL-ONLY display name)
//	turn_context     per turn: model, cwd, approval/sandbox policy
//	response_item    protocol log: message (content NEVER projected),
//	                 function_call/custom_tool_call/... (COUNTED only),
//	                 reasoning (never projected)
//	event_msg        event log: task_started/task_complete (turn boundaries;
//	                 task_complete.error = failed turn), token_count
//	                 (info.total_token_usage fallback), item_completed, ...
//	token_usage_record  cumulative usage: payload.thread_token_usage
//	                 {input_tokens, output_tokens, cached_input_tokens, ...}
//	world_state / compacted / ... ignored (shape only)
//
// The rollout has NO content-projected fields: allowlist fields are timestamp,
// input_tokens, output_tokens, cache_read_tokens and model (turn_context.model
// / token_usage_record.model, latest wins). Tokens are CUMULATIVE for the
// thread (thread_token_usage; fallback token_count total_token_usage; last
// resort accumulates usage) — the daemon diffs them against the baseline like
// every cumulative harness. cost_source: none.
//
// Side metadata (LOCAL-ONLY, best effort): state_5.sqlite table threads →
// title (content-derived, redacted by the daemon before persisting to
// agent_locations.title), plus cwd/model fallbacks (see jsonl_rollout_meta.go).
//
// Sub-agents are separate rollout files: a child's session_meta carries
// parent_thread_id (+ agent_role/agent_nickname). The parent link is resolved
// ONLY when the parent session exists in the same root (unique parent field;
// self references and dangling parents stay root — never guess). The child's
// agent_role (else agent_nickname) is its LOCAL-ONLY display name, persisted
// only in agent_locations.subagent (same convention as Antigravity AG-4).
//
// Compressed rollouts (`*.jsonl.zst`, produced by Codex's background
// compression after 7 idle days when enabled) are skipped honestly: the pure-Go
// scanner does not decompress them.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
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

// JSONLRolloutScanParams are the manifest params (§3.3) decoded.
type JSONLRolloutScanParams struct {
	SessionsDir string `yaml:"sessions_dir"` // "sessions": date-partitioned rollout tree
	ArchivedDir string `yaml:"archived_dir"` // "archived_sessions" (optional, flat)
	StateDB     string `yaml:"state_db"`     // "state_5.sqlite" (optional, LOCAL-ONLY title/cwd/model)
	Timestamp   string `yaml:"timestamp"`    // "timestamp" (record envelope timestamp key)
}

// JSONLRolloutScanOptions parameterize an individual Scan.
type JSONLRolloutScanOptions struct {
	KnownSchemaHashes map[string]struct{}
}

// JSONLRolloutFileResult is the per-session result.
type JSONLRolloutFileResult struct {
	Fuente    string // rel path to the root (slash): "sessions/2026/11/08/rollout-....jsonl"
	SessionID string // native id: the thread uuid (session_meta id)
	AgentID   string // '<harness>:<thread-uuid>'
	// ParentAgentID: resolved '<harness>:<parent-uuid>' ONLY when the parent
	// session exists in this same root (session_meta.parent_thread_id).
	ParentAgentID string
	// Subagent: LOCAL-ONLY display name (agent_role, else agent_nickname) of a
	// verified child link; "" = root or unresolved. Never enters samples/attrs.
	Subagent string
	// LOCAL-ONLY metadata: Title from state_5.sqlite threads.title (content-
	// derived; redacted by the daemon before persisting), Workspace = cwd,
	// Model = rollout model (also projected into the allowlisted sample field).
	Title     string
	Workspace string
	Model     string
}

// JSONLRolloutScanResult is the result of a strategy Scan.
type JSONLRolloutScanResult struct {
	Root             string
	SchemaHash       string
	SchemaKnown      bool
	SchemaIssue      model.StatusReason
	UnknownRatio     float64
	ParsedLines      int
	Files            []JSONLRolloutFileResult
	Samples          []model.Sample
	Agents           []AgentRecord
	SourceUnreadable bool
	UnreadableDetail string
}

// JSONLRolloutScan is the strategy parameterized by a validated manifest.
type JSONLRolloutScan struct {
	manifest manifest.Manifest
	params   JSONLRolloutScanParams
	th       Thresholds
}

// NewJSONLRolloutScan builds the strategy from a validated manifest (§3.1).
func NewJSONLRolloutScan(m manifest.Manifest, th Thresholds) (*JSONLRolloutScan, error) {
	if m.Strategy != StrategyJSONLRollout {
		return nil, fmt.Errorf("parse: manifest %s with strategy %q is not jsonl_rollout", m.Harness, m.Strategy)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("parse: invalid manifest %s: %w", m.Harness, err)
	}
	pb, err := yaml.Marshal(m.Params)
	if err != nil {
		return nil, fmt.Errorf("parse: params not serializable: %w", err)
	}
	var p JSONLRolloutScanParams
	dec := yaml.NewDecoder(strings.NewReader(string(pb)))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("parse: invalid jsonl_rollout params: %w", err)
	}
	if strings.TrimSpace(p.SessionsDir) == "" {
		return nil, fmt.Errorf("parse: params.sessions_dir required (§3.3)")
	}
	if strings.TrimSpace(p.Timestamp) == "" {
		return nil, fmt.Errorf("parse: params.timestamp required (§3.3)")
	}
	for _, need := range []string{"timestamp", "input_tokens", "output_tokens", "model"} {
		if !containsStr(m.Allow, need) {
			return nil, fmt.Errorf("parse: allow without %q — the jsonl_rollout extraction would be dropped at the boundary (§6.2)", need)
		}
	}
	if th == (Thresholds{}) {
		th = DefaultThresholds()
	}
	return &JSONLRolloutScan{manifest: m, params: p, th: th}, nil
}

// knownCodexRecordTypes: the documented rollout envelope types (Codex
// source/docs). Unknown types feed the drift ratio; they never gate a state by
// themselves (the mechanical hash is audit information, v1.17).
var knownCodexRecordTypes = map[string]bool{
	"session_meta": true, "dynamic_tools_updated": true, "response_item": true,
	"inter_agent_communication": true, "inter_agent_communication_metadata": true,
	"compacted": true, "turn_context": true, "token_usage_record": true,
	"world_state": true, "retained_context": true, "security_risk_score": true,
	"event_msg": true, "realtime_item": true,
}

// codexToolCallTypes: response_item payload types that are tool invocations
// (COUNTED only; arguments/content are never projected).
var codexToolCallTypes = map[string]bool{
	"function_call": true, "custom_tool_call": true, "local_shell_call": true, "web_search_call": true,
}

// rolloutUUIDFromFile extracts the thread uuid from a rollout filename
// (fallback when a file has no usable session_meta id).
var rolloutUUIDFromFile = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$`)

// rolloutFileCandidate is one discovered rollout file.
type rolloutFileCandidate struct {
	abs   string
	rel   string
	modMS int64
}

// rolloutHeader is the minimal identity read from the first session_meta line.
type rolloutHeader struct {
	SessionID string
	ParentRaw string
	Subagent  string
}

// rolloutSourceState is the accumulated state of ONE rollout file.
type rolloutSourceState struct {
	LastTimestamp string
	FirstSeenMS   int64
	LastSeenMS    int64
	Turns         int
	ToolCalls     int
	Model         string
	Workspace     string
	LastTurnEvent string // "" | "started" | "complete"
	TurnError     bool
	threadSeen    bool
	threadIn      int64
	threadOut     int64
	threadCache   int64
	totalSeen     bool
	totalIn       int64
	totalOut      int64
	totalCache    int64
	sumIn         int64
	sumOut        int64
	sumCache      int64
}

// tokens returns the cumulative token counters of the rollout.
func (st *rolloutSourceState) tokens() (in, out, cache int64) {
	switch {
	case st.threadSeen:
		return st.threadIn, st.threadOut, st.threadCache
	case st.totalSeen:
		return st.totalIn, st.totalOut, st.totalCache
	default:
		return st.sumIn, st.sumOut, st.sumCache
	}
}

type rolloutReading struct {
	fr         JSONLRolloutFileResult
	st         *rolloutSourceState
	header     rolloutHeader
	parsed     int
	unknown    int
	unreadable bool
	detail     string
}

// chosenRollout couples a chosen file with its session id + header.
type chosenRollout struct {
	cand   rolloutFileCandidate
	id     string
	header rolloutHeader
}

// Scan runs an extraction cycle over one Codex root (`~/.codex`).
// red is MANDATORY (§6.2). now fixes "now" for the state derivation.
func (s *JSONLRolloutScan) Scan(root string, now time.Time, red *redact.Redactor, opts JSONLRolloutScanOptions) (*JSONLRolloutScanResult, error) {
	if red == nil {
		return nil, fmt.Errorf("parse: redactor mandatory (§6.2)")
	}
	res := &JSONLRolloutScanResult{Root: root}

	candidates, unreadable, detail := s.listRollouts(root)
	if unreadable {
		res.SourceUnreadable = true
		res.UnreadableDetail = detail
		return res, nil
	}
	if len(candidates) == 0 {
		return res, nil // no sessions yet: empty data, not an error
	}

	// Optional LOCAL-ONLY metadata (state DB: title + cwd/model fallback).
	threads := s.readCodexState(root)

	// Header pass: thread id + sub-agent identity (parent/name) per file.
	bySession := map[string][]rolloutFileCandidate{}
	hdrOf := map[string]rolloutHeader{} // abs path → header
	for _, c := range candidates {
		h, ok := readRolloutHeader(c.abs)
		if !ok {
			continue // not a session rollout (no session_meta id and no uuid filename)
		}
		bySession[h.SessionID] = append(bySession[h.SessionID], c)
		hdrOf[c.abs] = h
	}
	var chosen []chosenRollout
	var sessionIDs []string
	for id := range bySession {
		sessionIDs = append(sessionIDs, id)
	}
	sort.Strings(sessionIDs)
	for _, id := range sessionIDs {
		cands := bySession[id]
		sort.Slice(cands, func(i, j int) bool { return cands[i].rel < cands[j].rel })
		pick := cands[len(cands)-1] // newest mtime fallback
		if meta, ok := threads[id]; ok && meta.RolloutPath != "" {
			// state_5.sqlite threads.rollout_path names the CURRENT rollout
			// (thread/revert leaves older rollout files beside it).
			target := filepath.ToSlash(filepath.Clean(meta.RolloutPath))
			base := filepath.Base(meta.RolloutPath)
			for _, c := range cands {
				if strings.EqualFold(filepath.ToSlash(filepath.Clean(c.abs)), target) || filepath.Base(c.abs) == base {
					pick = c
					break
				}
			}
		} else {
			for _, c := range cands {
				if c.modMS > pick.modMS {
					pick = c
				}
			}
		}
		chosen = append(chosen, chosenRollout{cand: pick, id: id, header: hdrOf[pick.abs]})
	}

	// Full streaming read of each chosen rollout.
	shapes := map[string]map[string]struct{}{}
	readings := make([]rolloutReading, 0, len(chosen))
	var totalParsed, totalUnknown int
	for _, ch := range chosen {
		rd := s.processSession(ch.cand.abs, ch.cand.rel, ch.id, shapes)
		if rd.unreadable {
			res.SourceUnreadable = true
			if res.UnreadableDetail == "" {
				res.UnreadableDetail = rd.detail
			}
		}
		if rd.parsed == 0 && !rd.unreadable {
			continue // vanished/empty file: not a session sample
		}
		rd.header = ch.header
		readings = append(readings, rd)
		totalParsed += rd.parsed
		totalUnknown += rd.unknown
	}

	// Shape certification (A1) + drift gate (v1.17).
	res.SchemaHash = schemaHashJSONL(shapes)
	res.ParsedLines = totalParsed
	_, res.SchemaKnown = opts.KnownSchemaHashes[res.SchemaHash]
	if totalParsed > 0 {
		res.UnknownRatio = float64(totalUnknown) / float64(totalParsed)
	}
	if res.UnknownRatio > jsonlUnknownRatioThreshold {
		res.SchemaIssue = model.ReasonSchemaDrift
	}

	// Resolve verified parent links within THIS root (child → parent uuid).
	present := map[string]bool{}
	for _, rd := range readings {
		present[rd.fr.SessionID] = true
	}
	nowMs := now.UnixMilli()
	for i := range readings {
		rd := &readings[i]
		fr := &rd.fr
		fr.SessionID = rd.header.SessionID
		fr.AgentID = agentIDJSONL(s.manifest.Harness, fr.SessionID)
		if meta, ok := threads[fr.SessionID]; ok {
			fr.Title = meta.Title
			if fr.Workspace == "" {
				fr.Workspace = meta.Cwd
			}
			if fr.Model == "" {
				fr.Model = meta.Model
			}
		}
		// Verified parent link: valid uuid, not self, parent present in root.
		if p := strings.TrimSpace(rd.header.ParentRaw); isUUIDDir(p) && p != fr.SessionID && present[p] {
			fr.ParentAgentID = agentIDJSONL(s.manifest.Harness, p)
			fr.Subagent = rd.header.Subagent
		}
		sample, agent, err := s.assemble(*rd, res.SchemaIssue, nowMs, red)
		if err != nil {
			return nil, err
		}
		res.Files = append(res.Files, *fr)
		res.Samples = append(res.Samples, sample)
		res.Agents = append(res.Agents, agent)
	}
	return res, nil
}

// listRollouts discovers the rollout files under <root>/<sessions_dir> (dated
// tree) and <root>/<archived_dir> (flat, optional). Compressed `.jsonl.zst`
// files are skipped honestly (pure-Go scanner). A missing sessions dir is
// empty data; an unreadable root reports SourceUnreadable.
func (s *JSONLRolloutScan) listRollouts(root string) ([]rolloutFileCandidate, bool, string) {
	isRollout := func(name string) bool {
		return strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl")
	}
	var out []rolloutFileCandidate
	add := func(p string) {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return
		}
		var mod int64
		if st, err := os.Stat(p); err == nil {
			mod = st.ModTime().UnixMilli()
		}
		out = append(out, rolloutFileCandidate{abs: p, rel: filepath.ToSlash(rel), modMS: mod})
	}
	sessionsRoot := filepath.Join(root, filepath.FromSlash(s.params.SessionsDir))
	if st, err := os.Stat(sessionsRoot); err == nil && st.IsDir() {
		werr := filepath.WalkDir(sessionsRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // unreadable subtree: skip it, never abort
			}
			if d.IsDir() {
				return nil
			}
			if isRollout(d.Name()) {
				add(p)
			}
			return nil
		})
		if werr != nil {
			return nil, true, "unreadable sessions dir"
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, true, "unreadable sessions dir"
	}
	if strings.TrimSpace(s.params.ArchivedDir) != "" {
		archRoot := filepath.Join(root, filepath.FromSlash(s.params.ArchivedDir))
		if st, err := os.Stat(archRoot); err == nil && st.IsDir() {
			entries, rerr := os.ReadDir(archRoot)
			if rerr == nil {
				for _, e := range entries {
					if !e.IsDir() && isRollout(e.Name()) {
						add(filepath.Join(archRoot, e.Name()))
					}
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out, false, ""
}

// readRolloutHeader reads the first session_meta line of a rollout (up to the
// first 32 lines, bounded) and returns its identity. A rollout without
// session_meta falls back to the uuid in the filename; anything else is not a
// session (ok=false).
func readRolloutHeader(path string) (rolloutHeader, bool) {
	f, err := os.Open(path)
	if err != nil {
		return rolloutHeader{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for i := 0; i < 32 && sc.Scan(); i++ {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) != nil {
			continue
		}
		typ, _ := obj["type"].(string)
		if typ != "session_meta" {
			continue
		}
		payload, _ := obj["payload"].(map[string]any)
		id := strField(payload, "id")
		if id == "" {
			id = strField(payload, "session_id")
		}
		if id == "" {
			break
		}
		parent, name := codexParentAndName(payload)
		return rolloutHeader{SessionID: id, ParentRaw: parent, Subagent: name}, true
	}
	// Fallback: uuid in the filename.
	if m := rolloutUUIDFromFile.FindStringSubmatch(filepath.Base(path)); len(m) == 2 {
		return rolloutHeader{SessionID: m[1]}, true
	}
	return rolloutHeader{}, false
}

// codexParentAndName extracts the sub-agent link + LOCAL-ONLY display name
// from session_meta: parent_thread_id + agent_role/agent_nickname (top-level,
// or nested in source.subagent.thread_spawn for older/other shapes).
func codexParentAndName(payload map[string]any) (parent, name string) {
	if payload == nil {
		return "", ""
	}
	parent = strField(payload, "parent_thread_id")
	role := strField(payload, "agent_role")
	nick := strField(payload, "agent_nickname")
	if src, ok := payload["source"].(map[string]any); ok {
		if sub, ok := src["subagent"].(map[string]any); ok {
			if ts, ok := sub["thread_spawn"].(map[string]any); ok {
				if parent == "" {
					parent = strField(ts, "parent_thread_id")
				}
				if role == "" {
					role = strField(ts, "agent_role")
				}
				if nick == "" {
					nick = strField(ts, "agent_nickname")
				}
			}
		}
	}
	if role != "" {
		name = role
	} else {
		name = nick
	}
	return parent, name
}

// processSession streams ONE rollout file (bufio) and accumulates its state +
// the observed shape. Content/tool arguments are NEVER projected.
func (s *JSONLRolloutScan) processSession(path, rel, sessionID string, shapes map[string]map[string]struct{}) rolloutReading {
	rd := rolloutReading{
		fr: JSONLRolloutFileResult{
			Fuente:    rel,
			SessionID: sessionID,
			AgentID:   agentIDJSONL(s.manifest.Harness, sessionID),
		},
		st: &rolloutSourceState{},
	}
	f, err := os.Open(path)
	if err != nil {
		rd.unreadable = true
		rd.detail = "unreadable rollout"
		return rd
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		raw := sc.Bytes()
		if len(strings.TrimSpace(string(raw))) == 0 {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) != nil {
			continue // D1: malformed line discarded, never raw content in errors
		}
		rd.parsed++
		recordRolloutShape(shapes, obj)
		typ, _ := obj["type"].(string)
		if !knownCodexRecordTypes[typ] {
			rd.unknown++
			continue
		}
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
		payload, _ := obj["payload"].(map[string]any)
		switch typ {
		case "session_meta":
			if cwd := strField(payload, "cwd"); cwd != "" && rd.st.Workspace == "" {
				rd.st.Workspace = cwd
			}
		case "turn_context":
			if cwd := strField(payload, "cwd"); cwd != "" && rd.st.Workspace == "" {
				rd.st.Workspace = cwd
			}
			if m := strField(payload, "model"); m != "" {
				rd.st.Model = m
			}
		case "response_item":
			if pt := strField(payload, "type"); codexToolCallTypes[pt] {
				rd.st.ToolCalls++
			}
		case "token_usage_record":
			if m := strField(payload, "model"); m != "" {
				rd.st.Model = m
			}
			if tu, ok := payload["thread_token_usage"].(map[string]any); ok {
				if in, out, cache, ok := usageNumbers(tu); ok {
					rd.st.threadSeen = true
					rd.st.threadIn, rd.st.threadOut, rd.st.threadCache = in, out, cache
				}
			} else if u, ok := payload["usage"].(map[string]any); ok {
				if in, out, cache, ok := usageNumbers(u); ok {
					rd.st.sumIn += in
					rd.st.sumOut += out
					rd.st.sumCache += cache
				}
			}
		case "event_msg":
			switch strField(payload, "type") {
			case "task_started":
				rd.st.LastTurnEvent = "started"
			case "task_complete":
				rd.st.LastTurnEvent = "complete"
				rd.st.Turns++
				rd.st.TurnError = rolloutErrorPresent(payload)
			case "token_count":
				if info, ok := payload["info"].(map[string]any); ok {
					if tu, ok := info["total_token_usage"].(map[string]any); ok {
						if in, out, cache, ok := usageNumbers(tu); ok {
							rd.st.totalSeen = true
							rd.st.totalIn, rd.st.totalOut, rd.st.totalCache = in, out, cache
						}
					}
				}
			}
		}
	}
	rd.fr.Workspace = rd.st.Workspace
	rd.fr.Model = rd.st.Model
	return rd
}

// recordRolloutShape records the observed shape of one rollout line keyed by
// top-level type (+ "/" + payload.type when present), flattened to depth 4.
func recordRolloutShape(shapes map[string]map[string]struct{}, obj map[string]any) {
	key, _ := obj["type"].(string)
	if p, ok := obj["payload"].(map[string]any); ok {
		if pt, ok := p["type"].(string); ok && pt != "" {
			key += "/" + pt
		}
	}
	set := shapes[key]
	if set == nil {
		set = map[string]struct{}{}
		shapes[key] = set
	}
	flattenKeys(obj, "", 1, set)
}

// usageNumbers reads the token counters of one usage object. ok=false when
// the object has no token fields at all.
func usageNumbers(m map[string]any) (in, out, cache int64, ok bool) {
	if m == nil {
		return 0, 0, 0, false
	}
	has := false
	if _, ok := m["input_tokens"]; ok {
		has = true
		in = asInt64(m["input_tokens"])
	}
	if _, ok := m["output_tokens"]; ok {
		has = true
		out = asInt64(m["output_tokens"])
	}
	if v, ok := m["cached_input_tokens"]; ok {
		has = true
		cache = asInt64(v)
	}
	return in, out, cache, has
}

// rolloutErrorPresent reports whether a task_complete carries a failure
// (payload.error non-empty object/string; absent or null means success).
func rolloutErrorPresent(payload map[string]any) bool {
	v, ok := payload["error"]
	if !ok || v == nil {
		return false
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	if m, ok := v.(map[string]any); ok {
		return len(m) > 0
	}
	return true
}

// strField returns a trimmed string field of a JSON object ("" if absent).
func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

// assemble builds the sample (§1.5/§5) and agent record from the rollout
// state. State derivation uses the REAL turn boundary + outcome fields:
//
//	open turn (task_started without task_complete): OK/turno_en_curso when
//	  fresh (stale_after), else WARNING/running_sin_avance.
//	closed turn with error: CRITICAL/agent_turn_failed when fresh
//	  (stale_after), else OK/historica (opencode's E1 rule).
//	closed turn without error: OK/turno_succeeded.
//	no turn events: OK/actividad_reciente when fresh (active_after), else
//	  OK/historica.
func (s *JSONLRolloutScan) assemble(rd rolloutReading, schemaIssue model.StatusReason, nowMs int64, red *redact.Redactor) (model.Sample, AgentRecord, error) {
	sample := model.Sample{
		AgentID:    rd.fr.AgentID,
		Ts:         nowMs,
		Confidence: model.ConfidenceMeasured, // tokens/model read directly from the rollout
		Attrs:      map[string]any{},
	}
	freshActive := rd.st.LastSeenMS > 0 && nowMs-rd.st.LastSeenMS <= s.th.ActiveAfter.Milliseconds()
	freshStale := rd.st.LastSeenMS > 0 && nowMs-rd.st.LastSeenMS <= s.th.StaleAfter.Milliseconds()
	var par model.EstadoConMotivo
	switch {
	case rd.unreadable:
		par = model.UnknownMotivado(model.ReasonSourceUnreadable)
	case schemaIssue != "":
		par = model.UnknownMotivado(schemaIssue)
	case rd.st.LastTurnEvent == "started":
		if freshStale {
			par = model.OKMotivado("turno_en_curso")
		} else {
			par = model.WarningMotivado("running_sin_avance")
		}
	case rd.st.LastTurnEvent == "complete":
		if rd.st.TurnError {
			if freshStale {
				par = model.CriticalMotivado("agent_turn_failed")
			} else {
				par = model.OKMotivado("historica")
			}
		} else {
			par = model.OKMotivado("turno_succeeded")
		}
	default:
		if freshActive {
			par = model.OKMotivado("actividad_reciente")
		} else {
			par = model.OKMotivado("historica")
		}
	}
	sample.Aplicar(par)

	fields := map[string]any{}
	if rd.st.LastTimestamp != "" {
		fields["timestamp"] = rd.st.LastTimestamp
	}
	in, out, cr := rd.st.tokens()
	if in != 0 || out != 0 || cr != 0 {
		fields["input_tokens"] = in
		fields["output_tokens"] = out
		fields["cache_read_tokens"] = cr
	}
	if rd.fr.Model != "" {
		fields["model"] = rd.fr.Model
	}
	redacted := red.Redact(fields)
	if v, ok := redacted["model"].(string); ok {
		sample.Model = v
	}
	inR := numOfFlat(redacted, "input_tokens")
	outR := numOfFlat(redacted, "output_tokens")
	crR := numOfFlat(redacted, "cache_read_tokens")
	if inR != 0 || outR != 0 {
		total := inR + outR
		sample.Tokens = &total
	}
	attrs := sample.Attrs
	if inR != 0 || outR != 0 {
		attrs["tokens_input"] = inR
		attrs["tokens_output"] = outR
	}
	if crR != 0 {
		attrs["tokens_cache_read"] = crR
	}
	if v, ok := redacted["timestamp"].(string); ok {
		attrs["last_timestamp"] = v
	}
	attrs["session_id"] = rd.fr.SessionID
	if rd.fr.ParentAgentID != "" {
		attrs["parent_agent_id"] = rd.fr.ParentAgentID
	}
	attrs["turns"] = rd.st.Turns
	attrs["tool_calls"] = rd.st.ToolCalls
	if err := sample.Validate(); err != nil {
		return model.Sample{}, AgentRecord{}, fmt.Errorf("parse: sample from %s violates the contract: %w", rd.fr.AgentID, err)
	}
	agent := AgentRecord{
		AgentID:       rd.fr.AgentID,
		Harness:       s.manifest.Harness,
		ParentAgentID: rd.fr.ParentAgentID,
		FirstSeen:     rd.st.FirstSeenMS,
		LastSeen:      rd.st.LastSeenMS,
	}
	return sample, agent, nil
}
