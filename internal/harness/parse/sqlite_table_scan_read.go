package parse

// Reader for sqlite_table_scan (§3.1 v1.5): explicit projection (o) +
// surgical JSON (l/C2/R16) + session_message/session_part time series (R14).
// Content is NEVER projected: the manifest's JSON keys do not include
// content/text/state.input (C3; every key outside the list "does not exist").

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// consumedByTable: the data the parser CONSUMES per table (§3.3 v1.5).
// The projection is this set RESOLVED by the plan + rowid: never SELECT *
// (o) and never columns outside the manifest (raw title/model/text: title is
// not in allow → it is not projected; raw model is projected only in plan B
// for surgical parsing of its declared keys).
var consumedByTable = map[string][]string{
	"session_v2": {"id", "project_id", "parent_id", "directory", "version", "agent",
		"cost", "tokens_input", "tokens_output", "tokens_reasoning",
		"tokens_cache_read", "tokens_cache_write", "time_created", "time_updated",
		"time_busy", "time_idle", "idle_outcome"},
	"session_message": {"id", "session_id", "type", "seq", "time_created", "time_updated"},
	"session_part":    {"message_id", "session_id", "ordinal", "type"},
}

// series is the time series per message/part (R14: session_message is a
// series only — NEVER a source of token/cost aggregates).
type series struct {
	msgs  map[string][]map[string]any // session_id → rows (by rowid asc)
	parts map[string][]map[string]any
}

type colSpec struct {
	name string // projection alias
	kind byte   // 's' string | 'i' int | 'f' float | 'a' any
}

// kindOf assigns the destination type according to the data name (the
// manifest's JSON keys share a vocabulary: tokens_*/time_*/seq → int,
// cost → float).
func kindOf(name string) byte {
	switch {
	case strings.HasPrefix(name, "tokens_"), strings.HasPrefix(name, "time_"), name == "seq":
		return 'i'
	case name == "cost", name == "executed":
		return 'f'
	default:
		return 's'
	}
}

// jsonKeySpec is a surgical key ordered by construction: Field = name of the
// field declared in the manifest (alias in the row, json1, and plan B);
// Column/Path according to §3.3.
type jsonKeySpec struct {
	Field, Column, Path string
}

// buildProjection constructs the list of projection items for a table:
//   - rowid (cursor per source, §5);
//   - the consumed data RESOLVED by the plan (alias = data name);
//   - the json_extract keys: in JSON1 mode as json_extract("col",?)
//     IN the SQL itself (C2: content never enters memory); in plan B the raw
//     source column is projected and parsed surgically in Go (R16).
//
// Returns the projection SQL, scan destinations, and surgical keys per source
// column (for plan B).
func buildProjection(table string, spec SQLiteTableSpec, plan *readingPlan, useJSON1 bool) (string, []colSpec, map[string][]jsonKeySpec, []string /*args*/) {
	var items []string
	var cols []colSpec
	var args []string
	rawBySource := map[string][]jsonKeySpec{}

	items = append(items, `rowid AS "aw_rowid"`)
	cols = append(cols, colSpec{name: "aw_rowid", kind: 'i'})

	// Resolved consumed data, in deterministic order.
	var dataNames []string
	for _, d := range consumedByTable[table] {
		if _, ok := plan.chosen[table][d]; ok {
			dataNames = append(dataNames, d)
		}
	}
	for _, d := range dataNames {
		col := plan.chosen[table][d]
		items = append(items, fmt.Sprintf(`%q AS %q`, col, d))
		cols = append(cols, colSpec{name: d, kind: kindOf(d)})
	}

	// Surgical JSON keys, in deterministic order.
	var jsonFields []string
	for f := range spec.JSONExtract {
		jsonFields = append(jsonFields, f)
	}
	sort.Strings(jsonFields)
	for _, f := range jsonFields {
		key := spec.JSONExtract[f]
		js := jsonKeySpec{Field: f, Column: key.Column, Path: key.Path}
		if useJSON1 {
			items = append(items, fmt.Sprintf(`json_extract(%q, ?) AS %q`, key.Column, f))
			args = append(args, key.Path)
			cols = append(cols, colSpec{name: f, kind: kindOf(f)})
		} else {
			rawBySource[key.Column] = append(rawBySource[key.Column], js)
			// The source column is projected only once, with a reserved alias.
		}
	}
	for src := range rawBySource {
		items = append(items, fmt.Sprintf(`%q AS %q`, src, "aw_json_"+src))
		cols = append(cols, colSpec{name: "aw_json_" + src, kind: 's'})
	}
	return strings.Join(items, ", "), cols, rawBySource, args
}

// queryTable performs the read-only read of a table and returns the rows as
// alias→value maps already coerced (the complete row never leaves here: only
// the projected aliases, §6.2 layer 1 at the extractor's boundary).
func (s *SQLiteScan) queryTable(ctx context.Context, db *sql.DB, table string, spec SQLiteTableSpec, plan *readingPlan, useJSON1 bool) ([]map[string]any, error) {
	proj, cols, rawBySource, args := buildProjection(table, spec, plan, useJSON1)
	q := fmt.Sprintf(`SELECT %s FROM %s ORDER BY rowid`, proj, table)
	if err := assertReadOnlySQL(q); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, q, toArgs(args)...)
	if err != nil {
		return nil, fmt.Errorf("parse: SELECT %s: %w", table, err)
	}
	defer rows.Close()
	dests := make([]any, len(cols))
	for i := range cols {
		dests[i] = new(any)
	}
	var out []map[string]any
	for rows.Next() {
		if err := rows.Scan(dests...); err != nil {
			return nil, fmt.Errorf("parse: scan %s: %w", table, err)
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			v := *(dests[i].(*any))
			if c.name == "aw_rowid" {
				row[c.name] = asInt64(v)
				continue
			}
			if strings.HasPrefix(c.name, "aw_json_") {
				// Plan B (R16): the raw JSON from the source column is parsed
				// HERE, surgically, and ONLY the declared keys pass to the
				// row under their field name; the rest is discarded.
				src := strings.TrimPrefix(c.name, "aw_json_")
				parsed := surgicalParse(asStr(v), rawBySource[src])
				for _, ks := range rawBySource[src] {
					row[ks.Field] = parsed[ks.Field]
				}
				continue
			}
			switch c.kind {
			case 'i':
				row[c.name] = asInt64(v)
			case 'f':
				row[c.name] = asFloat64(v)
			default:
				row[c.name] = asStr(v)
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("parse: rows %s: %w", table, err)
	}
	return out, nil
}

func toArgs(paths []string) []any {
	out := make([]any, len(paths))
	for i, p := range paths {
		out[i] = p
	}
	return out
}

// surgicalParse (C2 plan B): parses ONLY the declared keys of a JSON in
// Go; the rest of the object is discarded immediately (key allowlist).
// Returns map[fieldName]value for the requested keys.
func surgicalParse(data string, keys []jsonKeySpec) map[string]any {
	out := map[string]any{}
	if data == "" {
		return out
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(data), &obj); err != nil {
		return out // unreadable data → empty keys; never a fatal error (§1.1 p6)
	}
	for _, key := range keys {
		out[key.Field] = jsonPathGet(obj, key.Path)
	}
	return out
}

// jsonPathGet traverses a "$.a.b" path within the decoded object.
func jsonPathGet(obj map[string]any, path string) any {
	cur := any(obj)
	for _, seg := range strings.Split(strings.TrimPrefix(path, "$."), ".") {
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

// --- Concrete reads ---

// readSessions reads session_v2 (PRIMARY source of aggregates, R14).
func (s *SQLiteScan) readSessions(ctx context.Context, db *sql.DB, plan *readingPlan, useJSON1 bool) ([]SQLiteSession, error) {
	spec, ok := s.params.Tables["session_v2"]
	if !ok {
		return nil, nil // generic harness without session_v2 (hermes, future)
	}
	rowsMap, err := s.queryTable(ctx, db, "session_v2", spec, plan, useJSON1)
	if err != nil {
		return nil, err
	}
	out := make([]SQLiteSession, 0, len(rowsMap))
	for _, r := range rowsMap {
		sess := SQLiteSession{
			SessionID:        asStr(r["id"]),
			ParentSessionID:  asStr(r["parent_id"]), // D6
			ProjectID:        asStr(r["project_id"]),
			Directory:        asStr(r["directory"]),
			Version:          asStr(r["version"]),
			Agent:            asStr(r["agent"]),
			Cost:             asFloat64(r["cost"]), // D4: 0.0 is valid
			TokensInput:      asInt64(r["tokens_input"]),
			TokensOutput:     asInt64(r["tokens_output"]),
			TokensReasoning:  asInt64(r["tokens_reasoning"]),
			TokensCacheRead:  asInt64(r["tokens_cache_read"]),
			TokensCacheWrite: asInt64(r["tokens_cache_write"]),
			TimeCreated:      asInt64(r["time_created"]),
			TimeUpdated:      asInt64(r["time_updated"]),
			TimeBusy:         asInt64(r["time_busy"]),
			TimeIdle:         asInt64(r["time_idle"]),
			IdleOutcome:      asStr(r["idle_outcome"]),
		}
		// session_v2.model is JSON (real-world finding O5): surgical keys from
		// the manifest (json1 or plan B — both reach the row as aliases).
		if v, ok := r["model_id"]; ok {
			sess.ModelID = asStr(v)
		}
		if v, ok := r["model_provider"]; ok {
			sess.ModelProvider = asStr(v)
		}
		if v, ok := r["model_variant"]; ok {
			sess.ModelVariant = asStr(v) // [TO VERIFY] presence across builds
		}
		out = append(out, sess)
	}
	return out, nil
}

// readSeries reads session_message/session_part (time series R14; tool
// activity E1). It also returns the maximum rowid cursor per table (§5).
func (s *SQLiteScan) readSeries(ctx context.Context, db *sql.DB, plan *readingPlan, useJSON1 bool) (*series, map[string]int64, error) {
	sr := &series{msgs: map[string][]map[string]any{}, parts: map[string][]map[string]any{}}
	cursors := map[string]int64{}
	for _, table := range []string{"session_message", "session_part"} {
		spec, ok := s.params.Tables[table]
		if !ok {
			continue
		}
		rowsMap, err := s.queryTable(ctx, db, table, spec, plan, useJSON1)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rowsMap {
			if rid := asInt64(r["aw_rowid"]); rid > cursors[table] {
				cursors[table] = rid
			}
			switch table {
			case "session_message":
				sid := asStr(r["session_id"])
				sr.msgs[sid] = append(sr.msgs[sid], r)
			case "session_part":
				sid := asStr(r["session_id"])
				sr.parts[sid] = append(sr.parts[sid], r)
			}
		}
	}
	return sr, cursors, nil
}

// applySeries applies the time series to a session (E1, O6): running parts /
// tool calls / last seq. Per-message tokens are NEVER added to the session's
// tokens (R14: the aggregates live in session_v2 columns).
func applySeries(sess *SQLiteSession, sr *series) {
	for _, p := range sr.parts[sess.SessionID] {
		if asStr(p["type"]) == "tool" {
			sess.ToolCalls++
		}
		if asStr(p["state_status"]) == "running" {
			sess.PartsRunning++
		}
	}
	for _, m := range sr.msgs[sess.SessionID] {
		sess.SeqLast = asInt64(m["seq"])
	}
}

// --- Value coercions (SQLite is dynamic: json_extract returns the JSON
// value's type) ---

func asInt64(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case int32:
		return int64(t)
	case float64:
		return int64(t)
	case float32:
		return int64(t)
	case string:
		var n int64
		_, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n)
		if err != nil {
			return 0
		}
		return n
	case []byte:
		return asInt64(string(t))
	case nil:
		return 0
	default:
		return 0
	}
}

func asFloat64(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
	case int64:
		return float64(t)
	case int:
		return float64(t)
	case int32:
		return float64(t)
	case string:
		var f float64
		_, err := fmt.Sscanf(strings.TrimSpace(t), "%g", &f)
		if err != nil {
			return 0
		}
		return f
	case []byte:
		return asFloat64(string(t))
	case nil:
		return 0
	default:
		return 0
	}
}

func asStr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

// numOf/strOf read fields that are ALREADY redacted (everything reaching the
// sample passes through redact, §6.2).
func numOf(m map[string]any, k string) (int64, bool) {
	v, ok := m[k]
	if !ok {
		return 0, false
	}
	return asInt64(v), true
}

func strOf(m map[string]any, k string) string {
	return asStr(m[k])
}
