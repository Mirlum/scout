// dedup_sources / dedup_state (§5, v1.5 del esquema — Encargo re-acotado 5):
// el almacén POR FILAS del estado de dedup H1 en el buffer SQLite, en
// reemplazo del documento JSON parser_state.json.
//
//   - POR QUÉ por (fuente, id) y no por fuente: el dedup H1 es por
//     message.id DENTRO de una fuente (el "último valor gana" es por id);
//     la consolidación FIFO del cap (internal/aggregate) evicta por id —
//     una fila por id permite upserts/delete incrementales sin tocar el
//     resto de la fuente y mantiene el orden FIFO como columna (ord).
//     Las propiedades escalares de la fuente (first/last_seen, model,
//     version, session_id, tool_calls, spawned, next_ord) van en UNA fila
//     de dedup_sources: una fila de fuente + N filas de ids, sin JSON
//     anidado (solo `spawned`, un array pequeño de ids nativos allowlist).
//   - LOCAL-ONLY (como agent_locations): fuera del contrato de sync —
//     jamás en samples/attrs/sync_outbox/cursors/export. El canario §9.2
//     barre estas tablas contra los SECRETOS (message.id y contadores son
//     datos allowlist; aquí jamás hay contenido ni rutas: el CWD del estado
//     NO se persiste, §6.2).
//   - Escritura INCREMENTAL (lote por fuente = dif de la pasada contra el
//     estado previo): upserts de ids nuevos/cambiados + deletes de
//     evictados — JAMÁS se materializa el árbol completo (hereda la
//     garantía del Save streaming que reemplaza).
//   - Carga por fuente bajo demanda (internal/aggregate): O(estado activo),
//     no O(histórico).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// DedupSourceRow es la fila de dedup_sources: metadatos escalares de UNA
// fuente del estado de dedup.
type DedupSourceRow struct {
	Fuente        string
	FirstSeenMS   int64
	LastSeenMS    int64
	LastTimestamp string
	Model         string
	Version       string
	SessionID     string
	SpawnedAgents []string // JSON en la columna spawned (ids nativos, H2)
	ToolCalls     int64
	NextOrd       int64 // secuencia FIFO por fuente (ord de la próxima entrada)
	UpdatedAt     int64 // epoch ms del último toque (poda por retención)
}

// DedupUsageRow es una fila de dedup_state: el usage dedupado de UN
// message.id (H1) dentro de una fuente.
type DedupUsageRow struct {
	Fuente        string
	ID            string // message.id (H1) o '__consolidated__'
	InputTokens   int64
	OutputTokens  int64
	CacheRead     int64
	CacheCreation int64
	Ord           int64 // orden FIFO dentro de la fuente
}

// DedupSourceStat es el resumen por fuente para el cap GLOBAL
// (internal/aggregate): nº de filas de uso + actividad.
type DedupSourceStat struct {
	Fuente     string
	Rows       int64
	LastSeenMS int64
}

const consolidatedKeySQL = "'__consolidated__'"

// LoadDedupSource carga el estado persistido de UNA fuente (meta + filas de
// uso ordenadas por ord ASC = frente del FIFO primero). ok=false si la
// fuente no existe (primera pasada).
func (s *Store) LoadDedupSource(fuente string) (DedupSourceRow, []DedupUsageRow, bool, error) {
	var meta DedupSourceRow
	var spawned sql.NullString
	err := s.db.QueryRow(`SELECT fuente, first_seen_ms, last_seen_ms,
			COALESCE(last_timestamp, ''), COALESCE(model, ''), COALESCE(version, ''),
			COALESCE(session_id, ''), COALESCE(spawned, ''), tool_calls, next_ord, updated_at
		FROM dedup_sources WHERE fuente = ?`, fuente).
		Scan(&meta.Fuente, &meta.FirstSeenMS, &meta.LastSeenMS, &meta.LastTimestamp,
			&meta.Model, &meta.Version, &meta.SessionID, &spawned, &meta.ToolCalls,
			&meta.NextOrd, &meta.UpdatedAt)
	if err == sql.ErrNoRows {
		return DedupSourceRow{}, nil, false, nil
	}
	if err != nil {
		return DedupSourceRow{}, nil, false, fmt.Errorf("store: meta de dedup de la fuente: %w", err)
	}
	if spawned.Valid && spawned.String != "" {
		if err := json.Unmarshal([]byte(spawned.String), &meta.SpawnedAgents); err != nil {
			return DedupSourceRow{}, nil, false, fmt.Errorf("store: spawned de dedup (fuente): %w", err)
		}
	}
	rows, err := s.db.Query(`SELECT id, input_tokens, output_tokens,
			cache_read_tokens, cache_creation_tokens, ord
		FROM dedup_state WHERE fuente = ? ORDER BY ord ASC`, fuente)
	if err != nil {
		return DedupSourceRow{}, nil, false, fmt.Errorf("store: filas de dedup de la fuente: %w", err)
	}
	defer rows.Close()
	var out []DedupUsageRow
	for rows.Next() {
		var r DedupUsageRow
		if err := rows.Scan(&r.ID, &r.InputTokens, &r.OutputTokens, &r.CacheRead, &r.CacheCreation, &r.Ord); err != nil {
			return DedupSourceRow{}, nil, false, fmt.Errorf("store: escaneando dedup_state: %w", err)
		}
		r.Fuente = fuente
		out = append(out, r)
	}
	return meta, out, true, rows.Err()
}

// DedupLot es el lote de escritura de UNA fuente: meta + deletes de ids
// evictados + upserts de ids nuevos/cambiados (la dif incremental de una
// pasada; internal/aggregate lo produce).
type DedupLot struct {
	Meta    DedupSourceRow
	Upserts []DedupUsageRow
	Deletes []string
}

// WriteDedupSources escribe VARIOS lotes de fuentes en UNA transacción (un
// lote de ciclo del pipeline — internal/aggregate): deletes primero,
// upserts después (un id puede estar en ambos — el upsert gana, que es el
// estado final) y la fila-meta al final. JAMÁS se reescribe una fuente
// entera: el lote es la dif de la pasada.
func (s *Store) WriteDedupSources(lots []DedupLot) error {
	if len(lots) == 0 {
		return nil
	}
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		for _, lot := range lots {
			if lot.Meta.Fuente == "" {
				return fmt.Errorf("store: lote de dedup sin fuente")
			}
			f := lot.Meta.Fuente
			for _, id := range lot.Deletes {
				if _, err := tx.Exec(`DELETE FROM dedup_state WHERE fuente = ? AND id = ?`, f, id); err != nil {
					return fmt.Errorf("store: delete de dedup_state %s: %w", id, err)
				}
			}
			if len(lot.Upserts) > 0 {
				stmt, err := tx.Prepare(`INSERT INTO dedup_state
					(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
					VALUES (?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(fuente, id) DO UPDATE SET
						input_tokens = excluded.input_tokens,
						output_tokens = excluded.output_tokens,
						cache_read_tokens = excluded.cache_read_tokens,
						cache_creation_tokens = excluded.cache_creation_tokens,
						ord = excluded.ord`)
				if err != nil {
					return fmt.Errorf("store: prepare upsert dedup_state: %w", err)
				}
				for _, r := range lot.Upserts {
					if r.Fuente != f {
						stmt.Close()
						return fmt.Errorf("store: fila de dedup_state con fuente distinta a la del lote")
					}
					if _, err := stmt.Exec(f, r.ID, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheCreation, r.Ord); err != nil {
						stmt.Close()
						return fmt.Errorf("store: upsert dedup_state %s: %w", r.ID, err)
					}
				}
				stmt.Close()
			}
			spawned := ""
			if len(lot.Meta.SpawnedAgents) > 0 {
				b, err := json.Marshal(lot.Meta.SpawnedAgents)
				if err != nil {
					return fmt.Errorf("store: spawned de dedup no serializable: %w", err)
				}
				spawned = string(b)
			}
			if _, err := tx.Exec(`INSERT INTO dedup_sources
				(fuente, first_seen_ms, last_seen_ms, last_timestamp, model, version,
				 session_id, spawned, tool_calls, next_ord, updated_at)
				VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?)
				ON CONFLICT(fuente) DO UPDATE SET
					first_seen_ms = excluded.first_seen_ms,
					last_seen_ms = excluded.last_seen_ms,
					last_timestamp = excluded.last_timestamp,
					model = excluded.model,
					version = excluded.version,
					session_id = excluded.session_id,
					spawned = excluded.spawned,
					tool_calls = excluded.tool_calls,
					next_ord = excluded.next_ord,
					updated_at = excluded.updated_at`,
				f, lot.Meta.FirstSeenMS, lot.Meta.LastSeenMS, lot.Meta.LastTimestamp,
				lot.Meta.Model, lot.Meta.Version, lot.Meta.SessionID, spawned,
				lot.Meta.ToolCalls, lot.Meta.NextOrd, lot.Meta.UpdatedAt); err != nil {
				return fmt.Errorf("store: upsert dedup_sources: %w", err)
			}
		}
		return nil
	})
}

// DeleteDedupSource elimina la fuente COMPLETA del almacén (Forget: cursor
// reiniciado, fuente eliminada — su acumulado ya vive en las samples).
func (s *Store) DeleteDedupSource(fuente string) error {
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM dedup_state WHERE fuente = ?`, fuente); err != nil {
			return fmt.Errorf("store: delete dedup_state de la fuente: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM dedup_sources WHERE fuente = ?`, fuente); err != nil {
			return fmt.Errorf("store: delete dedup_sources: %w", err)
		}
		return nil
	})
}

// ImportDedupSources importa N fuentes completas en UNA transacción
// (migración del JSON legado parser_state.json — atómica: la migración no
// pierde entradas de estado a mitad).
func (s *Store) ImportDedupSources(lots []DedupLot) error {
	return s.WithTx(context.Background(), func(tx *sql.Tx) error {
		stmtMeta, err := tx.Prepare(`INSERT INTO dedup_sources
			(fuente, first_seen_ms, last_seen_ms, last_timestamp, model, version,
			 session_id, spawned, tool_calls, next_ord, updated_at)
			VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("store: prepare import dedup_sources: %w", err)
		}
		defer stmtMeta.Close()
		stmtRow, err := tx.Prepare(`INSERT INTO dedup_state
			(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
			VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("store: prepare import dedup_state: %w", err)
		}
		defer stmtRow.Close()
		for _, lot := range lots {
			meta := lot.Meta
			spawned := ""
			if len(meta.SpawnedAgents) > 0 {
				b, err := json.Marshal(meta.SpawnedAgents)
				if err != nil {
					return fmt.Errorf("store: spawned de dedup no serializable: %w", err)
				}
				spawned = string(b)
			}
			if _, err := stmtMeta.Exec(meta.Fuente, meta.FirstSeenMS, meta.LastSeenMS,
				meta.LastTimestamp, meta.Model, meta.Version, meta.SessionID, spawned,
				meta.ToolCalls, meta.NextOrd, meta.UpdatedAt); err != nil {
				return fmt.Errorf("store: import dedup_sources: %w", err)
			}
			for _, r := range lot.Upserts {
				if _, err := stmtRow.Exec(r.Fuente, r.ID, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheCreation, r.Ord); err != nil {
					return fmt.Errorf("store: import dedup_state %s: %w", r.ID, err)
				}
			}
		}
		return nil
	})
}

// CountDedupRows devuelve el total de filas de uso del almacén (todas las
// fuentes; invariante del cap GLOBAL — internal/aggregate).
func (s *Store) CountDedupRows(ctx context.Context) (int64, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM dedup_state`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: conteo de dedup_state: %w", err)
	}
	return n, nil
}

// CountDedupSources devuelve el nº de fuentes del almacén (diagnóstico).
func (s *Store) CountDedupSources(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM dedup_sources`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: conteo de dedup_sources: %w", err)
	}
	return n, nil
}

// DedupSourcesByActivity lista las fuentes por MENOR actividad (last_seen
// ASC; empate → alfabético, determinismo entre pasadas) con su nº de filas:
// el orden de consolidación del cap GLOBAL (internal/aggregate).
func (s *Store) DedupSourcesByActivity(ctx context.Context) ([]DedupSourceStat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ds.fuente,
			COALESCE((SELECT count(*) FROM dedup_state d WHERE d.fuente = ds.fuente), 0) AS n,
			ds.last_seen_ms
		FROM dedup_sources ds ORDER BY ds.last_seen_ms ASC, ds.fuente ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: fuentes de dedup por actividad: %w", err)
	}
	defer rows.Close()
	var out []DedupSourceStat
	for rows.Next() {
		var st DedupSourceStat
		if err := rows.Scan(&st.Fuente, &st.Rows, &st.LastSeenMS); err != nil {
			return nil, fmt.Errorf("store: escaneando fuentes de dedup: %w", err)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ConsolidateDedupSource consolida EN SQL las entradas más viejas (ord ASC)
// de una fuente que esté SOLO en el almacén (sin estado en memoria): las
// suma en '__consolidated__' (asociativa: totales EXACTOS) y las borra.
// Devuelve el nº de entradas evictadas (0 si ya estaba en el objetivo).
// El nuevo ord del consolidado = max(MAX(ord)+1, next_ord) de la fuente
// (saneado: un next_ord dañado, ≤ ords vivos, no reutiliza ords); next_ord
// de la fila-meta se adelanta al resultado.
func (s *Store) ConsolidateDedupSource(ctx context.Context, fuente string, objetivo int) (int, error) {
	if objetivo < 0 {
		return 0, fmt.Errorf("store: objetivo de consolidación negativo")
	}
	evict := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var total int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM dedup_state WHERE fuente = ?`, fuente).Scan(&total); err != nil {
			return fmt.Errorf("store: conteo de dedup_state de la fuente: %w", err)
		}
		evict = int(total) - objetivo
		if evict <= 0 {
			return nil
		}
		// El consolidado NO es candidato a evicción: es la fila que GUARDA
		// los totales de la fuente. Se excluye del frente y se re-escribe
		// (upsert) al final; como ya cuenta en `total`, tras borrar `evict`
		// filas reales quedan exactamente `objetivo` filas (el consolidado
		// es UNA de ellas). Sin la exclusión, un consolidado al frente se
		// seleccionaba y el DELETE posterior borraba el acumulado recién
		// escrito (pérdida total de los totales de la fuente dormida).
		rows, err := tx.QueryContext(ctx, `SELECT id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens
			FROM dedup_state WHERE fuente = ? AND id <> '__consolidated__'
			ORDER BY ord ASC LIMIT ?`, fuente, evict)
		if err != nil {
			return fmt.Errorf("store: frente del FIFO de la fuente: %w", err)
		}
		var (
			ids                                       []string
			sumInput, sumOutput, sumRead, sumCreation int64
		)
		for rows.Next() {
			var id string
			var in, out, cr, cc int64
			if err := rows.Scan(&id, &in, &out, &cr, &cc); err != nil {
				rows.Close()
				return fmt.Errorf("store: escaneando frente del FIFO: %w", err)
			}
			ids = append(ids, id)
			sumInput += in
			sumOutput += out
			sumRead += cr
			sumCreation += cc
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 {
			// Nada real que evictar (p. ej. objetivo 0 con SOLO el
			// consolidado): evict debe reflejar lo BORRADO, no el déficit
			// teórico total-objetivo; devolver 1 aquí haría creer al cap
			// global que liberó una fila que sigue ahí.
			evict = 0
			return nil
		}
		// El consolidado sale AL FINAL del FIFO (ord = next_ord de la
		// secuencia de la fuente, igual que el camino en memoria del
		// agregador: tocado/nuevo va a la cola); next_ord se adelanta.
		var nextOrd int64
		if err := tx.QueryRowContext(ctx, `SELECT next_ord FROM dedup_sources WHERE fuente = ?`, fuente).Scan(&nextOrd); err != nil {
			return fmt.Errorf("store: next_ord de la fuente: %w", err)
		}
		// Saneo: el next_ord persistido puede venir dañado (≤ ords vivos).
		// El consolidado nace SIEMPRE al final del FIFO: max(MAX(ord)+1,
		// next_ord). Sin esto reaparecerían ords duplicados.
		var maxOrd int64
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(ord)+1, 0) FROM dedup_state WHERE fuente = ?`, fuente).Scan(&maxOrd); err != nil {
			return fmt.Errorf("store: max ord de la fuente: %w", err)
		}
		ord := max(maxOrd, nextOrd)
		if _, err := tx.ExecContext(ctx, `INSERT INTO dedup_state
			(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
			VALUES (?, `+consolidatedKeySQL+`, ?, ?, ?, ?, ?)
			ON CONFLICT(fuente, id) DO UPDATE SET
				input_tokens = input_tokens + excluded.input_tokens,
				output_tokens = output_tokens + excluded.output_tokens,
				cache_read_tokens = cache_read_tokens + excluded.cache_read_tokens,
				cache_creation_tokens = cache_creation_tokens + excluded.cache_creation_tokens,
				ord = excluded.ord`,
			fuente, sumInput, sumOutput, sumRead, sumCreation, ord); err != nil {
			return fmt.Errorf("store: upsert del consolidado de la fuente: %w", err)
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM dedup_state WHERE fuente = ? AND id = ?`, fuente, id); err != nil {
				return fmt.Errorf("store: delete del evictado de la fuente: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE dedup_sources SET next_ord = ? WHERE fuente = ?`, ord+1, fuente); err != nil {
			return fmt.Errorf("store: next_ord de la fuente tras consolidar: %w", err)
		}
		evict = len(ids)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return evict, nil
}

// PruneDedupStale podas las fuentes del almacén SIN toque desde el cutoff
// (paso de Compact, §6.1): una fuente del estado de dedup se toca en cada
// pasada que la escanea — una fila sin refresco prolongado es de una fuente
// muerta (transcript eliminado); su acumulado ya vive en las samples y su
// detalle no se necesita (el "último valor gana" solo aplica a ids que
// reaparecen, y una fuente muerta jamás reaparece). Devuelve las filas
// borradas.
func (s *Store) PruneDedupStale(tx *sql.Tx, cutoff int64) (int64, error) {
	res, err := tx.Exec(`DELETE FROM dedup_state WHERE fuente IN
		(SELECT fuente FROM dedup_sources WHERE updated_at < ?)`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("store: poda de dedup_state dormidas: %w", err)
	}
	n := afectadas(res)
	res, err = tx.Exec(`DELETE FROM dedup_sources WHERE updated_at < ?`, cutoff)
	if err != nil {
		return n, fmt.Errorf("store: poda de dedup_sources dormidas: %w", err)
	}
	return n + afectadas(res), nil
}
