// Escritura de muestras del paso 4 (§12, TODO(M1.4)): agents (upsert con
// parent_agent_id D6/X2), samples (contrato §1.5 ya validado por
// model.Sample.Validate), cursors (por fuente, C4), sync_outbox (payload
// truncado a 8 KB, S6a), samples_rollup (deltas horarios, C5/§6.1) y
// schema_observations (A1). UNA transacción del escritor único (C2: el lock
// del daemon es del archivo daemon.lock, jamás del SQLite): sample + rollup
// + outbox se commit-ean atómicamente.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/duvango/mirlum/internal/harness/model"
)

// AgentRow es una fila de agents (§5) — el registro que los parsers emiten
// (parse.AgentRecord/SQLiteAgentRecord).
type AgentRow struct {
	AgentID       string
	Harness       string
	Version       string
	ProjectHash   string // HMAC local (§6.2); jamás ruta/slug en claro
	ParentAgentID string // D6/X2: vacío = NULL = sesión raíz
	FirstSeen     int64  // epoch ms
	LastSeen      int64  // epoch ms
}

// CursorRow es una fila de cursors (§5): fuente-segura (ruta relativa con
// slug hasheado / hash de root, C4), cursor (offset | rowid) e inodo/file-id.
type CursorRow struct {
	Fuente    string
	Cursor    string
	Inode     string
	UpdatedAt int64
}

// SchemaObsRow es una observación de shape (A1, §5 schema_observations): los
// contadores son DELTAS a sumar (last_seen/first_seen se max-ean/min-ean).
type SchemaObsRow struct {
	Harness       string
	Strategy      string
	SchemaHash    string
	FirstSeen     int64
	LastSeen      int64
	SampleOK      int
	SampleUnknown int
}

// RollupDelta es la contribución de UNA muestra al rollup horario (C5/§6.1):
// el agregador convierte los ACUMULADOS por sesión de los parsers en
// DELTAS del periodo (ver internal/aggregate: la política de conversión).
// UNKNOWN no compite en max_estado (model.Estado.Severity: -1) y solo suma en
// el conteo — "UNKNOWN se cuenta aparte" (§5).
type RollupDelta struct {
	BucketStart int64 // epoch ms alineado a 1 hora
	AgentID     string
	TokensIn    int64
	TokensOut   int64
	CostUSD     *float64 // nil = la fuente no da costo (cost_source: none, H3)
	MaxEstado   model.Estado
	Samples     int
}

// ValidateSample aplica el contrato §1.5 antes de persistir (defensa en
// profundidad: el modelo ya valida; el store no acepta muestras inválidas).
func ValidateSample(s model.Sample) error {
	return s.Validate()
}

// PersistCycle escribe UN ciclo del pipeline de forma atómica: agents
// (upsert), samples (insert), cursors (upsert), rollup (upsert de deltas),
// schema_observations (upsert de deltas), sync_outbox (insert con payload
// truncado a 8 KB) y agent_locations (upsert LOCAL-ONLY, v1.6 — variadic:
// los callers existentes no cambian). attrs se serializa dentro de la tx; el
// payload del outbox sale de la MISMA muestra ya persistida (sync_seq =
// samples.id).
func (s *Store) PersistCycle(
	ctx context.Context,
	agents []AgentRow,
	samples []model.Sample,
	cursors []CursorRow,
	rollups []RollupDelta,
	obs []SchemaObsRow,
	outboxPayload func(seq int64, sample model.Sample) (kind string, payload string, err error),
	locations ...AgentLocationRow,
) error {
	if s.mode != ModeWriter {
		return ErrReadOnly
	}
	// Validación del contrato ANTES de abrir la tx (fail-fast sin rollback
	// de medio ciclo). Además, §5: attrs "incluye status_reason" — el motivo
	// del estado DEBE ser recuperable en lectura (paso 5: status/doctor
	// muestran el estado CON su motivo, §1.5); si el parser no lo trajo en
	// attrs, el store lo añade aquí (la historia queda con motivo completo).
	for i := range samples {
		if samples[i].Reason != "" && samples[i].Attrs["status_reason"] == nil {
			aug := make(map[string]any, len(samples[i].Attrs)+1)
			for k, v := range samples[i].Attrs {
				aug[k] = v
			}
			aug["status_reason"] = samples[i].Reason
			samples[i].Attrs = aug
		}
		if err := samples[i].Validate(); err != nil {
			return fmt.Errorf("store: muestra %d viola el contrato §1.5: %w", i, err)
		}
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		// agents: upsert. version/project_hash/parent solo se actualizan si
		// el valor nuevo NO está vacío (un "" del parser es "no visto en
		// este ciclo", no "borrar el dato": p. ej. parent colgante conserva
		// el enlace verificado anterior, D6/X2; project_hash: el cwd llega
		// por línea — un ciclo sin líneas cwd no pierde el hash previo).
		for _, a := range agents {
			if _, err := tx.Exec(`INSERT INTO agents
				(agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen)
				VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?)
				ON CONFLICT(agent_id) DO UPDATE SET
					version = CASE WHEN excluded.version IS NOT NULL THEN excluded.version ELSE agents.version END,
					project_hash = CASE WHEN excluded.project_hash IS NOT NULL THEN excluded.project_hash ELSE agents.project_hash END,
					parent_agent_id = CASE WHEN excluded.parent_agent_id IS NOT NULL THEN excluded.parent_agent_id ELSE agents.parent_agent_id END,
					first_seen = min(agents.first_seen, excluded.first_seen),
					last_seen = max(agents.last_seen, excluded.last_seen)`,
				a.AgentID, a.Harness, a.Version, a.ProjectHash, a.ParentAgentID, a.FirstSeen, a.LastSeen); err != nil {
				return fmt.Errorf("store: upsert agent %s: %w", a.AgentID, err)
			}
		}
		// samples + sync_outbox (el seq es el id autoincrement de la muestra).
		for _, sm := range samples {
			var attrsJSON any
			if len(sm.Attrs) > 0 {
				b, err := json.Marshal(sm.Attrs)
				if err != nil {
					return fmt.Errorf("store: attrs de %s no serializables: %w", sm.AgentID, err)
				}
				attrsJSON = string(b)
			}
			var tokens any
			if sm.Tokens != nil {
				tokens = *sm.Tokens
			}
			var modelv any
			if sm.Model != "" {
				modelv = sm.Model
			}
			res, err := tx.Exec(`INSERT INTO samples (agent_id, ts, model, tokens, estado, confidence, attrs)
				VALUES (?, ?, ?, ?, ?, ?, ?)`,
				sm.AgentID, sm.Ts, modelv, tokens, string(sm.Estado), string(sm.Confidence), attrsJSON)
			if err != nil {
				return fmt.Errorf("store: insert sample de %s: %w", sm.AgentID, err)
			}
			if outboxPayload != nil {
				seq, err := res.LastInsertId()
				if err != nil {
					return fmt.Errorf("store: sync_seq de %s: %w", sm.AgentID, err)
				}
				kind, payload, err := outboxPayload(seq, sm)
				if err != nil {
					return fmt.Errorf("store: payload outbox de %s: %w", sm.AgentID, err)
				}
				// §5/S6a: el payload del outbox llega SIEMPRE truncado a
				// 8 KB con marcador (TruncatePayload: JSON válido).
				if _, err := tx.Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at)
					VALUES (?, ?, ?, ?)`, seq, kind, TruncatePayload([]byte(payload), model.AttrsBytesMax), sm.Ts); err != nil {
					return fmt.Errorf("store: insert outbox seq=%d: %w", seq, err)
				}
			}
		}
		// cursors: upsert por fuente (§5).
		for _, c := range cursors {
			if _, err := tx.Exec(`INSERT INTO cursors (fuente, cursor, inode, updated_at)
				VALUES (?, ?, NULLIF(?, ''), ?)
				ON CONFLICT(fuente) DO UPDATE SET
					cursor = excluded.cursor,
					inode = CASE WHEN excluded.inode IS NOT NULL THEN excluded.inode ELSE cursors.inode END,
					updated_at = excluded.updated_at`,
				c.Fuente, c.Cursor, c.Inode, c.UpdatedAt); err != nil {
				return fmt.Errorf("store: upsert cursor %s: %w", c.Fuente, err)
			}
		}
		// samples_rollup: upsert de DELTAS (sumar en el bucket; max_estado
		// por severidad OK < WARNING < CRITICAL, UNKNOWN cuenta aparte — §5).
		for _, r := range rollups {
			if err := upsertRollup(tx, r); err != nil {
				return err
			}
		}
		// schema_observations: upsert de deltas (A1, §9.5).
		for _, o := range obs {
			if _, err := tx.Exec(`INSERT INTO schema_observations
				(harness, strategy, schema_hash, first_seen, last_seen, sample_ok, sample_unknown)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(harness, strategy, schema_hash) DO UPDATE SET
					first_seen = min(schema_observations.first_seen, excluded.first_seen),
					last_seen = max(schema_observations.last_seen, excluded.last_seen),
					sample_ok = schema_observations.sample_ok + excluded.sample_ok,
					sample_unknown = schema_observations.sample_unknown + excluded.sample_unknown`,
				o.Harness, o.Strategy, o.SchemaHash, o.FirstSeen, o.LastSeen, o.SampleOK, o.SampleUnknown); err != nil {
				return fmt.Errorf("store: upsert schema_observations %s: %w", o.SchemaHash, err)
			}
		}
		// agent_locations: upsert LOCAL-ONLY (v1.6, punto 3) dentro de la
		// MISMA tx del ciclo (§5: un ciclo = un commit).
		if err := persistLocations(tx, locations); err != nil {
			return err
		}
		return nil
	})
}

// severityExcluded/severityExisting: severidad en SQL para el max_estado del
// rollup (OK < WARNING < CRITICAL; UNKNOWN se cuenta aparte: no eleva el
// máximo — §5). Los CASE van inline: un `?` no puede referencar una columna.
const (
	sevExcluded = `(CASE excluded.max_estado WHEN 'WARNING' THEN 1 WHEN 'CRITICAL' THEN 2 ELSE 0 END)`
	sevExisting = `(CASE samples_rollup.max_estado WHEN 'WARNING' THEN 1 WHEN 'CRITICAL' THEN 2 ELSE 0 END)`
)

func upsertRollup(tx *sql.Tx, r RollupDelta) error {
	var cost any
	if r.CostUSD != nil {
		cost = *r.CostUSD
	}
	// cost_usd: los deltas se SUMAN (costo acumulado por sesión → periodo);
	// NULL (fuente sin costo) conserva el valor previo.
	_, err := tx.Exec(`INSERT INTO samples_rollup
		(bucket_start, agent_id, tokens_in, tokens_out, cost_usd, max_estado, samples)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(bucket_start, agent_id) DO UPDATE SET
			tokens_in = tokens_in + excluded.tokens_in,
			tokens_out = tokens_out + excluded.tokens_out,
			cost_usd = CASE
				WHEN excluded.cost_usd IS NULL THEN samples_rollup.cost_usd
				ELSE COALESCE(samples_rollup.cost_usd, 0) + excluded.cost_usd END,
			max_estado = CASE
				WHEN `+sevExcluded+` > `+sevExisting+` THEN excluded.max_estado
				ELSE samples_rollup.max_estado END,
			samples = samples + excluded.samples`,
		r.BucketStart, r.AgentID, r.TokensIn, r.TokensOut, cost, string(r.MaxEstado), r.Samples)
	if err != nil {
		return fmt.Errorf("store: upsert rollup bucket=%d agent=%s: %w", r.BucketStart, r.AgentID, err)
	}
	return nil
}

// LastSample devuelve la última muestra persistida de un agente (el
// agregador la usa como BASE de los acumulados para derivar deltas, §6.1:
// "tokens reconstruidos por diferencia de acumulados"). attrs va crudo (JSON)
// para que aggregate extraiga el desglose sin que store conozca los campos.
func (s *Store) LastSample(ctx context.Context, agentID string) (ts int64, attrsJSON string, tokens sql.NullInt64, found bool, err error) {
	var attrs sql.NullString
	row := s.db.QueryRowContext(ctx, `SELECT ts, COALESCE(attrs, ''), COALESCE(tokens, 0)
		FROM samples WHERE agent_id = ? ORDER BY id DESC LIMIT 1`, agentID)
	if err := row.Scan(&ts, &attrs, &tokens); err != nil {
		if err == sql.ErrNoRows {
			return 0, "", sql.NullInt64{}, false, nil
		}
		return 0, "", sql.NullInt64{}, false, fmt.Errorf("store: última muestra de %s: %w", agentID, err)
	}
	return ts, attrs.String, tokens, true, nil
}

// SumWindow suma los deltas del rollup de un agente dentro de una ventana
// (§1.5: WARNING/CRITICAL por consumo sobre umbral por ventana). Devuelve
// tokens (in+out) y costo sumados.
func (s *Store) SumWindow(ctx context.Context, agentID string, sinceMS int64) (tokens int64, cost float64, hasCost bool, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tokens_in, tokens_out, cost_usd
		FROM samples_rollup WHERE agent_id = ? AND bucket_start >= ?`, agentID, sinceMS)
	if err != nil {
		return 0, 0, false, fmt.Errorf("store: ventana de rollup de %s: %w", agentID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var tin, tout int64
		var c sql.NullFloat64
		if err := rows.Scan(&tin, &tout, &c); err != nil {
			return 0, 0, false, err
		}
		tokens += tin + tout
		if c.Valid {
			cost += c.Float64
			hasCost = true
		}
	}
	return tokens, cost, hasCost, rows.Err()
}

// CountRawSamples cuenta las filas crudas de samples (gatillo de compactación
// al superar max_raw_rows, §5).
func (s *Store) CountRawSamples(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM samples`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: conteo de samples: %w", err)
	}
	return n, nil
}

// Retention son los parámetros de compactación/retención (§5, defaults en
// internal/config).
type Retention struct {
	RawDays       int // crudo: 7 días (C5)
	RollupDays    int // rollup: 365 días (C5)
	OutboxDays    int // sync_outbox no enviado: 30 días (§5)
	AgentIdleDays int // agents sin muestras: 90 días (§5)
	MaxRawRows    int // gatillo por filas (§5: 200k)
	DiskCapMB     int // tope de disco total (§5: 200 MB) → compactación agresiva
}

// CompactStats reporta lo que hizo el pase de compactación (doctor del paso 5
// lo muestra; Aggressive = se superó el tope de disco, §5).
type CompactStats struct {
	RolledBuckets   int  // buckets nuevos agregados al rollup (C5)
	DeletedRaw      int  // filas crudas borradas
	DeletedRollup   int  // filas de rollup borradas (365 d)
	PrunedAgents    int  // agents sin muestras podados (90 d)
	TrimmedOutbox   int  // filas de sync_outbox recortadas (30 d)
	Aggressive      bool // compactación agresiva por tope de disco (§5)
	DiskCapExceeded bool
}

// Compact ejecuta la compactación/retención (§5, C5) en UNA transacción:
//
//  1. El crudo se agrega a samples_rollup ANTES de borrarse (C5): los
//     buckets viejos (anteriores al cutoff del crudo) sin fila de rollup se
//     calculan desde el crudo con la MISMA regla de deltas que usa el
//     agregador en vivo (cum(bucket) − cum(bucket anterior)) — así ambos
//     caminos producen exactamente la misma serie.
//  2. Borrado del crudo anterior al cutoff, conservando la ÚLTIMA muestra de
//     cada agente como ancla (el agregador la usa como base de los
//     acumulados: sin ancla, un delta futuro atribuiría todo el histórico
//     otra vez).
//  3. Rollup anterior a 365 días borrado; agents sin muestras > 90 días
//     podados; sync_outbox no enviado > 30 días recortado (§5).
//  4. Tope de disco: si buffer.db lo supera, borrado agresivo del crudo
//     (excepto anclas) y flag para doctor (§5). incremental_vacuum al final.
func (s *Store) Compact(ctx context.Context, now time.Time, r Retention) (CompactStats, error) {
	if s.mode != ModeWriter {
		return CompactStats{}, ErrReadOnly
	}
	stats := CompactStats{}
	rawCutoff := now.AddDate(0, 0, -r.RawDays).UnixMilli()
	rollupCutoff := now.AddDate(0, 0, -r.RollupDays).UnixMilli()
	outboxCutoff := now.AddDate(0, 0, -r.OutboxDays).UnixMilli()
	agentCutoff := now.AddDate(0, 0, -r.AgentIdleDays).UnixMilli()

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// (1) Backfill de rollup para buckets viejos sin fila (C5: el crudo
		// se agrega ANTES de borrarse). La regla de deltas es la del
		// agregador: para cada agente, cum último de cada bucket − cum
		// último del bucket anterior (baseline 0 para el primero).
		rolled, err := backfillRollup(ctx, tx, rawCutoff)
		if err != nil {
			return err
		}
		stats.RolledBuckets = rolled

		// (2) Borrado del crudo: anterior al cutoff SALVO el ancla (última
		// muestra por agente, max(id) ≅ max(ts) por orden de inserción).
		res, err := tx.ExecContext(ctx, `DELETE FROM samples
			WHERE ts < ? AND id NOT IN (SELECT max(id) FROM samples GROUP BY agent_id)`, rawCutoff)
		if err != nil {
			return fmt.Errorf("store: borrado de crudo (retención %d d): %w", r.RawDays, err)
		}
		stats.DeletedRaw = int(afectadas(res))

		// (3a) Rollup anterior a la retención larga.
		res, err = tx.ExecContext(ctx, `DELETE FROM samples_rollup WHERE bucket_start < ?`, rollupCutoff)
		if err != nil {
			return fmt.Errorf("store: borrado de rollup (retención %d d): %w", r.RollupDays, err)
		}
		stats.DeletedRollup = int(afectadas(res))

		// (3b) agents sin muestras ni rollup por más de agent_idle_days.
		res, err = tx.ExecContext(ctx, `DELETE FROM agents
			WHERE last_seen < ?
			  AND NOT EXISTS (SELECT 1 FROM samples WHERE samples.agent_id = agents.agent_id)
			  AND NOT EXISTS (SELECT 1 FROM samples_rollup WHERE samples_rollup.agent_id = agents.agent_id)`, agentCutoff)
		if err != nil {
			return fmt.Errorf("store: poda de agents (>%d d sin muestras): %w", r.AgentIdleDays, err)
		}
		stats.PrunedAgents = int(afectadas(res))

		// (3b-locations) agent_locations sin refresco en el mismo cutoff
		// (v1.6): un agente vivo refresca su fila en cada ciclo — una fila
		// vieja es de un agente podado. LOCAL-ONLY: la poda libera SU disco.
		if lerr := pruneLocations(tx, agentCutoff); lerr != nil {
			return lerr
		}

		// (3b-dedup) fuentes del estado de dedup sin toque desde el mismo
		// cutoff (v1.5 del esquema — Encargo re-acotado 5): una fuente del
		// almacén se toca en cada pasada que la escanea — una fila vieja es
		// de una fuente muerta (transcript eliminado). La política FIFO/
		// consolidación NO cambia: esto libera las FILAS huérfanas de la
		// tabla nueva con la MISMA retención que agents/locations.
		if _, err := s.PruneDedupStale(tx, agentCutoff); err != nil {
			return err
		}

		// (3c) sync_outbox: en hito 1 se llena con todo lo push-able y se
		// recorta a los últimos outbox_days no enviados (§5; sin central,
		// sent_at queda NULL).
		res, err = tx.ExecContext(ctx, `DELETE FROM sync_outbox WHERE sent_at IS NULL AND ready_at < ?`, outboxCutoff)
		if err != nil {
			return fmt.Errorf("store: recorte de sync_outbox (>%d d): %w", r.OutboxDays, err)
		}
		stats.TrimmedOutbox = int(afectadas(res))
		return nil
	})
	if err != nil {
		return CompactStats{}, err
	}

	// (4) Tope de disco (fuera de la tx: mide el archivo real, D5/§5).
	size := fileSize(s.path)
	if size > 0 && r.DiskCapMB > 0 && size > int64(r.DiskCapMB)*1024*1024 {
		stats.DiskCapExceeded = true
		stats.Aggressive = true
		if err := s.WithTx(ctx, func(tx *sql.Tx) error {
			rawCutoff1d := now.AddDate(0, 0, -1).UnixMilli()
			res, err := tx.ExecContext(ctx, `DELETE FROM samples
				WHERE ts < ? AND id NOT IN (SELECT max(id) FROM samples GROUP BY agent_id)`, rawCutoff1d)
			if err != nil {
				return err
			}
			stats.DeletedRaw += int(afectadas(res))
			return nil
		}); err != nil {
			return stats, fmt.Errorf("store: compactación agresiva por tope de disco (§5): %w", err)
		}
	}
	// incremental_vacuum (§5) — el auto_vacuum=incremental recupera páginas.
	if _, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum(200)`); err != nil {
		return stats, fmt.Errorf("store: incremental_vacuum: %w", err)
	}
	return stats, nil
}

// CheckpointWAL ejecuta un checkpoint PASSIVE sobre el buffer PROPIO de
// mirlum (§5: "WAL checkpoint periódico (60 s) solo sobre el buffer
// propio — nunca sobre las BD de los harnesses", §3.1 c). PASSIVE no bloquea
// lectores ni fuerza el traslado del WAL en uso.
func (s *Store) CheckpointWAL(ctx context.Context) error {
	if s.mode != ModeWriter {
		return ErrReadOnly
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
		return fmt.Errorf("store: wal_checkpoint del buffer propio: %w", err)
	}
	return nil
}

func afectadas(res sql.Result) int64 { n, _ := res.RowsAffected(); return n }

// cum es un acumulado crudo de una muestra (desglose de attrs o total).
type cum struct {
	in, out int64
	cost    float64
	hasCost bool
}

func cumOf(attrsJSON string, tokens sql.NullInt64) cum {
	var m map[string]any
	if attrsJSON != "" {
		_ = json.Unmarshal([]byte(attrsJSON), &m)
	}
	c := cum{}
	if v, ok := m["tokens_input"].(float64); ok {
		c.in = int64(v)
	}
	if v, ok := m["tokens_output"].(float64); ok {
		c.out = int64(v)
	}
	if v, ok := m["cost_usd"].(float64); ok {
		c.cost = v
		c.hasCost = true
	}
	// Sin desglose en attrs: el total de la muestra va a tokens_in (§5:
	// "desglose si la fuente lo provee (attrs); si no, total en tokens_in").
	if c.in == 0 && c.out == 0 && tokens.Valid && tokens.Int64 > 0 {
		c.in = tokens.Int64
	}
	return c
}

func hourBucket(ts int64) int64 { return ts - ts%3_600_000 }

// backfillRollup agrega al rollup los buckets del crudo ANTERIORES al cutoff
// que no tengan fila (C5: el crudo se agrega ANTES de borrarse). La regla de
// deltas es EXACTAMENTE la del agregador en vivo (internal/aggregate):
// delta(muestra) = cum(muestra) − cum(muestra anterior del agente), con
// baseline 0 para la primera, atribuido al bucket horario de la muestra. Un
// bucket que YA tiene fila queda intacto (ON CONFLICT DO NOTHING): los
// deltas incrementales del agregador son la fuente viva y no se duplican.
func backfillRollup(ctx context.Context, tx *sql.Tx, rawCutoff int64) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT agent_id, ts, COALESCE(attrs, ''), COALESCE(tokens, 0), estado
		FROM samples WHERE ts < ? ORDER BY agent_id, ts, id`, rawCutoff)
	if err != nil {
		return 0, fmt.Errorf("store: backfill rollup: %w", err)
	}
	defer rows.Close()

	rolled := 0
	type acc struct {
		bucket  int64
		in, out int64
		cost    float64
		hasCost bool
		estados []model.Estado
		samples int
	}
	var curAgent string
	var cur *acc
	lastCum := map[string]cum{} // agent_id → último acumulado crudo visto
	flush := func(key string, a *acc) error {
		if a == nil || a.samples == 0 {
			return nil
		}
		var cost any
		if a.hasCost {
			cost = a.cost
		}
		if _, err := tx.Exec(`INSERT INTO samples_rollup
			(bucket_start, agent_id, tokens_in, tokens_out, cost_usd, max_estado, samples)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(bucket_start, agent_id) DO NOTHING`,
			a.bucket, key, a.in, a.out, cost, string(model.MaxEstado(a.estados)), a.samples); err != nil {
			return fmt.Errorf("store: backfill rollup bucket=%d agent=%s: %w", a.bucket, key, err)
		}
		rolled++
		return nil
	}
	for rows.Next() {
		var agentID string
		var ts int64
		var attrs string
		var tokens sql.NullInt64
		var estado string
		if err := rows.Scan(&agentID, &ts, &attrs, &tokens, &estado); err != nil {
			return 0, err
		}
		if agentID != curAgent {
			if err := flush(curAgent, cur); err != nil {
				return 0, err
			}
			curAgent, cur = agentID, nil
		}
		bucket := hourBucket(ts)
		if cur == nil || cur.bucket != bucket {
			if err := flush(curAgent, cur); err != nil {
				return 0, err
			}
			cur = &acc{bucket: bucket}
		}
		prev := lastCum[agentID]
		c := cumOf(attrs, tokens)
		cur.in += max0(c.in - prev.in)
		cur.out += max0(c.out - prev.out)
		if c.hasCost {
			cur.cost += maxF(c.cost - prev.cost)
			cur.hasCost = true
		}
		lastCum[agentID] = c
		cur.estados = append(cur.estados, model.Estado(estado))
		cur.samples++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if cur != nil {
		if err := flush(curAgent, cur); err != nil {
			return 0, err
		}
	}
	return rolled, nil
}

func max0(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
func maxF(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}
