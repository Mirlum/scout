// El ciclo del pipeline (§1.2, §6, paso 4): por cada harness con datos →
// targets de escaneo (D9) → parser (frontera del paso 3, sin tocar) →
// aggregate (deltas §6.1, presupuesto §1.5, cap H1) → store (escritor único,
// C2). Los errores NO abortan el daemon: una fuente ilegible produce
// UNKNOWN (ADR-0008) y la reconciliación reintenta.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/aggregate"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
	"github.com/mirlum/scout/internal/watcher"
	"github.com/mirlum/scout/internal/winpath"
)

// KnownSchemaHashes son los hashes de fixtures REALES validados (A1, §9.5):
// opencode fue verificado empíricamente en el host (v1.4, O1–O5: fixtures
// bd-viva/doble-mundo/harness-cerrado); claude-code se registró con la
// captura real de 2.1.347 (mock Anthropic, 2026-12-15; el mock no altera el
// formato de sesión). Exportado para doctor (paso 5) y el barrido del camino
// frío.
var KnownSchemaHashes = map[string]struct{}{
	"57a786e2ae52bf725b0c645a2141a71c151d89bedbad7f0632889ceff8c7c98a": {}, // opencode 2.4.3 (fixture real del host)
	"3876ed146c55a761a4174c23101482f6745e4107b86ab57275d4ae574fc02881": {}, // claude-code 2.1.347 (captura real vía mock Anthropic, 2026-12-15; el mock no altera el formato de sesión)
}

// dbFileOf extrae params.db del manifiesto sqlite (§3.3: "opencode.db").
func dbFileOf(m *manifest.Manifest) string {
	if v, ok := m.Params["db"].(string); ok {
		return v
	}
	return ""
}

// parseThresholdsOf convierte la config del usuario en los Thresholds del
// parser (active_after/stale_after, §7).
func parseThresholdsOf(cfg config.Config) parse.Thresholds {
	return parse.Thresholds{
		ActiveAfter: cfg.Thresholds.ActiveAfter.D(),
		StaleAfter:  cfg.Thresholds.StaleAfter.D(),
	}
}

// jsonlCursorValue serializa el cursor TEXT de una fuente JSONL (§5: offset
// de archivo).
func jsonlCursorValue(offset int64) string { return strconv.FormatInt(offset, 10) }

// sqliteCursorValue serializa el cursor TEXT de una fuente SQLite: rowid por
// tabla (§5: "rowid/orderBy"; una fuente sqlite tiene cursor por TABLA).
func sqliteCursorValue(m map[string]int64) (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func parseSQLiteCursor(v string) map[string]int64 {
	// La lectura del cursor sqlite por tabla llega con el paso 5 (doctor
	// reporta frescura por tabla); hoy solo se persiste la observación.
	var m map[string]int64
	if err := json.Unmarshal([]byte(v), &m); err != nil || m == nil {
		return map[string]int64{}
	}
	return m
}

// fuenteSegura construye la clave de cursors.fuente (C4, §5): identificador
// relativo con el slug/dir hasheado con la clave local — NUNCA una ruta en
// claro (el canario barre cursors.fuente, §9.2). La entrada se NORMALIZA
// antes de hashear (Encargo 7, I5 — winpath): separadores `/`, mayúsculas y
// formas cortas 8.3 de Windows se canonicalizan — dos variantes de la misma
// ruta producen la MISMA clave y el upsert de cursors jamás crea filas
// distintas por la forma de la ruta.
func fuenteSegura(key *redact.Key, rootRel string) string {
	return key.HMACProject(winpath.Normalize(rootRel))
}

// limpiarCursorsHeredados (Encargo 7, I5): la normalización de la entrada del
// hash puede CAMBIAR la clave de una fuente ya conocida (la fila con la clave
// HEREDADA queda huérfana). Se eliminan SOLO las filas heredadas de los
// targets ACTUALES cuyo input cambió con la normalización — el cursor se
// re-deriva en el primer ciclo SIN pérdida de datos (sqlite re-lee el shape
// completo y reporta los rowids; jsonl re-parsea desde 0 una vez). Las claves
// cuyo input no cambió se conservan intactas.
func limpiarCursorsHeredados(st *store.Store, pipelines []*harnessPipeline, key *redact.Key) error {
	if st == nil || st.Mode() != store.ModeWriter {
		return fmt.Errorf("store: limpieza de cursors heredados exige escritor")
	}
	ctx := context.Background()
	for _, hp := range pipelines {
		if !hp.installed {
			continue
		}
		switch hp.man.Strategy {
		case parse.StrategySQLiteTableScan:
			for _, root := range hp.roots {
				heredada := key.HMACProject("root:" + filepath.ToSlash(root))
				if heredada == fuenteSegura(key, "root:"+root) {
					continue // el input no cambió: la fila sigue vigente
				}
				// La fuente sqlite completa es <hash-root>/<db-file> (§5).
				viejaFuente := heredada + "/" + dbFileOf(hp.man)
				if _, err := st.DB().ExecContext(ctx, `DELETE FROM cursors WHERE fuente = ?`, viejaFuente); err != nil {
					return err
				}
			}
		case parse.StrategyJSONLLineSchema:
			for _, root := range hp.roots {
				for _, slugDir := range watcher.Targets(watcher.Root{Dir: root, Strategy: hp.man.Strategy}) {
					heredada := key.HMACProject(filepath.ToSlash(filepath.Base(slugDir)))
					if heredada == fuenteSegura(key, filepath.ToSlash(filepath.Base(slugDir))) {
						continue
					}
					if _, err := st.DB().ExecContext(ctx, `DELETE FROM cursors WHERE fuente LIKE ?`, heredada+`/%`); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// jsonlRels lista las fuentes posibles de un dir de slug como rutas RELATIVAS
// al slug dir (slash): <uuid>.jsonl y <uuid>/subagents/agent-<id>.jsonl (H2).
// El filtro H6d (nombre-uuid) lo aplica el parser; pasar rels de más es
// inerte para el parser (solo hace lookup en opts).
func jsonlRels(slugDir string) ([]string, error) {
	var rels []string
	root := filepath.ToSlash(slugDir)
	err := filepath.WalkDir(slugDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir // una entrada ilegible no aborta (R2)
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		rel := strings.TrimPrefix(filepath.ToSlash(p), root+"/")
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rels, nil
}

// ciclo ejecuta UN ciclo completo del pipeline sobre todos los harnesses.
func (d *Daemon) ciclo(ctx context.Context, now time.Time) error {
	totalSamples := 0
	for _, hp := range d.pipelines {
		if !hp.installed {
			continue // D3: sin datos no hay nada que vigilar (doctor lo lista, paso 5)
		}
		n, err := d.cicloHarness(ctx, hp, now)
		if err != nil {
			// Un harness con error no aborta a los demás (§3.1); el escaneo
			// se reintenta por la reconciliación (R10).
			d.log.Logger().Error("daemon: ciclo con error (reintento por reconciliación)", "harness", hp.man.Harness, "err", err.Error())
			continue
		}
		totalSamples += n
	}
	if err := d.store.SetMeta("last_reconcile", strconv.FormatInt(now.UnixMilli(), 10)); err != nil {
		return fmt.Errorf("daemon: last_reconcile: %w", err)
	}
	d.log.Logger().Info("daemon: ciclo completo", "muestras", totalSamples, "harnesses", len(d.pipelines))
	// El estado de dedup se escribe POR LOTES (dif incremental por fuente)
	// en cada Ingest — Save aquí solo remata el residual y devuelve el
	// primer error del ciclo (el Save streaming del JSON que reemplaza ya
	// no materializa nada: no hay árbol que serializar, Encargo re-acotado 5).
	t0 := time.Now()
	err := d.dedup.Save()
	d.log.Logger().Debug("daemon: estado de dedup persistido",
		"ms", time.Since(t0).Milliseconds(), "fuentes", d.dedup.Len())
	return err
}

// cicloHarness escanea los targets de un harness y persiste el resultado.
func (d *Daemon) cicloHarness(ctx context.Context, hp *harnessPipeline, now time.Time) (int, error) {
	persisted := 0
	switch hp.man.Strategy {
	case parse.StrategySQLiteTableScan:
		for _, root := range hp.roots {
			n, err := d.cicloSQLiteTarget(ctx, hp, root, now)
			if err != nil {
				return persisted, err
			}
			persisted += n
		}
	case parse.StrategyJSONLLineSchema:
		for _, root := range hp.roots {
			for _, slugDir := range watcher.Targets(watcher.Root{Dir: root, Strategy: hp.man.Strategy}) {
				// Periodic cycle: one sample per session per cycle (§6.1).
				n, err := d.cicloJSONLTarget(ctx, hp, slugDir, now, false, nil)
				if err != nil {
					return persisted, err
				}
				persisted += n
			}
		}
	default:
		// json_dir_scan: estrategia de COMPATIBILIDAD (D2) — desactivada sin
		// dirs JSON de sesiones; sin pasadas en hito 1.
	}
	return persisted, nil
}

// cicloSQLiteTarget: opencode.db etc. (§3.3). El scan lee TODO el shape v2
// cada pasada (proyección explícita, O4/O5); los rowid observados se
// persisten como cursor (§5 cursors: rowid/orderBy por tabla).
func (d *Daemon) cicloSQLiteTarget(ctx context.Context, hp *harnessPipeline, root string, now time.Time) (int, error) {
	fuente := fuenteSegura(d.key, "root:"+filepath.ToSlash(root)) + "/" + dbFileOf(hp.man)
	opts := parse.ScanOptions{KnownSchemaHashes: KnownSchemaHashes}
	res, err := hp.sqlite.Scan(ctx, root, now, hp.redactor, opts)
	if err != nil {
		return 0, err
	}
	deltas, baselines := d.deltasDe(ctx, res.Samples)
	cursor, err := sqliteCursorValue(res.Cursors)
	if err != nil {
		return 0, fmt.Errorf("daemon: cursor sqlite: %w", err)
	}
	// agent_locations (v1.6, LOCAL-ONLY): la ubicación en claro de
	// session_v2.directory (O1, forward-slashes) SOLO va a SU tabla (§5):
	// jamás a samples/attrs/outbox — la frontera de redact no cambia. La
	// conversión a directorio-local NO toca el parser (frontera del paso 3).
	locs := locationsFromSQLite(hp.man.Harness, res, d.host, now.UnixMilli())
	cursorRow := []store.CursorRow{{
		Fuente:    fuente,
		Cursor:    cursor,
		Inode:     "", // SQLite ajeno: el cursor es rowid/orderBy por tabla
		UpdatedAt: now.UnixMilli(),
	}}
	if err := d.store.PersistCycle(ctx, agentRows(res.Agents), res.Samples,
		cursorRow,
		deltas,
		schemaObs(hp.man, res.SchemaHash, res.SchemaIssue, res.Samples),
		d.outboxPayloadFn(),
		locs...,
	); err != nil {
		return 0, fmt.Errorf("daemon: persistiendo ciclo sqlite: %w", err)
	}
	d.putCursors(cursorRow)
	d.saveBaselines(baselines)
	return len(res.Samples), nil
}

// cicloJSONLTarget: claude-code — UN dir de slug por pasada (H4: cursor por
// ARCHIVO session-uuid, jamás por slug; H6d: non-transcripts tolerados).
// fuente-segura = <hash(slug)>/<rel> (C4); el estado de dedup comparte esa
// clave para viajar con su cursor (H1).
//
// soloCambiados: ONLY the sources with new data get a sample, a cursor row
// and a location (the EVENT path). The periodic cycle passes false and
// keeps emitting one sample per session per cycle (§6.1). The event path
// does not need to: a source whose data did not change carries the same
// accumulated values, and writing them again cost one row per source — in a
// storm of 50 events/s over 1000 sessions that was the dominant cost of the
// daemon (§9.4 budget).
//
// solo: the sources to scan (rel to the target). nil = the WHOLE target
// (the periodic cycle, or an event about the directory itself). The event
// path passes the sources the watcher reported: re-scanning every file of
// the target dir on every event was the storm amplification (§9.4).
func (d *Daemon) cicloJSONLTarget(ctx context.Context, hp *harnessPipeline, slugDir string, now time.Time, soloCambiados bool, solo []string) (int, error) {
	slugHash := fuenteSegura(d.key, filepath.ToSlash(filepath.Base(slugDir)))
	opts := parse.JSONLScanOptions{KnownSchemaHashes: KnownSchemaHashes, OnlyChanged: soloCambiados, Only: solo}
	cwds := map[string]string{} // rel → CWD recordado en memoria (§6.2)

	// The EVENT path (solo) does NOT list the target dir: the watcher
	// already reported the sources, and listing + loading the cursor and
	// the state of EVERY source of the dir on every event was the storm
	// amplification (§9.4). The periodic cycle lists the whole target.
	var rels []string
	if len(solo) > 0 {
		rels = parse.RelsWithRoots(solo)
	} else {
		var err error
		rels, err = jsonlRels(slugDir)
		if err != nil {
			return 0, fmt.Errorf("daemon: listando fuentes: %w", err)
		}
	}
	relToFuente := map[string]string{}
	prevInodes := map[string]string{} // rel → file-id del cursor heredado
	fuentes := make([]string, 0, len(rels))
	for _, rel := range rels {
		fuente := slugHash + "/" + rel
		relToFuente[rel] = fuente
		fuentes = append(fuentes, fuente)
	}
	// Los cursors se leen de la CACHÉ en memoria (§9.4): el daemon es el
	// único escritor de la tabla, así que la caché no puede quedar
	// obsoleta. Una consulta por ciclo era el mayor coste de CPU de la
	// tormenta de eventos (la sentencia SQL se compilaba en cada llamada).
	cursors, err := d.cursorRows(ctx, fuentes)
	if err != nil {
		return 0, err
	}
	for _, rel := range rels {
		fuente := slugHash + "/" + rel
		row := cursors[fuente]
		if row.Fuente != "" {
			if off, perr := strconv.ParseInt(strings.TrimSpace(row.Cursor), 10, 64); perr == nil && off >= 0 {
				if opts.Cursors == nil {
					opts.Cursors = map[string]int64{}
				}
				opts.Cursors[rel] = off
			}
			prevInodes[rel] = row.Inode
		}
	}
	// El estado acumulado (H1) se carga BAJO DEMANDA: el parser pide el de
	// las fuentes cuyo estado necesita (las que muestrea o las que fusiona).
	// Cargar un estado cuesta una consulta al buffer, y bajo una tormenta
	// de eventos las fuentes cuyos bytes NO cambiaron son la mayoría: pedirlas
	// todas era el coste dominante del daemon (§9.4).
	//
	// resetRels: fuentes cuyo archivo fue reemplazado (file-id nuevo): su
	// estado heredado NO aplica (se re-parsea desde 0 con estado fresco).
	resetRels := map[string]bool{}
	opts.States = func(rel string) *parse.JSONLSourceState {
		if resetRels[rel] {
			return nil
		}
		fuente, ok := relToFuente[rel]
		if !ok {
			return nil
		}
		st, cwd := d.dedup.State(fuente)
		if st == nil {
			return nil
		}
		if cwd != "" {
			cwds[fuente] = cwd // la clave del cache es la misma fuente-segura
		}
		return st
	}

	res, err := hp.jsonl.Scan(slugDir, now, hp.redactor, opts)
	if err != nil {
		return 0, fmt.Errorf("daemon: jsonl scan: %w", err)
	}

	// FILE-ID (Encargo re-acotado 5, punto 6): un cursor heredado con un
	// file-id DISTINTO al observado ahora significa que el archivo NO es la
	// continuación del transcript (delete + recreate — el file-id nativo de
	// Windows/NTFS lo detecta): el offset del cursor caería A MITAD del
	// archivo nuevo y el estado heredado no aplica → re-parse COMPLETO con
	// estado fresco para esas fuentes (una sola vez; el cursor se re-deriva
	// y el file-id queda actualizado). El estado de dedup de la fuente se
	// OLVIDA en el almacén (Forget: borra sus filas y su fila-meta) — el
	// re-parse completo escribe el estado fresco del archivo nuevo; sin el
	// Forget, una fuente reemplazada podía arrastrar filas de ids que ya no
	// existen hasta la próxima dif (y el acumulado viejo no aplica jamás a
	// un archivo nuevo).
	var resets []string
	for rel, ino := range res.Inodes {
		if prev := prevInodes[rel]; prev != "" && ino != "" && prev != ino {
			resets = append(resets, rel)
		}
	}
	if len(resets) > 0 {
		sort.Strings(resets)
		for _, rel := range resets {
			delete(opts.Cursors, rel)
			resetRels[rel] = true // el estado heredado no aplica al archivo nuevo
			if fuente, ok := relToFuente[rel]; ok {
				d.dedup.Forget(fuente)
			}
		}
		if res, err = hp.jsonl.Scan(slugDir, now, hp.redactor, opts); err != nil {
			return 0, fmt.Errorf("daemon: jsonl scan (re-parse por file-id nuevo): %w", err)
		}
		d.log.Logger().Debug("daemon: file-id nuevo en fuentes del target — re-parse completo con estado fresco",
			"harness", hp.man.Harness, "fuentes", len(resets))
	}

	deltas, baselines := d.deltasDe(ctx, res.Samples)
	// Only the sources that moved need a cursor row: an unchanged source
	// keeps its own (the event path used to write one row per source of the
	// touched dir — the dominant cost of the storm, §9.4).
	changed := map[string]bool{}
	for _, fr := range res.Files {
		changed[fr.Fuente] = fr.Changed
	}
	var cursorRows []store.CursorRow
	for rel, off := range res.Cursors {
		if soloCambiados && !changed[rel] {
			continue
		}
		cursorRows = append(cursorRows, store.CursorRow{
			Fuente:    relToFuente[rel],
			Cursor:    jsonlCursorValue(off),
			Inode:     res.Inodes[rel], // file-id/inodo del OS (sobrevive a renombres, H5)
			UpdatedAt: now.UnixMilli(),
		})
	}
	// A1/§9.5: the observation records the shape OBSERVED in this pass. A
	// pass that parsed NO line observed NO shape: its hash is the hash of
	// the EMPTY shape set, which is not an observation of the harness (and
	// it would mask the real observation: `doctor` reads the LATEST row per
	// harness). Under an event storm it was also one write per event.
	var obs []store.SchemaObsRow
	if res.ParsedLines > 0 {
		obs = schemaObs(hp.man, res.SchemaHash, res.SchemaIssue, res.Samples)
	}
	// A cycle with NOTHING to write does not open a transaction: an event
	// that produced no new data (an append that is not a complete line yet)
	// writes no sample, no cursor, no rollup and no observation. The write
	// transaction (WAL append + commit) was the dominant cost of the storm
	// scenario (§9.4 budget).
	if len(res.Agents) > 0 || len(res.Samples) > 0 || len(cursorRows) > 0 || len(deltas) > 0 || len(obs) > 0 {
		if err := d.store.PersistCycle(ctx, agentRows(res.Agents), res.Samples,
			cursorRows, deltas, obs,
			d.outboxPayloadFn()); err != nil {
			return 0, fmt.Errorf("daemon: persistiendo ciclo jsonl: %w", err)
		}
		d.putCursors(cursorRows)
	}
	d.saveBaselines(baselines)
	// El estado de dedup viaja bajo la MISMA clave fuente-segura que su
	// cursor (H1/C4). res.States llega con la clave rel del parser
	// (frontera del paso 3 intacta); el rekey a la clave de cursors se hace
	// AQUÍ, en el wiring del paso 4 — defecto detectado en la auditoría
	// §9.4: sin él, State() jamás reencontraba el estado (Ingest lo
	// persistía con la clave rel) y el parser reconstruía cada pasada solo
	// con las líneas nuevas: los acumulados de sesión se perdían en cada
	// ciclo y las deltas del §6.1 salían recortadas/clamped.
	rekeyed := make(map[string]*parse.JSONLSourceState, len(res.States))
	for rel, st := range res.States {
		if fuente, ok := relToFuente[rel]; ok {
			rekeyed[fuente] = st
		} else {
			rekeyed[rel] = st
		}
	}
	res.States = rekeyed
	// Budget (§9.4): the dedup-state diff (H1) walks the whole usage map of
	// every source it receives. A source with NO new data has an unchanged
	// state: re-ingesting it was pure amplification — the event path
	// re-scans the whole slug dir while only one file changed (the
	// dominant cost of the storm scenario, §9.4/R9). The unchanged sources
	// are NOT ingested → their persisted state stays exactly as it is (no
	// wipe) and the CWD they carry in memory is preserved (it was ingested
	// when the source last changed; locationsFromJSONL reads it from that
	// same cache).
	resIngest := *res
	resIngest.States = make(map[string]*parse.JSONLSourceState, len(res.States))
	for _, fr := range res.Files {
		if fr.NoNewData {
			continue
		}
		// Event path: a source whose bytes changed but produced NO complete
		// line (a truncated append) keeps its accumulated state too — its
		// state did not change, so re-ingesting it would only repeat the
		// diff of the whole usage map (§9.4 budget).
		if soloCambiados && !fr.Changed {
			continue
		}
		fuente := fr.Fuente
		if f, ok := relToFuente[fr.Fuente]; ok {
			fuente = f
		}
		if st, ok := res.States[fuente]; ok {
			resIngest.States[fuente] = st
		}
	}
	// El estado de dedup se ingresa DESPUÉS del commit (un crash entre ambos
	// es SEGURO: re-leer el offset viejo reproduce los mismos acumulados,
	// H1 "último valor gana"). El CWD recordado viaja solo en memoria.
	//
	// SOLO si hay algo que ingerir: un Ingest vacío igual dispara el conteo
	// del cap global (un COUNT sobre la tabla completa de dedup — millones
	// de filas a escala §9.4), y bajo una tormenta de eventos ese conteo
	// por ciclo era el coste dominante del daemon (§9.4/R9).
	if len(resIngest.States) > 0 {
		d.dedup.Ingest(&resIngest, func(fuente string) string { return cwds[fuente] })
	}
	// agent_locations (v1.6, LOCAL-ONLY): el cwd de las líneas (H3) SOLO va
	// a SU tabla — jamás a samples/attrs/outbox (la frontera de redact no
	// cambia). Tras Ingest, el cwd recordado/inyectado está en el estado de
	// dedup (memoria del daemon, §6.2): las fuentes SIN líneas nuevas este
	// ciclo conservan su cwd previo. La segunda escritura es idempotente
	// (upsert) y un crash entre ambas es seguro: el próximo ciclo la repite.
	locs := locationsFromJSONL(res, relToFuente, d.dedup, d.host, now.UnixMilli(), soloCambiados)
	if len(locs) > 0 {
		if err := d.store.PersistCycle(ctx, nil, nil, nil, nil, nil, nil, locs...); err != nil {
			return 0, fmt.Errorf("daemon: persistiendo agent_locations: %w", err)
		}
	}
	return len(res.Samples), nil
}

// deltasDe calcula los deltas de rollup (§6.1) y aplica los umbrales de
// presupuesto (§1.5) sobre una tanda de muestras. Devuelve los deltas y los
// acumulados nuevos por agente (la base para el siguiente ciclo).
//
// El presupuesto se evalúa por DELTA de la muestra (REQUERIDO §1.5 por
// ventana): los parsers emiten ACUMULADOS de sesión, así que pasar *s.Tokens
// a BudgetEval inflaría la ventana con TODO el histórico — el umbral debe
// dispararse por el consumo de la ventana: deltas ya persistidos en el
// rollup dentro de la ventana + el delta de ESTA muestra (aún no persistido).
func (d *Daemon) deltasDe(ctx context.Context, samples []model.Sample) ([]store.RollupDelta, map[string]aggregate.Cumulative) {
	out := make([]store.RollupDelta, 0, len(samples))
	baselines := map[string]aggregate.Cumulative{}
	var windowSince int64
	if d.budget.WindowMS > 0 {
		windowSince = time.Now().Add(-time.Duration(d.budget.WindowMS) * time.Millisecond).UnixMilli()
	}
	for i := range samples {
		s := &samples[i]
		prev, ok := d.baselines[s.AgentID]
		if !ok {
			prev = d.loadBaseline(s.AgentID)
		}
		delta := aggregate.DeltaOf(prev, *s)
		// Presupuesto por ventana (§1.5 WARNING/CRITICAL por consumo):
		// SOLO ELEVA — nunca degrada un UNKNOWN ni un CRITICAL de E1.
		if d.budget.WindowMS > 0 {
			tok, cost, _, err := d.store.SumWindow(ctx, s.AgentID, windowSince)
			if err == nil {
				// El delta de ESTA muestra aún no está en el rollup.
				windowTok := tok + delta.TokensIn + delta.TokensOut
				windowCost := cost
				if delta.HasCost {
					windowCost += delta.Cost
				}
				if par, hit := aggregate.BudgetEval(windowTok, windowCost, d.budget); hit {
					if par.Estado().Severity() > s.Estado.Severity() {
						s.Aplicar(par) // estado+motivo del par tipado (§1.5)
					}
				}
			}
		}
		// El delta ya fue calculado ANTES de la evaluación de presupuesto:
		// su max_estado debe reflejar el estado FINAL de la muestra (la
		// elevación de presupuesto incluida).
		delta.Estado = s.Estado
		if delta.TokensIn != 0 || delta.TokensOut != 0 || delta.HasCost || s.Estado.IsUnknown() {
			var cost *float64
			if delta.HasCost {
				c := delta.Cost
				cost = &c
			}
			out = append(out, store.RollupDelta{
				BucketStart: delta.BucketStart, AgentID: delta.AgentID,
				TokensIn: delta.TokensIn, TokensOut: delta.TokensOut,
				CostUSD: cost, MaxEstado: delta.Estado, Samples: 1,
			})
		}
		baselines[s.AgentID] = aggregate.CumulativeOf(*s)
	}
	return out, baselines
}

// loadBaseline carga de la DB la última muestra persistida del agente (la
// base de los acumulados; la compactación conserva un ANCLA por agente
// exactamente para esto, C5). Usa CumulativeOf para extraer EXACTAMENTE lo
// mismo que extraería de la muestra en memoria (consistencia del delta).
func (d *Daemon) loadBaseline(agentID string) aggregate.Cumulative {
	_, attrsJSON, tokens, found, err := d.store.LastSample(context.Background(), agentID)
	if err != nil || !found {
		return aggregate.Cumulative{}
	}
	var m map[string]any
	if attrsJSON != "" {
		_ = json.Unmarshal([]byte(attrsJSON), &m)
	}
	s := model.Sample{Attrs: m}
	if tokens.Valid && tokens.Int64 > 0 {
		t := tokens.Int64
		s.Tokens = &t
	}
	return aggregate.CumulativeOf(s)
}

func (d *Daemon) saveBaselines(b map[string]aggregate.Cumulative) {
	for k, v := range b {
		d.baselines[k] = v
	}
}

// outboxPayloadFn produce el payload del sync_outbox para cada muestra
// persistida (§5: JSON ya redactado; el truncado a 8 KB lo aplica el store).
func (d *Daemon) outboxPayloadFn() func(int64, model.Sample) (string, string, error) {
	return func(seq int64, s model.Sample) (string, string, error) {
		b, err := json.Marshal(s)
		if err != nil {
			return "", "", err
		}
		return aggregate.OutboxKind(s), string(b), nil
	}
}

// agentRows convierte los registros de agents de los parsers (§5; D6/X2:
// parent_agent_id persistido; NULL = raíz).
func agentRows(records []parse.AgentRecord) []store.AgentRow {
	out := make([]store.AgentRow, 0, len(records))
	for _, a := range records {
		out = append(out, store.AgentRow{
			AgentID:       a.AgentID,
			Harness:       a.Harness,
			Version:       a.Version,
			ProjectHash:   a.ProjectHash,
			ParentAgentID: a.ParentAgentID,
			FirstSeen:     a.FirstSeen,
			LastSeen:      a.LastSeen,
		})
	}
	return out
}

// locationsFromSQLite construye las filas de agent_locations (v1.6,
// LOCAL-ONLY §5) desde un scan sqlite: session_v2.directory (forward-slashes
// incluso en Windows, O1 — no se normaliza) es la ruta en claro que SOLO va
// a esa tabla. res.Sessions y res.Agents están index-alineados (el parser
// los emite en la misma iteración). Sesiones sin directory → sin fila nueva
// (el upsert conserva la previa; "(desconocida)" es de presentación).
func locationsFromSQLite(harness string, res *parse.SQLiteScanResult, host string, nowMS int64) []store.AgentLocationRow {
	out := make([]store.AgentLocationRow, 0, len(res.Sessions))
	for i := range res.Sessions {
		sess, ag := res.Sessions[i], res.Agents[i]
		if strings.TrimSpace(sess.Directory) == "" {
			continue // sin dato: nada nuevo que persistir (R5: jamás reconstruir)
		}
		out = append(out, store.AgentLocationRow{
			AgentID:          ag.AgentID,
			WorkingDirectory: sess.Directory, // forward-slashes (O1) tal cual
			Host:             host,
			DisplayName:      agentloc.Display(sess.Directory, ag.AgentID),
			UpdatedAt:        nowMS,
		})
	}
	return out
}

// locationsFromJSONL construye las filas de agent_locations (v1.6,
// LOCAL-ONLY §5) desde un scan JSONL: el cwd de las líneas (H3, insumo del
// hash) es la ruta en claro que SOLO va a esa tabla. El cwd por fuente viene
// del estado de dedup ya INGRESADO (el parser trae solo las fuentes tocadas
// este ciclo; Ingest inyecta el cwd recordado — memoria del daemon, §6.2).
// Fuente sin cwd → sin fila nueva (el upsert conserva la previa; R5: jamás
// reconstruir la ruta desde el slug).
func locationsFromJSONL(res *parse.JSONLScanResult, relToFuente map[string]string, dedup *aggregate.DedupStateStore, host string, nowMS int64, soloCambiados bool) []store.AgentLocationRow {
	out := make([]store.AgentLocationRow, 0, len(res.Files))
	for _, f := range res.Files {
		if soloCambiados && !f.Changed {
			continue // the source did not change: its location is already persisted
		}
		fuente := relToFuente[f.Fuente]
		if fuente == "" {
			fuente = f.Fuente // sin cursor asociado (primera pasada fría)
		}
		cwd := ""
		if st, c := dedup.State(fuente); st != nil {
			cwd = c
		}
		if strings.TrimSpace(cwd) == "" {
			continue // sin dato: nada nuevo que persistir (R5)
		}
		out = append(out, store.AgentLocationRow{
			AgentID:          f.AgentID,
			WorkingDirectory: cwd, // tal cual la dio la línea (H3)
			Host:             host,
			DisplayName:      agentloc.Display(cwd, f.AgentID),
			UpdatedAt:        nowMS,
		})
	}
	return out
}

// schemaObs produce la observación de shape del ciclo (A1/§9.5): los
// contadores son deltas del ciclo; last_seen/first_seen los max-ean/min-ean
// el upsert del store.
func schemaObs(m *manifest.Manifest, schemaHash string, issue model.StatusReason, samples []model.Sample) []store.SchemaObsRow {
	if schemaHash == "" {
		return nil
	}
	ok, unknown := 0, 0
	for _, s := range samples {
		if s.Estado.IsUnknown() {
			unknown++
			continue
		}
		ok++
	}
	now := time.Now().UnixMilli()
	return []store.SchemaObsRow{{
		Harness: m.Harness, Strategy: m.Strategy, SchemaHash: schemaHash,
		FirstSeen: now, LastSeen: now, SampleOK: ok, SampleUnknown: unknown,
	}}
}
