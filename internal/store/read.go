// Lecturas del buffer para la CLI (paso 5, §12): status/doctor/export abren
// el buffer en ModeReadOnly (D5: la BD es la interfaz — NUNCA loopback, D5)
// y consultan AQUÍ. Ninguna función de este archivo escribe: la historia en
// samples no se reescribe (C1 — la re-evaluación stale/daemon_not_running es
// de PRESENTACIÓN y vive en internal/cli).
//
// El motivo del estado (§1.5) se recupera de attrs ("status_reason", §5 —
// PersistCycle lo garantiza incluso para parsers que no lo trajeron).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// AgentView es una fila de agents con su ÚLTIMA muestra (§5): la base de la
// vista de status y de doctor (C1: la evaluación en lectura se hace sobre la
// última muestra, sin tocar la historia).
type AgentView struct {
	AgentID       string
	Harness       string
	Version       string // vacío = sin versión inferida
	ProjectHash   string // HMAC local (§6.2); jamás ruta/slug en claro
	ParentAgentID string // D6/X2: vacío = NULL = sesión raíz
	FirstSeen     int64  // epoch ms
	LastSeen      int64  // epoch ms

	HasSample        bool
	SampleTS         int64 // epoch ms de la última muestra
	SampleModel      string
	SampleTokens     *int64 // tokens de la última muestra (in+out)
	SampleEstado     string // 'OK'|'WARNING'|'CRITICAL'|'UNKNOWN' (persistido, §1.5)
	SampleConfidence string
	SampleReason     string // attrs.status_reason (§5; vacío si la muestra no lo trajo)
	SampleAttrsJSON  string // JSON crudo (paso 5 lo decodifica; nunca se re-redacta)
}

// LoadAgentViews lee TODOS los agents con su última muestra (§5). El filtro
// por ventana/harness/raíz es de presentación (cli): la consulta devuelve el
// inventario completo — el volumen esperado (≈ sesiones activas + hijos)
// cabe holgadamente en el presupuesto de la CLI.
func (s *Store) LoadAgentViews(ctx context.Context) ([]AgentView, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.agent_id, a.harness, COALESCE(a.version, ''), COALESCE(a.project_hash, ''),
		       COALESCE(a.parent_agent_id, ''), a.first_seen, a.last_seen,
		       sm.ts, COALESCE(sm.model, ''), sm.tokens, sm.estado, sm.confidence,
		       COALESCE(sm.attrs, '')
		FROM agents a
		LEFT JOIN samples sm ON sm.id = (
			-- "última muestra" del agente: ORDER BY ts DESC, id DESC LIMIT 1
			-- (desempate por id ante ts iguales) usa el índice
			-- idx_samples_agent_ts (agent_id, ts DESC); ORDER BY id DESC era
			-- O(k log k) por agente al no matchear el índice.
			SELECT id FROM samples WHERE agent_id = a.agent_id
			ORDER BY ts DESC, id DESC LIMIT 1
		)
		ORDER BY a.harness, a.last_seen DESC, a.agent_id`)
	if err != nil {
		return nil, fmt.Errorf("store: inventario de agents: %w", err)
	}
	defer rows.Close()
	var out []AgentView
	for rows.Next() {
		var v AgentView
		var estado, confidence sql.NullString
		var tokens sql.NullInt64
		var ts sql.NullInt64
		var attrs sql.NullString
		if err := rows.Scan(&v.AgentID, &v.Harness, &v.Version, &v.ProjectHash,
			&v.ParentAgentID, &v.FirstSeen, &v.LastSeen,
			&ts, &v.SampleModel, &tokens, &estado, &confidence, &attrs); err != nil {
			return nil, fmt.Errorf("store: escaneando agent view: %w", err)
		}
		if ts.Valid {
			v.HasSample = true
			v.SampleTS = ts.Int64
			if tokens.Valid {
				t := tokens.Int64
				v.SampleTokens = &t
			}
			v.SampleEstado = estado.String
			v.SampleConfidence = confidence.String
		}
		if attrs.Valid && attrs.String != "" {
			v.SampleAttrsJSON = attrs.String
			v.SampleReason = attrStatusReason(attrs.String)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// attrStatusReason extrae status_reason de attrs (§5) sin decodificar todo el
// mapa cuando no hace falta (los attrs son solo-métricas, ≤ 8 KB).
func attrStatusReason(attrsJSON string) string {
	var m map[string]any
	if json.Unmarshal([]byte(attrsJSON), &m) != nil {
		return ""
	}
	if v, ok := m["status_reason"].(string); ok {
		return v
	}
	return ""
}

// ParseAttrsJSON decodifica attrs de una muestra a mapa (export/status).
func ParseAttrsJSON(attrsJSON string) map[string]any {
	if strings.TrimSpace(attrsJSON) == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(attrsJSON), &m) != nil {
		return nil
	}
	return m
}

// StatusReasonOf extrae status_reason de attrs (§5; "" si no está).
func StatusReasonOf(attrsJSON string) string { return attrStatusReason(attrsJSON) }

// WindowTotals es el consumo de un agente dentro de una ventana (§1.5/A3):
// tokens (in+out) y costo sumados de samples_rollup con bucket_start >= since.
type WindowTotals struct {
	TokensIn  int64
	TokensOut int64
	Cost      float64
	HasCost   bool
}

// Tokens devuelve el total in+out.
func (w WindowTotals) Tokens() int64 { return w.TokensIn + w.TokensOut }

// WindowTotalsByAgent suma el rollup dentro de la ventana POR agente (§5:
// samples_rollup es la serie horaria que sobrevive a la poda del crudo, C5).
func (s *Store) WindowTotalsByAgent(ctx context.Context, sinceMS int64) (map[string]WindowTotals, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_id, COALESCE(sum(tokens_in), 0), COALESCE(sum(tokens_out), 0),
		       sum(cost_usd), count(cost_usd)
		FROM samples_rollup WHERE bucket_start >= ? GROUP BY agent_id`, sinceMS)
	if err != nil {
		return nil, fmt.Errorf("store: ventana de rollup por agente: %w", err)
	}
	defer rows.Close()
	out := map[string]WindowTotals{}
	for rows.Next() {
		var id string
		var w WindowTotals
		var nCost int
		if err := rows.Scan(&id, &w.TokensIn, &w.TokensOut, &w.Cost, &nCost); err != nil {
			return nil, fmt.Errorf("store: escaneando ventana de rollup: %w", err)
		}
		w.HasCost = nCost > 0
		out[id] = w
	}
	return out, rows.Err()
}

// WindowTotalsAll suma el rollup dentro de la ventana SIN desglose por agente
// (resumen superior de status: "¿cuántos agentes tengo y cuánto consumieron?").
func (s *Store) WindowTotalsAll(ctx context.Context, sinceMS int64) (WindowTotals, error) {
	var w WindowTotals
	var nCost int
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(sum(tokens_in), 0), COALESCE(sum(tokens_out), 0),
		       sum(cost_usd), count(cost_usd)
		FROM samples_rollup WHERE bucket_start >= ?`, sinceMS).
		Scan(&w.TokensIn, &w.TokensOut, &w.Cost, &nCost)
	if err != nil {
		return WindowTotals{}, fmt.Errorf("store: ventana de rollup total: %w", err)
	}
	w.HasCost = nCost > 0
	return w, nil
}

// MetaAll lee TODO meta (§5): daemon_pid, last_reconcile, hash_key_id,
// host_id, schema_version, install_uid — doctor y status lo consumen.
func (s *Store) MetaAll(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return nil, fmt.Errorf("store: leyendo meta: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("store: escaneando meta: %w", err)
		}
		out[k] = v
	}
	return out, rows.Err()
}

// LoadSchemaObservations lee schema_observations (A1, §5): el insumo de
// doctor para reportar schema_unverified/schema_drift por harness.
func (s *Store) LoadSchemaObservations(ctx context.Context) ([]SchemaObsRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT harness, strategy, schema_hash, first_seen, last_seen, sample_ok, sample_unknown
		FROM schema_observations ORDER BY harness, last_seen DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: leyendo schema_observations: %w", err)
	}
	defer rows.Close()
	var out []SchemaObsRow
	for rows.Next() {
		var o SchemaObsRow
		if err := rows.Scan(&o.Harness, &o.Strategy, &o.SchemaHash, &o.FirstSeen,
			&o.LastSeen, &o.SampleOK, &o.SampleUnknown); err != nil {
			return nil, fmt.Errorf("store: escaneando schema_observations: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// LoadAllCursors lee TODAS las filas de cursors (§5). El daemon las cachea
// en memoria (§9.4): es el ÚNICO escritor de la tabla (C2: un daemon por
// usuario; la CLI abre el buffer en solo lectura), así que la caché no puede
// quedar obsoleta — se carga UNA vez al arrancar y se actualiza con las
// filas que el propio daemon escribe.
//
// La lectura por lotes (LoadCursors) se eliminated: una consulta por ciclo
// del event path era el mayor coste de CPU de la tormenta de eventos — la
// sentencia SQL se compilaba de nuevo en cada llamada (la lista IN cambia
// con el número de fuentes) y eso es CPU puro, no I/O.
func (s *Store) LoadAllCursors(ctx context.Context) (map[string]CursorRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT fuente, cursor, COALESCE(inode, ''), updated_at FROM cursors`)
	if err != nil {
		return nil, fmt.Errorf("store: leyendo cursors: %w", err)
	}
	defer rows.Close()
	out := map[string]CursorRow{}
	for rows.Next() {
		var row CursorRow
		if err := rows.Scan(&row.Fuente, &row.Cursor, &row.Inode, &row.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: escaneando cursors: %w", err)
		}
		out[row.Fuente] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: leyendo cursors: %w", err)
	}
	return out, nil
}

// CursorStats resume cursors (§5) para doctor: nº de fuentes por harness
// (el prefijo agent_id no está en cursors; el harness se deriva de la fuente
// a través de los parsers — doctor reporta el total y la frescura máxima).
type CursorStats struct {
	Total       int
	NewestAt    int64 // epoch ms del updated_at más reciente (0 = sin cursores)
	OldestAt    int64
	StaleSource string // fuente del cursor más viejo (ruta-segura C4: hasheada, depurable sin exponer proyectos)
}

// LoadCursorStats lee el resumen de cursors (§5, C4: fuente = ruta relativa
// con slug hasheado — depurable, jamás ruta en claro). SQL agregado: count +
// min + max en UNA pasada del índice, sin cargar filas en memoria; la fuente
// del cursor más viejo sale de la subconsulta (rowid como desempate
// determinista ante updated_at iguales).
func (s *Store) LoadCursorStats(ctx context.Context) (CursorStats, error) {
	stats := CursorStats{}
	var fuente sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(min(updated_at), 0), COALESCE(max(updated_at), 0),
		       (SELECT fuente FROM cursors ORDER BY updated_at ASC, rowid ASC LIMIT 1)
		FROM cursors`).
		Scan(&stats.Total, &stats.OldestAt, &stats.NewestAt, &fuente)
	if err != nil {
		return stats, fmt.Errorf("store: leyendo cursors: %w", err)
	}
	stats.StaleSource = fuente.String
	return stats, nil
}

// OutboxStats resume sync_outbox (§5) para doctor (salud del buffer).
type OutboxStats struct {
	Total   int
	Pending int // sent_at NULL (hito 1: sin push, todo queda pendiente)
}

// LoadOutboxStats lee el resumen de sync_outbox (§5).
func (s *Store) LoadOutboxStats(ctx context.Context) (OutboxStats, error) {
	stats := OutboxStats{}
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*), sum(CASE WHEN sent_at IS NULL THEN 1 ELSE 0 END)
		FROM sync_outbox`).
		Scan(&stats.Total, &stats.Pending)
	if err != nil {
		if err == sql.ErrNoRows {
			return stats, nil
		}
		return stats, fmt.Errorf("store: leyendo sync_outbox: %w", err)
	}
	return stats, nil
}

// ExportSampleRow es una muestra cruda para `export` (§7/A3: histórico
// completo fuera de la ventana activa; solo-métricas ya redactadas — NADA se
// re-resuelve: project_hash va como hash, §6.2).
type ExportSampleRow struct {
	ID         int64
	AgentID    string
	Harness    string // del join con agents
	Ts         int64  // epoch ms
	Model      string
	Tokens     sql.NullInt64
	Estado     string
	Confidence string
	AttrsJSON  string // ya redactado en la escritura (§6.2); se exporta tal cual
}

// ExportRollupRow es una fila de samples_rollup para `export` (C5).
type ExportRollupRow struct {
	BucketStart int64
	AgentID     string
	Harness     string
	TokensIn    int64
	TokensOut   int64
	Cost        sql.NullFloat64
	MaxEstado   string
	Samples     int
}

// ExportFilters filtra el volcado (§7): por harness exacto, por substring de
// agent_id y por rango de fechas (epoch ms inclusive). Cero valores = sin filtro.
type ExportFilters struct {
	Harness  string
	AgentSub string
	SinceMS  int64 // 0 = sin límite inferior
	UntilMS  int64 // 0 = sin límite superior
}

// LoadExportSamples lee samples con filtros (A3: histórico completo fuera de
// la ventana activa). until > 0 filtra ts <= until.
func (s *Store) LoadExportSamples(ctx context.Context, f ExportFilters) ([]ExportSampleRow, error) {
	q := strings.Builder{}
	q.WriteString(`
		SELECT sm.id, sm.agent_id, a.harness, sm.ts, COALESCE(sm.model, ''), sm.tokens,
		       sm.estado, sm.confidence, COALESCE(sm.attrs, '')
		FROM samples sm JOIN agents a ON a.agent_id = sm.agent_id
		WHERE 1 = 1`)
	var args []any
	if f.Harness != "" {
		q.WriteString(` AND a.harness = ?`)
		args = append(args, f.Harness)
	}
	if f.AgentSub != "" {
		q.WriteString(` AND sm.agent_id LIKE ?`)
		args = append(args, "%"+f.AgentSub+"%")
	}
	if f.SinceMS > 0 {
		q.WriteString(` AND sm.ts >= ?`)
		args = append(args, f.SinceMS)
	}
	if f.UntilMS > 0 {
		q.WriteString(` AND sm.ts <= ?`)
		args = append(args, f.UntilMS)
	}
	q.WriteString(` ORDER BY sm.ts, sm.id`)
	rows, err := s.db.QueryContext(ctx, q.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("store: export samples: %w", err)
	}
	defer rows.Close()
	var out []ExportSampleRow
	for rows.Next() {
		var r ExportSampleRow
		var attrs sql.NullString
		if err := rows.Scan(&r.ID, &r.AgentID, &r.Harness, &r.Ts, &r.Model,
			&r.Tokens, &r.Estado, &r.Confidence, &attrs); err != nil {
			return nil, fmt.Errorf("store: escaneando export sample: %w", err)
		}
		r.AttrsJSON = attrs.String
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadExportRollup lee samples_rollup con filtros (C5: serie larga que
// sobrevive a la poda del crudo a 7 días).
func (s *Store) LoadExportRollup(ctx context.Context, f ExportFilters) ([]ExportRollupRow, error) {
	q := strings.Builder{}
	q.WriteString(`
		SELECT r.bucket_start, r.agent_id, a.harness, r.tokens_in, r.tokens_out,
		       r.cost_usd, r.max_estado, r.samples
		FROM samples_rollup r JOIN agents a ON a.agent_id = r.agent_id
		WHERE 1 = 1`)
	var args []any
	if f.Harness != "" {
		q.WriteString(` AND a.harness = ?`)
		args = append(args, f.Harness)
	}
	if f.AgentSub != "" {
		q.WriteString(` AND r.agent_id LIKE ?`)
		args = append(args, "%"+f.AgentSub+"%")
	}
	if f.SinceMS > 0 {
		q.WriteString(` AND r.bucket_start >= ?`)
		args = append(args, f.SinceMS)
	}
	if f.UntilMS > 0 {
		q.WriteString(` AND r.bucket_start <= ?`)
		args = append(args, f.UntilMS)
	}
	q.WriteString(` ORDER BY r.bucket_start, r.agent_id`)
	rows, err := s.db.QueryContext(ctx, q.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("store: export rollup: %w", err)
	}
	defer rows.Close()
	var out []ExportRollupRow
	for rows.Next() {
		var r ExportRollupRow
		if err := rows.Scan(&r.BucketStart, &r.AgentID, &r.Harness, &r.TokensIn,
			&r.TokensOut, &r.Cost, &r.MaxEstado, &r.Samples); err != nil {
			return nil, fmt.Errorf("store: escaneando export rollup: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadExportAgents lee el inventario de agents para el volcado (§5; D6/X2:
// parent_agent_id viaja — la relación la resuelve quien consume). El rango
// de fechas aplica sobre la ACTIVIDAD del agente (last_seen >= since y
// first_seen <= until): un agente sin actividad en el rango no sale.
func (s *Store) LoadExportAgents(ctx context.Context, f ExportFilters) ([]AgentRow, error) {
	q := strings.Builder{}
	q.WriteString(`
		SELECT agent_id, harness, COALESCE(version, ''), COALESCE(project_hash, ''),
		       COALESCE(parent_agent_id, ''), first_seen, last_seen
		FROM agents WHERE 1 = 1`)
	var args []any
	if f.Harness != "" {
		q.WriteString(` AND harness = ?`)
		args = append(args, f.Harness)
	}
	if f.AgentSub != "" {
		q.WriteString(` AND agent_id LIKE ?`)
		args = append(args, "%"+f.AgentSub+"%")
	}
	if f.SinceMS > 0 {
		q.WriteString(` AND last_seen >= ?`)
		args = append(args, f.SinceMS)
	}
	if f.UntilMS > 0 {
		q.WriteString(` AND first_seen <= ?`)
		args = append(args, f.UntilMS)
	}
	q.WriteString(` ORDER BY harness, agent_id`)
	rows, err := s.db.QueryContext(ctx, q.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("store: export agents: %w", err)
	}
	defer rows.Close()
	var out []AgentRow
	for rows.Next() {
		var a AgentRow
		if err := rows.Scan(&a.AgentID, &a.Harness, &a.Version, &a.ProjectHash,
			&a.ParentAgentID, &a.FirstSeen, &a.LastSeen); err != nil {
			return nil, fmt.Errorf("store: escaneando export agent: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
