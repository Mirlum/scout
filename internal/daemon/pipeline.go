// El ciclo del pipeline (Â§1.2, Â§6, paso 4): por cada harness con datos â†’
// targets de escaneo (D9) â†’ parser (frontera del paso 3, sin tocar) â†’
// aggregate (deltas Â§6.1, presupuesto Â§1.5, cap H1) â†’ store (escritor Ãºnico,
// C2). Los errores NO abortan el daemon: una fuente ilegible produce
// UNKNOWN (ADR-0008) y la reconciliaciÃ³n reintenta.
package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"agentwatch/internal/aggregate"
	"agentwatch/internal/config"
	"agentwatch/internal/harness/manifest"
	"agentwatch/internal/harness/model"
	"agentwatch/internal/harness/parse"
	"agentwatch/internal/redact"
	"agentwatch/internal/store"
	"agentwatch/internal/watcher"
)

// KnownSchemaHashes son los hashes de fixtures REALES validados (A1, Â§9.5):
// opencode fue verificado empÃ­ricamente en el host (v1.4, O1â€“O5: fixtures
// bd-viva/doble-mundo/harness-cerrado). claude-code NO se registra: sus
// fixtures son documentales (ORD v1.3) â€” el wiring real pasa SOLO hashes de
// captura real y doctor reporta schema_unverified hasta entonces. Exportado
// para doctor (paso 5) y el barrido del camino frÃ­o.
var KnownSchemaHashes = map[string]struct{}{
	"57a786e2ae52bf725b0c645a2141a71c151d89bedbad7f0632889ceff8c7c98a": {}, // opencode 2.4.3 (fixture real del host)
}

// dbFileOf extrae params.db del manifiesto sqlite (Â§3.3: "opencode.db").
func dbFileOf(m *manifest.Manifest) string {
	if v, ok := m.Params["db"].(string); ok {
		return v
	}
	return ""
}

// parseThresholdsOf convierte la config del usuario en los Thresholds del
// parser (active_after/stale_after, Â§7).
func parseThresholdsOf(cfg config.Config) parse.Thresholds {
	return parse.Thresholds{
		ActiveAfter: cfg.Thresholds.ActiveAfter.D(),
		StaleAfter:  cfg.Thresholds.StaleAfter.D(),
	}
}

// jsonlCursorValue serializa el cursor TEXT de una fuente JSONL (Â§5: offset
// de archivo).
func jsonlCursorValue(offset int64) string { return strconv.FormatInt(offset, 10) }

// sqliteCursorValue serializa el cursor TEXT de una fuente SQLite: rowid por
// tabla (Â§5: "rowid/orderBy"; una fuente sqlite tiene cursor por TABLA).
func sqliteCursorValue(m map[string]int64) (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func parseSQLiteCursor(v string) map[string]int64 {
	// La lectura del cursor sqlite por tabla llega con el paso 5 (doctor
	// reporta frescura por tabla); hoy solo se persiste la observaciÃ³n.
	var m map[string]int64
	if err := json.Unmarshal([]byte(v), &m); err != nil || m == nil {
		return map[string]int64{}
	}
	return m
}

// fuenteSegura construye la clave de cursors.fuente (C4, Â§5): identificador
// relativo con el slug/dir hasheado con la clave local â€” NUNCA una ruta en
// claro (el canario barre cursors.fuente, Â§9.2).
func fuenteSegura(key *redact.Key, rootRel string) string {
	return key.HMACProject(rootRel)
}

// jsonlRels lista las fuentes posibles de un dir de slug como rutas RELATIVAS
// al slug dir (slash): <uuid>.jsonl y <uuid>/subagents/agent-<id>.jsonl (H2).
// El filtro H6d (nombre-uuid) lo aplica el parser; pasar rels de mÃ¡s es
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
			// Un harness con error no aborta a los demÃ¡s (Â§3.1); el escaneo
			// se reintenta por la reconciliaciÃ³n (R10).
			d.log.Logger().Error("daemon: ciclo con error (reintento por reconciliaciÃ³n)", "harness", hp.man.Harness, "err", err.Error())
			continue
		}
		totalSamples += n
	}
	if err := d.store.SetMeta("last_reconcile", strconv.FormatInt(now.UnixMilli(), 10)); err != nil {
		return fmt.Errorf("daemon: last_reconcile: %w", err)
	}
	d.log.Logger().Info("daemon: ciclo completo", "muestras", totalSamples, "harnesses", len(d.pipelines))
	return d.dedup.Save()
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
				n, err := d.cicloJSONLTarget(ctx, hp, slugDir, now)
				if err != nil {
					return persisted, err
				}
				persisted += n
			}
		}
	default:
		// json_dir_scan: estrategia de COMPATIBILIDAD (D2) â€” desactivada sin
		// dirs JSON de sesiones; sin pasadas en hito 1.
	}
	return persisted, nil
}

// cicloSQLiteTarget: opencode.db etc. (Â§3.3). El scan lee TODO el shape v2
// cada pasada (proyecciÃ³n explÃ­cita, O4/O5); los rowid observados se
// persisten como cursor (Â§5 cursors: rowid/orderBy por tabla).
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
	if err := d.store.PersistCycle(ctx, agentRows(res.Agents), res.Samples,
		[]store.CursorRow{{
			Fuente:    fuente,
			Cursor:    cursor,
			Inode:     "", // SQLite ajeno: el cursor es rowid/orderBy por tabla
			UpdatedAt: now.UnixMilli(),
		}},
		deltas,
		schemaObs(hp.man, res.SchemaHash, res.SchemaIssue, res.Samples),
		d.outboxPayloadFn(),
	); err != nil {
		return 0, fmt.Errorf("daemon: persistiendo ciclo sqlite: %w", err)
	}
	d.saveBaselines(baselines)
	return len(res.Samples), nil
}

// cicloJSONLTarget: claude-code â€” UN dir de slug por pasada (H4: cursor por
// ARCHIVO session-uuid, jamÃ¡s por slug; H6d: non-transcripts tolerados).
// fuente-segura = <hash(slug)>/<rel> (C4); el estado de dedup comparte esa
// clave para viajar con su cursor (H1).
func (d *Daemon) cicloJSONLTarget(ctx context.Context, hp *harnessPipeline, slugDir string, now time.Time) (int, error) {
	slugHash := fuenteSegura(d.key, filepath.ToSlash(filepath.Base(slugDir)))
	opts := parse.JSONLScanOptions{KnownSchemaHashes: KnownSchemaHashes}
	cwds := map[string]string{} // rel â†’ CWD recordado en memoria (Â§6.2)

	rels, err := jsonlRels(slugDir)
	if err != nil {
		return 0, fmt.Errorf("daemon: listando fuentes: %w", err)
	}
	relToFuente := map[string]string{}
	for _, rel := range rels {
		fuente := slugHash + "/" + rel
		relToFuente[rel] = fuente
		row, err := d.loadCursor(fuente)
		if err != nil {
			return 0, err
		}
		if row.Fuente != "" {
			if off, perr := strconv.ParseInt(strings.TrimSpace(row.Cursor), 10, 64); perr == nil && off >= 0 {
				if opts.Cursors == nil {
					opts.Cursors = map[string]int64{}
				}
				opts.Cursors[rel] = off
			}
		}
		if st, cwd := d.dedup.State(fuente); st != nil {
			if opts.States == nil {
				opts.States = map[string]*parse.JSONLSourceState{}
			}
			opts.States[rel] = st
			cwds[rel] = cwd
		}
	}

	res, err := hp.jsonl.Scan(slugDir, now, hp.redactor, opts)
	if err != nil {
		return 0, fmt.Errorf("daemon: jsonl scan: %w", err)
	}

	deltas, baselines := d.deltasDe(ctx, res.Samples)
	var cursorRows []store.CursorRow
	for rel, off := range res.Cursors {
		cursorRows = append(cursorRows, store.CursorRow{
			Fuente:    relToFuente[rel],
			Cursor:    jsonlCursorValue(off),
			Inode:     res.Inodes[rel], // file-id/inodo del OS (sobrevive a renombres, H5)
			UpdatedAt: now.UnixMilli(),
		})
	}
	if err := d.store.PersistCycle(ctx, agentRows(res.Agents), res.Samples,
		cursorRows, deltas, schemaObs(hp.man, res.SchemaHash, res.SchemaIssue, res.Samples),
		d.outboxPayloadFn()); err != nil {
		return 0, fmt.Errorf("daemon: persistiendo ciclo jsonl: %w", err)
	}
	d.saveBaselines(baselines)
	// El estado de dedup se ingresa DESPUÃ‰S del commit (un crash entre ambos
	// es SEGURO: re-leer el offset viejo reproduce los mismos acumulados,
	// H1 "Ãºltimo valor gana"). El CWD recordado viaja solo en memoria.
	d.dedup.Ingest(res, func(rel string) string { return cwds[rel] })
	return len(res.Samples), nil
}

// deltasDe calcula los deltas de rollup (Â§6.1) y aplica los umbrales de
// presupuesto (Â§1.5) sobre una tanda de muestras. Devuelve los deltas y los
// acumulados nuevos por agente (la base para el siguiente ciclo).
//
// El presupuesto se evalÃºa por DELTA de la muestra (REQUERIDO Â§1.5 por
// ventana): los parsers emiten ACUMULADOS de sesiÃ³n, asÃ­ que pasar *s.Tokens
// a BudgetEval inflarÃ­a la ventana con TODO el histÃ³rico â€” el umbral debe
// dispararse por el consumo de la ventana: deltas ya persistidos en el
// rollup dentro de la ventana + el delta de ESTA muestra (aÃºn no persistido).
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
		// Presupuesto por ventana (Â§1.5 WARNING/CRITICAL por consumo):
		// SOLO ELEVA â€” nunca degrada un UNKNOWN ni un CRITICAL de E1.
		if d.budget.WindowMS > 0 {
			tok, cost, _, err := d.store.SumWindow(ctx, s.AgentID, windowSince)
			if err == nil {
				// El delta de ESTA muestra aÃºn no estÃ¡ en el rollup.
				windowTok := tok + delta.TokensIn + delta.TokensOut
				windowCost := cost
				if delta.HasCost {
					windowCost += delta.Cost
				}
				if estado, reason := aggregate.BudgetEval(windowTok, windowCost, d.budget); estado != "" {
					if estado.Severity() > s.Estado.Severity() {
						s.Estado, s.Reason = estado, reason
					}
				}
			}
		}
		// El delta ya fue calculado ANTES de la evaluaciÃ³n de presupuesto:
		// su max_estado debe reflejar el estado FINAL de la muestra (la
		// elevaciÃ³n de presupuesto incluida).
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

// loadBaseline carga de la DB la Ãºltima muestra persistida del agente (la
// base de los acumulados; la compactaciÃ³n conserva un ANCLA por agente
// exactamente para esto, C5). Usa CumulativeOf para extraer EXACTAMENTE lo
// mismo que extraerÃ­a de la muestra en memoria (consistencia del delta).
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

func (d *Daemon) loadCursor(fuente string) (store.CursorRow, error) {
	row := store.CursorRow{}
	err := d.store.DB().QueryRowContext(context.Background(),
		`SELECT fuente, cursor, COALESCE(inode, ''), updated_at FROM cursors WHERE fuente = ?`, fuente).
		Scan(&row.Fuente, &row.Cursor, &row.Inode, &row.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return store.CursorRow{}, nil
		}
		return store.CursorRow{}, fmt.Errorf("daemon: cursor de %s: %w", fuente, err)
	}
	return row, nil
}

// outboxPayloadFn produce el payload del sync_outbox para cada muestra
// persistida (Â§5: JSON ya redactado; el truncado a 8 KB lo aplica el store).
func (d *Daemon) outboxPayloadFn() func(int64, model.Sample) (string, string, error) {
	return func(seq int64, s model.Sample) (string, string, error) {
		b, err := json.Marshal(s)
		if err != nil {
			return "", "", err
		}
		return aggregate.OutboxKind(s), string(b), nil
	}
}

// agentRows convierte los registros de agents de los parsers (Â§5; D6/X2:
// parent_agent_id persistido; NULL = raÃ­z).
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

// schemaObs produce la observaciÃ³n de shape del ciclo (A1/Â§9.5): los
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
