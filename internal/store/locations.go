// agent_locations (§5, v1.6 — punto 3 del encargo): la tabla LOCAL-ONLY con
// la ubicación del agente (ruta del proyecto en claro) y su nombre legible.
//
//   - La ruta en claro vive SOLO aquí (y en la presentación local de la
//     tabla de status): JAMÁS en samples, attrs, sync_outbox, cursors,
//     agents ni en el export por defecto (la política paths.path_policy
//     solo relaja el export y el push futuro — NUNCA status local). El
//     canario §9.2 barre esta tabla contra los SECRETOS y la excluye de
//     forma sancionada de los barridos de rutas (C4).
//   - Origen de la ruta: opencode = session_v2.directory (forward-slashes,
//     O1 — no se normaliza asumiendo `\`); claude-code = campo cwd del
//     JSONL (H3). Si la fuente no la da → vacía/NULL = "(desconocida)".
//     JAMÁS se reconstruye decodificando un slug (R5/H4: irreversible y
//     colisionable).
//   - display_name = nombre de la carpeta del proyecto + id corto de sesión
//     (p. ej. "mi-proyecto b3f5F"). El título de la sesión NO se usa:
//     opencode lo genera con un LLM a partir del contenido (verificado en
//     el host y en el código fuente, v1.6) → es contenido derivado del
//     prompt, no metadato puro del usuario.
//
// La escritura ocurre DENTRO de la misma transacción de PersistCycle (un
// ciclo = un commit); el upsert conserva el valor previo cuando la pasada
// no aporta ruta (un ciclo sin líneas cwd no pierde la ubicación conocida,
// igual que project_hash). Los errores NO incluyen los valores (sin rutas
// en el log, §6.2).
package store

import (
	"context"
	"database/sql"
	"fmt"
)

// AgentLocationRow es la fila de agent_locations (§5, v1.6) que el pipeline
// emite por agente. WorkingDirectory vacío = "no visto en este ciclo" (el
// upsert conserva el valor previo, igual que project_hash en agents).
type AgentLocationRow struct {
	AgentID          string
	WorkingDirectory string // ruta del proyecto en claro (LOCAL-ONLY); "" = sin dato este ciclo
	Host             string // host_id de meta (§5, sync futuro)
	DisplayName      string // '<carpeta-del-proyecto> <id-corto-de-sesión>'; "" = conservar previo
	UpdatedAt        int64  // epoch ms
}

// AgentLocation es una fila de agent_locations en lectura (status/export).
type AgentLocation struct {
	WorkingDirectory string
	Host             string
	DisplayName      string
	UpdatedAt        int64
}

// persistLocations escribe las filas de agent_locations dentro de la tx del
// ciclo (§5: un ciclo = un commit). Sin FK dura a agents: la poda de agents
// (§5, 90 días) va acompañada de la limpieza de locations (Compact), y un
// agente nuevo puede llegar con su ubicación antes que su muestra.
//
// UPDATE-primero + INSERT para filas nuevas: un latido sin dato este ciclo
// (working_directory/display_name vacíos) refresca host/updated_at y
// CONSERVA lo previo (igual que project_hash en agents); una fila NUEVA sin
// dato es un error del emisor (los helpers del pipeline solo emiten filas
// con ubicación — jamás se inventa una ruta, R5).
func persistLocations(tx *sql.Tx, rows []AgentLocationRow) error {
	for _, r := range rows {
		if r.AgentID == "" {
			return fmt.Errorf("store: fila de agent_locations sin agent_id (v1.6)")
		}
		if r.Host == "" {
			return fmt.Errorf("store: fila de agent_locations sin host (v1.6: host_id de meta)")
		}
		// 1) UPDATE de fila existente (latido + dato nuevo si llegó).
		res, err := tx.Exec(`UPDATE agent_locations SET
				working_directory = COALESCE(NULLIF(?, ''), working_directory),
				host = ?,
				display_name = COALESCE(NULLIF(?, ''), display_name),
				updated_at = ?
			WHERE agent_id = ?`,
			r.WorkingDirectory, r.Host, r.DisplayName, r.UpdatedAt, r.AgentID)
		if err != nil {
			// SIN la ruta en el error (§6.2: el log jamás lleva la ruta en claro).
			return fmt.Errorf("store: update agent_locations: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		// 2) INSERT de fila nueva: el dato debe estar (sin inventos, R5).
		if _, err := tx.Exec(`INSERT INTO agent_locations
			(agent_id, working_directory, host, display_name, updated_at)
			VALUES (?, NULLIF(?, ''), ?, NULLIF(?, ''), ?)`,
			r.AgentID, r.WorkingDirectory, r.Host, r.DisplayName, r.UpdatedAt); err != nil {
			return fmt.Errorf("store: insert agent_locations: %w", err)
		}
	}
	return nil
}

// LoadAgentLocations lee TODO agent_locations indexado por agent_id
// (status/export; v1.6). Tolerante con buffers "1.2" aún sin migrar: la
// tabla puede no existir (verificación en sqlite_master, O4) → mapa vacío,
// nunca error.
func (s *Store) LoadAgentLocations(ctx context.Context) (map[string]AgentLocation, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'agent_locations'`).Scan(&n); err != nil {
		return nil, fmt.Errorf("store: inspeccionando sqlite_master: %w", err)
	}
	out := map[string]AgentLocation{}
	if n == 0 {
		return out, nil // buffer 1.2 sin migrar: sin ubicaciones (honesto)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_id, COALESCE(working_directory, ''), host, display_name, updated_at
		FROM agent_locations`)
	if err != nil {
		return nil, fmt.Errorf("store: agent_locations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var l AgentLocation
		if err := rows.Scan(&id, &l.WorkingDirectory, &l.Host, &l.DisplayName, &l.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: escaneando agent_locations: %w", err)
		}
		out[id] = l
	}
	return out, rows.Err()
}

// PruneLocations borra las filas de agent_locations sin refresco desde el
// cutoff (paso (3b) de Compact, §5): un agente vivo refresca su fila en cada
// ciclo, así que una fila vieja es de un agente muerto/podado.
func pruneLocations(tx *sql.Tx, cutoff int64) error {
	if _, err := tx.Exec(`DELETE FROM agent_locations WHERE updated_at < ?`, cutoff); err != nil {
		return fmt.Errorf("store: poda de agent_locations: %w", err)
	}
	return nil
}
