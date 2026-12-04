package parse

// Lector de sqlite_table_scan (§3.1 v1.5): proyección explícita (o) + json
// quirúrgico (l/C2/R16) + serie temporal session_message/session_part (R14).
// Contenido JAMÁS proyectado: las claves json del manifiesto no incluyen
// content/text/state.input (C3; toda clave fuera de la lista "no existe").

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// consumedByTable: los datos que el parser CONSUME por tabla (§3.3 v1.5).
// La proyección es este conjunto RESUELTO por el plan + rowid: jamás SELECT *
// (o) y jamás columnas fuera del manifiesto (title/model bruto/texto: title no
// está en allow → no se proyecta; model bruto solo se proyecta en plan B para
// el parseo quirúrgico de sus claves declaradas).
var consumedByTable = map[string][]string{
	"session_v2": {"id", "project_id", "parent_id", "directory", "version", "agent",
		"cost", "tokens_input", "tokens_output", "tokens_reasoning",
		"tokens_cache_read", "tokens_cache_write", "time_created", "time_updated",
		"time_busy", "time_idle", "idle_outcome"},
	"session_message": {"id", "session_id", "type", "seq", "time_created", "time_updated"},
	"session_part":    {"message_id", "session_id", "ordinal", "type"},
}

// series es la serie temporal por mensaje/part (R14: session_message solo
// serie — NUNCA fuente de agregados de tokens/costo).
type series struct {
	msgs  map[string][]map[string]any // session_id → filas (por rowid asc)
	parts map[string][]map[string]any
}

type colSpec struct {
	name string // alias de proyección
	kind byte   // 's' string | 'i' int | 'f' float | 'a' any
}

// kindOf asigna el tipo de destino según el nombre del dato (los json keys del
// manifiesto comparten el vocabulario: tokens_*/time_*/seq → int, cost → float).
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

// jsonKeySpec es una clave quirúrgica ordenada por construcción: Field = nombre
// del campo declarado en el manifiesto (alias en la fila, json1 y plan B);
// Column/Path según §3.3.
type jsonKeySpec struct {
	Field, Column, Path string
}

// buildProjection construye la lista de ítems de proyección para una tabla:
//   - rowid (cursor por fuente, §5);
//   - los datos consumidos RESUELTOS por el plan (alias = nombre del dato);
//   - las claves json_extract: en modo JSON1 como json_extract("col",?)
//     EN la propia SQL (C2: contenido jamás en memoria); en plan B se proyecta
//     la columna fuente cruda y se parsea quirúrgicamente en Go (R16).
//
// Devuelve la SQL de proyección, los destinos de scan y las claves quirúrgicas
// por columna fuente (para plan B).
func buildProjection(table string, spec SQLiteTableSpec, plan *readingPlan, useJSON1 bool) (string, []colSpec, map[string][]jsonKeySpec, []string /*args*/) {
	var items []string
	var cols []colSpec
	var args []string
	rawBySource := map[string][]jsonKeySpec{}

	items = append(items, `rowid AS "aw_rowid"`)
	cols = append(cols, colSpec{name: "aw_rowid", kind: 'i'})

	// Datos consumidos resueltos, en orden determinista.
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

	// Claves json quirúrgicas, en orden determinista.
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
			// La columna fuente se proyecta una sola vez, con alias reservado.
		}
	}
	for src := range rawBySource {
		items = append(items, fmt.Sprintf(`%q AS %q`, src, "aw_json_"+src))
		cols = append(cols, colSpec{name: "aw_json_" + src, kind: 's'})
	}
	return strings.Join(items, ", "), cols, rawBySource, args
}

// queryTable ejecuta la lectura readonly de una tabla y devuelve las filas como
// mapas alias→valor ya coaccionados (fila completa nunca sale de aquí: solo los
// alias proyectados, §6.2 capa 1 en la frontera del extractor).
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
				// Plan B (R16): el JSON crudo de la columna fuente se parsea
				// AQUÍ, quirúrgicamente, y SOLO las claves declaradas pasan a
				// la fila bajo su nombre de campo; el resto se descarta.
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

// surgicalParse (C2 plan B): parsea SOLO las claves declaradas de un JSON en
// Go; el resto del objeto se descarta inmediatamente (allowlist de claves).
// Devuelve map[fieldName]valor para las claves pedidas.
func surgicalParse(data string, keys []jsonKeySpec) map[string]any {
	out := map[string]any{}
	if data == "" {
		return out
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(data), &obj); err != nil {
		return out // dato ilegible → claves vacías; nunca error fatal (§1.1 p6)
	}
	for _, key := range keys {
		out[key.Field] = jsonPathGet(obj, key.Path)
	}
	return out
}

// jsonPathGet baja por una ruta "$.a.b" dentro del objeto decodificado.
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

// --- Lecturas concretas ---

// readSessions lee session_v2 (fuente PRIMARY de agregados, R14).
func (s *SQLiteScan) readSessions(ctx context.Context, db *sql.DB, plan *readingPlan, useJSON1 bool) ([]SQLiteSession, error) {
	spec, ok := s.params.Tables["session_v2"]
	if !ok {
		return nil, nil // harness genérico sin session_v2 (hermes, futuro)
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
			Cost:             asFloat64(r["cost"]), // D4: 0.0 válido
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
		// session_v2.model es JSON (hallazgo real O5): claves quirúrgicas del
		// manifiesto (json1 o plan B — ambas caen en la fila como alias).
		if v, ok := r["model_id"]; ok {
			sess.ModelID = asStr(v)
		}
		if v, ok := r["model_provider"]; ok {
			sess.ModelProvider = asStr(v)
		}
		if v, ok := r["model_variant"]; ok {
			sess.ModelVariant = asStr(v) // [A VERIFICAR] presencia entre builds
		}
		out = append(out, sess)
	}
	return out, nil
}

// readSeries lee session_message/session_part (serie temporal R14; actividad
// de tools E1). Devuelve también el cursor rowid máx por tabla (§5).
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

// applySeries aplica la serie temporal a una sesión (E1, O6): partes running /
// tool calls / último seq. Los tokens por mensaje NUNCA se suman a los de la
// sesión (R14: los agregados viven en columnas de session_v2).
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

// --- Coacciones de valores (SQLite es dinámico: json_extract devuelve el tipo
// del valor JSON) ---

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

// numOf/strOf leen campos YA redactados (todo lo que llega a la muestra pasa
// por redact, §6.2).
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
