// Migración del contrato de identidad (Encargo 7, §5 I4): buffers 1.2/1.3 con
// filas legacy 'harness:<fuente-segura>:<id-nativo>' → composición v1
// 'harness:<id-nativo>' (meta.identity_version = 1).
//
// Reglas de la migración (I4, PROHIBIDO perder muestras — asertado por tests):
//
//   - La MISMA sesión nativa bajo fuentes distintas (el caso real latente: la
//     fuente-segura variaba con la ruta) queda en UNA fila: se conservan el
//     first_seen más antiguo y el last_seen más reciente, y version/project_hash/
//     parent_agent_id se rellenan con el primer valor no vacío (canon: la fila
//     con first_seen más antiguo; desempate determinista por agent_id menor).
//   - samples, samples_rollup (buckets SUMADOS al fusionar), agent_locations,
//     commands y los payloads de sync_outbox se RE-ATRIBUYEN al agent_id
//     canónico; parent_agent_id de TODAS las filas se reescribe con el mapa.
//   - cursors NO se toca: su clave es la fuente-segura (C4), no la identidad.
//   - Todo en UNA transacción del escritor: o migra completo o no toca nada.
package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// parseLegacyAgentID descompone un agent_id legacy
// 'harness:<fuente-segura>:<id-nativo>'. La fuente-segura (hash hex / nombre
// de .db / rel de JSONL) JAMÁS contiene ':' y el id nativo tampoco (los ids
// compuestos de subagentes usan '/'): el PRIMER ':' separa el harness y el
// ÚLTIMO la fuente. Un id con menos de dos ':' ya es de la composición nueva
// (legacy = false, se devuelve intacto).
func parseLegacyAgentID(id string) (harness, fuente, native string, legacy bool) {
	i := strings.IndexByte(id, ':')
	if i < 0 {
		return id, "", "", false
	}
	harness = id[:i]
	rest := id[i+1:]
	j := strings.LastIndexByte(rest, ':')
	if j < 0 {
		return id, "", "", false // composición nueva: harness:<nativo>
	}
	return harness, rest[:j], rest[j+1:], true
}

// nativeDeLegacy compone el id-nativo de identidad v1 desde una fila legacy.
// claude-code legacy: fuente = '<hash>/<uuid>.jsonl' (raíz) o
// '<hash>/<uuid>/subagents/agent-<x>.jsonl' (subagente) → el nativo nuevo del
// subagente es '<uuid>/<x>' (I3: desambiguación por el uuid NATIVO del padre).
// El resto: el nativo legacy ya es el id-nativo (opencode: ses_…; raíces
// claude-code: session-uuid).
func nativeDeLegacy(harness, fuente, native string) string {
	if i := strings.Index(fuente, "/subagents/"); i >= 0 {
		segs := strings.SplitN(fuente, "/", 3) // hash | uuid | subagents/…
		if len(segs) >= 2 && strings.TrimSpace(segs[1]) != "" {
			return segs[1] + "/" + native
		}
	}
	return native
}

// filaAgent es una fila de agents leída para la migración (§5).
type filaAgent struct {
	AgentID       string
	Harness       string
	Version       string
	ProjectHash   string
	ParentAgentID string
	FirstSeen     int64
	LastSeen      int64
}

// selAgentCols construye la proyección de las columnas OPCIONALES de agents
// según lo que la BD realmente tenga (introspección O4/C1: buffers 1.2 sin
// version/project_hash/parent_agent_id — jamás DDL fijo). La proyección
// SIEMPRE devuelve 3 valores (vacío si la columna no existe).
func selAgentCols(tx *sql.Tx) string {
	tiene := map[string]bool{}
	crows, err := tx.Query(`PRAGMA table_info(agents)`)
	if err != nil {
		return `'', '', ''` // fail-open de columnas opcionales: vacío
	}
	defer crows.Close()
	for crows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if crows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) == nil {
			tiene[name] = true
		}
	}
	co := func(col string) string {
		if tiene[col] {
			return `COALESCE(` + col + `, '')`
		}
		return `''`
	}
	return co("version") + `, ` + co("project_hash") + `, ` + co("parent_agent_id")
}

// fusionAgent mezcla N filas legacy del MISMO agente nativo: canon = la de
// first_seen más antiguo (desempate: agent_id menor — determinista); los
// extremos de tiempo ganan (I4) y los campos opcionales se rellenan con el
// primer valor no vacío (canon primero, resto en orden determinista por
// agent_id).
func fusionAgent(filas []filaAgent) filaAgent {
	mejor := 0
	for i := range filas {
		if filas[i].FirstSeen < filas[mejor].FirstSeen ||
			(filas[i].FirstSeen == filas[mejor].FirstSeen && filas[i].AgentID < filas[mejor].AgentID) {
			mejor = i
		}
	}
	ordenadas := []filaAgent{filas[mejor]}
	ordenadas = append(ordenadas, filas[:mejor]...)
	ordenadas = append(ordenadas, filas[mejor+1:]...)
	// Orden determinista del resto (por agent_id).
	for i := 1; i < len(ordenadas); i++ {
		for j := i + 1; j < len(ordenadas); j++ {
			if ordenadas[j].AgentID < ordenadas[i].AgentID {
				ordenadas[i], ordenadas[j] = ordenadas[j], ordenadas[i]
			}
		}
	}
	out := ordenadas[0]
	out.FirstSeen, out.LastSeen = ordenadas[0].FirstSeen, ordenadas[0].LastSeen
	for i := range ordenadas {
		if ordenadas[i].FirstSeen < out.FirstSeen {
			out.FirstSeen = ordenadas[i].FirstSeen
		}
		if ordenadas[i].LastSeen > out.LastSeen {
			out.LastSeen = ordenadas[i].LastSeen
		}
	}
	primerNoVacio := func(get func(filaAgent) string) string {
		for _, f := range ordenadas {
			if v := get(f); strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	out.Version = primerNoVacio(func(f filaAgent) string { return f.Version })
	out.ProjectHash = primerNoVacio(func(f filaAgent) string { return f.ProjectHash })
	// parent_agent_id: el primer valor no vacío; si apunta a un id legacy del
	// propio mapa, el paso (6) de migrateIdentidad lo re-key-ea.
	out.ParentAgentID = primerNoVacio(func(f filaAgent) string { return f.ParentAgentID })
	return out
}

// migrateIdentidad re-key-ea las filas de agents a la composición v1
// (Encargo 7/I4). Devuelve cuántas filas DUPLICADAS desaparecieron por
// fusión (filas legacy − agentes nativos distintos). Idempotente: un buffer
// ya migrado (o nuevo) no tiene filas legacy y no hace nada.
func migrateIdentidad(db *sql.DB) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: begin migración de identidad: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // el Commit/rollback explícito decide

	rows, err := tx.Query(`SELECT agent_id, harness, ` + selAgentCols(tx) + `, first_seen, last_seen FROM agents`)
	if err != nil {
		return 0, fmt.Errorf("store: leyendo agents para migrar identidad: %w", err)
	}
	var legacy []filaAgent
	var nuevos []filaAgent // filas ya en composición v1 (buffer mixto: no debería, se respeta)
	for rows.Next() {
		var f filaAgent
		if err := rows.Scan(&f.AgentID, &f.Harness, &f.Version, &f.ProjectHash, &f.ParentAgentID, &f.FirstSeen, &f.LastSeen); err != nil {
			rows.Close()
			return 0, fmt.Errorf("store: escaneando agents para migrar identidad: %w", err)
		}
		_, _, _, isLegacy := parseLegacyAgentID(f.AgentID)
		if isLegacy {
			legacy = append(legacy, f)
		} else {
			nuevos = append(nuevos, f)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: iterando agents para migrar identidad: %w", err)
	}
	if len(legacy) == 0 {
		return 0, nil // nada que re-key-ear
	}

	// Mapa legacy→v1 y agrupación por id nuevo.
	mapNuevo := map[string]string{}      // agent_id legacy → agent_id v1
	porNuevo := map[string][]filaAgent{} // id v1 → filas legacy que lo producen
	ordenNuevo := []string{}             // orden determinista de inserción
	for _, f := range legacy {
		h, fu, nat, _ := parseLegacyAgentID(f.AgentID)
		nuevo := h + ":" + nativeDeLegacy(h, fu, nat)
		if _, ok := porNuevo[nuevo]; !ok {
			ordenNuevo = append(ordenNuevo, nuevo)
		}
		porNuevo[nuevo] = append(porNuevo[nuevo], f)
		mapNuevo[f.AgentID] = nuevo
	}

	// (1) Insertar las filas v1 fusionadas ANTES de mover las referencias
	// (FK: samples/rollup referencian agents.agent_id, foreign_keys ON).
	for _, nuevo := range ordenNuevo {
		f := fusionAgent(porNuevo[nuevo])
		// El parent de la fila fusionada se traduce AL VUELO si también era
		// legacy del mismo mapa (el resto queda y el paso (6) lo corrige).
		if p, ok := mapNuevo[f.ParentAgentID]; ok {
			f.ParentAgentID = p
		}
		if _, err := tx.Exec(`INSERT INTO agents
			(agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen)
			VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?)
			ON CONFLICT(agent_id) DO UPDATE SET
				version = CASE WHEN excluded.version IS NOT NULL THEN excluded.version ELSE agents.version END,
				project_hash = CASE WHEN excluded.project_hash IS NOT NULL THEN excluded.project_hash ELSE agents.project_hash END,
				parent_agent_id = CASE WHEN excluded.parent_agent_id IS NOT NULL THEN excluded.parent_agent_id ELSE agents.parent_agent_id END,
				first_seen = min(agents.first_seen, excluded.first_seen),
				last_seen = max(agents.last_seen, excluded.last_seen)`,
			nuevo, f.Harness, f.Version, f.ProjectHash, f.ParentAgentID, f.FirstSeen, f.LastSeen); err != nil {
			return 0, fmt.Errorf("store: insertando agent v1 %s: %w", nuevo, err)
		}
	}

	// (2) Muestras: re-atribución completa (jamás se borra una muestra).
	for _, nuevo := range ordenNuevo {
		for _, f := range porNuevo[nuevo] {
			viejo := f.AgentID
			if viejo == nuevo {
				continue
			}
			if _, err := tx.Exec(`UPDATE samples SET agent_id = ? WHERE agent_id = ?`, nuevo, viejo); err != nil {
				return 0, fmt.Errorf("store: re-atribuyendo samples de %s: %w", viejo, err)
			}
		}
	}

	// (3) Rollup: los buckets de las filas fusionadas se SUMAN (I4: sin
	// perder consumos) con la MISMA semántica de severidad del upsert vivo.
	if err := fusionRollup(tx, ordenNuevo, porNuevo); err != nil {
		return 0, err
	}

	// (4) agent_locations: UNA fila por agente (canon + relleno de huecos).
	if err := fusionLocations(tx, ordenNuevo, porNuevo); err != nil {
		return 0, err
	}

	// (5) commands (reservada y vacía en hito 1; por completitud del contrato).
	for _, nuevo := range ordenNuevo {
		for _, f := range porNuevo[nuevo] {
			viejo := f.AgentID
			if viejo == nuevo {
				continue
			}
			if _, err := tx.Exec(`UPDATE commands SET agent_id = ? WHERE agent_id = ?`, nuevo, viejo); err != nil {
				return 0, fmt.Errorf("store: re-atribuyendo commands de %s: %w", viejo, err)
			}
		}
	}

	// (6) parent_agent_id de TODAS las filas (migradas y nuevas) que
	// apuntaban a un id legacy.
	for _, nuevo := range ordenNuevo {
		for _, f := range porNuevo[nuevo] {
			viejo := f.AgentID
			if viejo == nuevo {
				continue
			}
			if _, err := tx.Exec(`UPDATE agents SET parent_agent_id = ? WHERE parent_agent_id = ?`, nuevo, viejo); err != nil {
				return 0, fmt.Errorf("store: re-key-ando parent_agent_id de %s: %w", viejo, err)
			}
		}
	}

	// (7) sync_outbox: los payloads (JSON de la muestra, §5) viajan con el
	// agent_id — se reescribe el valor exacto '"agent_id":"<legacy>"' para
	// que el push futuro (§11) hable la composición vigente. En Go (determinista):
	// replace exacto del valor del campo, sin tocar nada más del payload.
	for _, nuevo := range ordenNuevo {
		for _, f := range porNuevo[nuevo] {
			viejo := f.AgentID
			if viejo == nuevo {
				continue
			}
			viejoJSON := `"agent_id":"` + viejo + `"`
			nuevoJSON := `"agent_id":"` + nuevo + `"`
			rows, err := tx.Query(`SELECT sync_seq, payload FROM sync_outbox WHERE payload LIKE ?`, `%`+viejoJSON+`%`)
			if err != nil {
				return 0, fmt.Errorf("store: leyendo payloads del outbox de %s: %w", viejo, err)
			}
			var afectadas []int64
			for rows.Next() {
				var seq int64
				var p string
				if err := rows.Scan(&seq, &p); err != nil {
					rows.Close()
					return 0, fmt.Errorf("store: escaneando payload de %s: %w", viejo, err)
				}
				if !strings.Contains(p, viejoJSON) {
					continue
				}
				afectadas = append(afectadas, seq)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return 0, fmt.Errorf("store: iterando payloads de %s: %w", viejo, err)
			}
			for _, seq := range afectadas {
				if _, err := tx.Exec(`UPDATE sync_outbox SET payload = replace(payload, ?, ?) WHERE sync_seq = ?`,
					viejoJSON, nuevoJSON, seq); err != nil {
					return 0, fmt.Errorf("store: re-key-ando payload seq=%d de %s: %w", seq, viejo, err)
				}
			}
		}
	}

	// (8) Borrar las filas legacy ya vacías de referencias.
	for _, nuevo := range ordenNuevo {
		for _, f := range porNuevo[nuevo] {
			if _, err := tx.Exec(`DELETE FROM agents WHERE agent_id = ?`, f.AgentID); err != nil {
				return 0, fmt.Errorf("store: borrando agent legacy %s: %w", f.AgentID, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit migración de identidad: %w", err)
	}
	return len(legacy) - len(ordenNuevo), nil
}

// fusionRollup mueve los buckets de samples_rollup de los ids legacy al id v1
// SUMANDO tokens/muestras y tomando la severidad máxima (mismo CASE del
// upsert vivo: OK < WARNING < CRITICAL; UNKNOWN no eleva el máximo, §5).
func fusionRollup(tx *sql.Tx, ordenNuevo []string, porNuevo map[string][]filaAgent) error {
	for _, nuevo := range ordenNuevo {
		for _, f := range porNuevo[nuevo] {
			viejo := f.AgentID
			if viejo == nuevo {
				continue
			}
			rows, err := tx.Query(`SELECT bucket_start, tokens_in, tokens_out, cost_usd, max_estado, samples
			FROM samples_rollup WHERE agent_id = ?`, viejo)
			if err != nil {
				return fmt.Errorf("store: leyendo rollup de %s: %w", viejo, err)
			}
			type bucket struct {
				in, out, samples int64
				cost             float64
				hasCost          bool
				estado           string
			}
			porBucket := map[int64]*bucket{}
			orden := []int64{}
			for rows.Next() {
				var bs, tin, tout, n int64
				var cost sql.NullFloat64
				var estado string
				if err := rows.Scan(&bs, &tin, &tout, &cost, &estado, &n); err != nil {
					rows.Close()
					return fmt.Errorf("store: escaneando rollup de %s: %w", viejo, err)
				}
				b, ok := porBucket[bs]
				if !ok {
					b = &bucket{}
					porBucket[bs] = b
					orden = append(orden, bs)
				}
				b.in += tin
				b.out += tout
				b.samples += n
				if cost.Valid {
					b.cost += cost.Float64
					b.hasCost = true
				}
				if b.estado == "" || severity(estado) > severity(b.estado) {
					b.estado = estado
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return fmt.Errorf("store: iterando rollup de %s: %w", viejo, err)
			}
			if len(orden) == 0 {
				continue
			}
			for _, bs := range orden {
				b := porBucket[bs]
				var cost any
				if b.hasCost {
					cost = b.cost
				}
				// La severidad ya agregada viaja como excluded: el upsert la
				// compara con la fila existente del id v1 (mismo bucket). La
				// severidad de excluded viaja como NÚMERO (misma tabla del
				// upsert vivo: OK < WARNING < CRITICAL; UNKNOWN no eleva).
				if _, err := tx.Exec(`INSERT INTO samples_rollup
				(bucket_start, agent_id, tokens_in, tokens_out, cost_usd, max_estado, samples)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(bucket_start, agent_id) DO UPDATE SET
					tokens_in = tokens_in + excluded.tokens_in,
					tokens_out = tokens_out + excluded.tokens_out,
					cost_usd = CASE
						WHEN excluded.cost_usd IS NULL THEN samples_rollup.cost_usd
						ELSE COALESCE(samples_rollup.cost_usd, 0) + excluded.cost_usd END,
					max_estado = CASE
						WHEN ? > (CASE samples_rollup.max_estado WHEN 'WARNING' THEN 1 WHEN 'CRITICAL' THEN 2 ELSE 0 END)
							THEN excluded.max_estado
						ELSE samples_rollup.max_estado END,
					samples = samples + excluded.samples`,
					bs, nuevo, b.in, b.out, cost, b.estado, b.samples, severity(b.estado)); err != nil {
					return fmt.Errorf("store: fusionando rollup bucket=%d de %s: %w", bs, viejo, err)
				}
			}
			if _, err := tx.Exec(`DELETE FROM samples_rollup WHERE agent_id = ?`, viejo); err != nil {
				return fmt.Errorf("store: borrando rollup de %s: %w", viejo, err)
			}
		}
	}
	return nil
}

// severity ordena estados para max_estado (OK < WARNING < CRITICAL; UNKNOWN
// no compite — §5/C5: "UNKNOWN se cuenta aparte").
func severity(e string) int {
	switch e {
	case "WARNING":
		return 1
	case "CRITICAL":
		return 2
	default:
		return 0
	}
}

// fusionLocations re-atribuye agent_locations al id v1: UNA fila por agente
// (I4) — canon + relleno de huecos (working_directory/display_name/host del
// primer valor no vacío, updated_at máximo).
func fusionLocations(tx *sql.Tx, ordenNuevo []string, porNuevo map[string][]filaAgent) error {
	for _, nuevo := range ordenNuevo {
		filas := porNuevo[nuevo]
		// Las filas legacy de ESTE agente, en orden determinista.
		ids := make([]string, 0, len(filas))
		for _, f := range filas {
			ids = append(ids, f.AgentID)
		}
		for i := 0; i < len(ids); i++ {
			for j := i + 1; j < len(ids); j++ {
				if ids[j] < ids[i] {
					ids[i], ids[j] = ids[j], ids[i]
				}
			}
		}
		var wd, host, display sql.NullString
		var updated int64
		for _, id := range ids {
			var w, h, d sql.NullString
			var u int64
			if err := tx.QueryRow(`SELECT working_directory, host, display_name, updated_at
				FROM agent_locations WHERE agent_id = ?`, id).Scan(&w, &h, &d, &u); err != nil {
				if err == sql.ErrNoRows {
					continue
				}
				return fmt.Errorf("store: leyendo location de %s: %w", id, err)
			}
			if !wd.Valid && w.Valid && strings.TrimSpace(w.String) != "" {
				wd = w
			}
			if !host.Valid && h.Valid && strings.TrimSpace(h.String) != "" {
				host = h
			}
			if !display.Valid && d.Valid && strings.TrimSpace(d.String) != "" {
				display = d
			}
			if u > updated {
				updated = u
			}
			if _, err := tx.Exec(`DELETE FROM agent_locations WHERE agent_id = ?`, id); err != nil {
				return fmt.Errorf("store: borrando location de %s: %w", id, err)
			}
		}
		if !host.Valid || strings.TrimSpace(host.String) == "" {
			continue // sin fila que mover (host NOT NULL, §5)
		}
		if _, err := tx.Exec(`INSERT INTO agent_locations
			(agent_id, working_directory, host, display_name, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(agent_id) DO UPDATE SET
				working_directory = COALESCE(NULLIF(excluded.working_directory, ''), agent_locations.working_directory),
				host = excluded.host,
				display_name = COALESCE(NULLIF(excluded.display_name, ''), agent_locations.display_name),
				updated_at = max(agent_locations.updated_at, excluded.updated_at)`,
			nuevo, wd, host, display, updated); err != nil {
			return fmt.Errorf("store: insertando location v1 de %s: %w", nuevo, err)
		}
	}
	return nil
}
