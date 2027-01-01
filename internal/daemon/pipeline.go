// The pipeline cycle (§1.2, §6, step 4): for each harness with data →
// scan targets (D9) → parser (the step 3 boundary, untouched) →
// aggregate (deltas §6.1, budget §1.5, cap H1) → store (single writer,
// C2). The errors do NOT abort the daemon: an unreadable source produces
// UNKNOWN (ADR-0008) and the reconciliation retries.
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

// KnownSchemaHashes are the hashes of the REAL validated fixtures (A1,
// §9.5): opencode was verified empirically on the host (v1.4, O1–O5: fixtures
// bd-viva/doble-mundo/harness-cerrado); claude-code was registered with the
// real 2.1.347 capture (mock Anthropic, 2026-12-15; the mock does not change
// the session format). Exported for doctor (step 5) and the cold path scan.
var KnownSchemaHashes = map[string]struct{}{
	"57a786e2ae52bf725b0c645a2141a71c151d89bedbad7f0632889ceff8c7c98a": {}, // opencode 2.4.3 (real host fixture)
	"3876ed146c55a761a4174c23101482f6745e4107b86ab57275d4ae574fc02881": {}, // claude-code 2.1.347 (real capture via mock Anthropic, 2026-12-15; the mock does not change the session format)
	"9b8f729e5334ce7e1119a55641c06f133d79c222d5ecde68f63aa040c86a3a50": {}, // antigravity desktop transcript (~/.gemini/antigravity, real host shape, 2026-12-30; title/workspace from summaries pb, model from conversation .db when present)
	"b49e1a48b5cc94dd4828625d58ebac9f5ec2fb2ee8a6c00c27caa348c20503ae": {}, // antigravity-ide transcript (~/.gemini/antigravity-ide, real host shape, 2026-12-30)
	"ed3ed915e351f344c86085467edd37b080a441dfd8f7a92bcf3734a48f45edae": {}, // codex rollout 0.180.0 (sessions/YYYY/MM/DD/rollout-*.jsonl; capture 2026-12-31, real binary + local mock Responses API; title from state_5.sqlite LOCAL-ONLY)
}

// dbFileOf extracts params.db from the sqlite manifest (§3.3: "opencode.db").
func dbFileOf(m *manifest.Manifest) string {
	if v, ok := m.Params["db"].(string); ok {
		return v
	}
	return ""
}

// parseThresholdsOf converts the user config into the parser Thresholds
// (active_after/stale_after, §7).
func parseThresholdsOf(cfg config.Config) parse.Thresholds {
	return parse.Thresholds{
		ActiveAfter: cfg.Thresholds.ActiveAfter.D(),
		StaleAfter:  cfg.Thresholds.StaleAfter.D(),
	}
}

// jsonlCursorValue serializes the TEXT cursor of a JSONL source (§5: file
// offset).
func jsonlCursorValue(offset int64) string { return strconv.FormatInt(offset, 10) }

// sqliteCursorValue serializes the TEXT cursor of a SQLite source: rowid per
// table (§5: "rowid/orderBy"; a sqlite source has one cursor per TABLE).
func sqliteCursorValue(m map[string]int64) (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func parseSQLiteCursor(v string) map[string]int64 {
	// The per-table sqlite cursor read arrives with step 5 (doctor reports
	// freshness per table); today only the observation is persisted.
	var m map[string]int64
	if err := json.Unmarshal([]byte(v), &m); err != nil || m == nil {
		return map[string]int64{}
	}
	return m
}

// safeSource builds the cursors.fuente key (C4, §5): a relative identifier
// with the slug/dir hashed with the local key — NEVER a clear-text path (the
// canary sweeps cursors.fuente, §9.2). The input is NORMALIZED before
// hashing (Task 7, I5 — winpath): separators `/`, upper-case and the Windows
// 8.3 short forms are canonicalized — two variants of the same path produce
// the SAME key and the cursors upsert never creates distinct rows for
// different shapes of the path.
func safeSource(key *redact.Key, rootRel string) string {
	return key.HMACProject(winpath.Normalize(rootRel))
}

// limpiarCursorsHeredados (Task 7, I5): the normalization of the hash input
// can CHANGE the key of an already known source (the row with the LEGACY key
// is orphaned). ONLY the legacy rows of the CURRENT targets whose input
// changed with the normalization are deleted — the cursor is re-derived on
// the first cycle WITHOUT data loss (sqlite re-reads the full shape and
// reports the rowids; jsonl re-parses from 0 once). The keys whose input did
// not change are kept intact.
func limpiarCursorsHeredados(st *store.Store, pipelines []*harnessPipeline, key *redact.Key) error {
	if st == nil || st.Mode() != store.ModeWriter {
		return fmt.Errorf("store: the legacy cursors cleanup requires the writer")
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
				if heredada == safeSource(key, "root:"+root) {
					continue // the input did not change: the row is still valid
				}
				// The full sqlite source is <hash-root>/<db-file> (§5).
				viejaFuente := heredada + "/" + dbFileOf(hp.man)
				if _, err := st.DB().ExecContext(ctx, `DELETE FROM cursors WHERE fuente = ?`, viejaFuente); err != nil {
					return err
				}
			}
		case parse.StrategyJSONLLineSchema:
			for _, root := range hp.roots {
				for _, slugDir := range watcher.Targets(watcher.Root{Dir: root, Strategy: hp.man.Strategy}) {
					heredada := key.HMACProject(filepath.ToSlash(filepath.Base(slugDir)))
					if heredada == safeSource(key, filepath.ToSlash(filepath.Base(slugDir))) {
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

// jsonlRels lists the possible sources of a slug dir as paths RELATIVE to the
// slug dir (slash): <uuid>.jsonl and <uuid>/subagents/agent-<id>.jsonl (H2).
// The H6d filter (uuid name) is applied by the parser; passing extra rels is
// inert for the parser (it only does a lookup in opts).
func jsonlRels(slugDir string) ([]string, error) {
	var rels []string
	root := filepath.ToSlash(slugDir)
	err := filepath.WalkDir(slugDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir // an unreadable entry does not abort (R2)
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

// runCycle runs ONE full pipeline cycle over all the harnesses.
func (d *Daemon) runCycle(ctx context.Context, now time.Time) error {
	totalSamples := 0
	for _, hp := range d.pipelines {
		if !hp.installed {
			continue // D3: no data means there is nothing to watch (doctor lists it, step 5)
		}
		n, err := d.cicloHarness(ctx, hp, now)
		if err != nil {
			// A harness with an error does not abort the others (§3.1); the
			// scan is retried by the reconciliation (R10).
			d.log.Logger().Error("daemon: cycle with error (retried by the reconciliation)", "harness", hp.man.Harness, "err", err.Error())
			continue
		}
		totalSamples += n
	}
	// v1.18: definition discovery (reconcile cycle, NOT per event — §9.4). It
	// runs AFTER the harness loop so THIS cycle's agent_locations (the workdirs
	// the project-scope sources resolve against) are already persisted. It is
	// best-effort and NON-FATAL: a definitions failure never aborts the cycle.
	d.scanDefinitions(ctx, now)
	if err := d.store.SetMeta("last_reconcile", strconv.FormatInt(now.UnixMilli(), 10)); err != nil {
		return fmt.Errorf("daemon: last_reconcile: %w", err)
	}
	d.log.Logger().Info("daemon: full cycle", "samples", totalSamples, "harnesses", len(d.pipelines))
	// The dedup state is written IN BATCHES (incremental delta per source)
	// on each Ingest — the Save here only finishes the residual and returns
	// the first error of the cycle (the streaming Save of the JSON that
	// replaces it no longer materializes anything: there is no tree to
	// serialize, Task re-scoped 5).
	t0 := time.Now()
	err := d.dedup.Save()
	d.log.Logger().Debug("daemon: dedup state persisted",
		"ms", time.Since(t0).Milliseconds(), "sources", d.dedup.Len())
	return err
}

// cicloHarness scans the targets of a harness and persists the result.
func (d *Daemon) cicloHarness(ctx context.Context, hp *harnessPipeline, now time.Time) (int, error) {
	persisted := 0
	switch hp.man.Strategy {
	case parse.StrategySQLiteTableScan:
		for _, root := range hp.roots {
			n, err := d.sqliteTargetCycle(ctx, hp, root, now)
			if err != nil {
				return persisted, err
			}
			persisted += n
		}
	case parse.StrategyJSONLLineSchema:
		for _, root := range hp.roots {
			for _, slugDir := range watcher.Targets(watcher.Root{Dir: root, Strategy: hp.man.Strategy}) {
				// Periodic cycle: one sample per session per cycle (§6.1).
				n, err := d.jsonlTargetCycle(ctx, hp, slugDir, now, false, nil)
				if err != nil {
					return persisted, err
				}
				persisted += n
			}
		}
	case parse.StrategyJSONLBrain:
		for _, root := range hp.roots {
			n, err := d.brainTargetCycle(ctx, hp, root, now)
			if err != nil {
				return persisted, err
			}
			persisted += n
		}
	case parse.StrategyJSONLRollout:
		for _, root := range hp.roots {
			n, err := d.rolloutTargetCycle(ctx, hp, root, now)
			if err != nil {
				return persisted, err
			}
			persisted += n
		}
	default:
		// json_dir_scan: COMPATIBILITY strategy (D2) — disabled without the
		// session JSON dirs; no passes in milestone 1.
	}
	return persisted, nil
}

// sqliteTargetCycle: opencode.db etc. (§3.3). The scan reads the WHOLE v2
// shape on every pass (explicit projection, O4/O5); the observed rowids are
// persisted as the cursor (§5 cursors: rowid/orderBy per table).
func (d *Daemon) sqliteTargetCycle(ctx context.Context, hp *harnessPipeline, root string, now time.Time) (int, error) {
	fuente := safeSource(d.key, "root:"+filepath.ToSlash(root)) + "/" + dbFileOf(hp.man)
	opts := parse.ScanOptions{KnownSchemaHashes: KnownSchemaHashes}
	res, err := hp.sqlite.Scan(ctx, root, now, hp.redactor, opts)
	if err != nil {
		return 0, err
	}
	deltas, baselines := d.deltasDe(ctx, res.Samples)
	cursor, err := sqliteCursorValue(res.Cursors)
	if err != nil {
		return 0, fmt.Errorf("daemon: sqlite cursor: %w", err)
	}
	// agent_locations (v1.6, LOCAL-ONLY): the clear-text location of
	// session_v2.directory (O1, forward-slashes) goes ONLY to ITS table
	// (§5): never to samples/attrs/outbox — the redact boundary does not
	// change. The conversion to a local directory does NOT touch the parser
	// (the step 3 boundary).
	locs := locationsFromSQLite(hp.man.Harness, res, d.host, now.UnixMilli())
	cursorRow := []store.CursorRow{{
		Fuente:    fuente,
		Cursor:    cursor,
		Inode:     "", // foreign SQLite: the cursor is rowid/orderBy per table
		UpdatedAt: now.UnixMilli(),
	}}
	if err := d.store.PersistCycle(ctx, agentRows(res.Agents), res.Samples,
		cursorRow,
		deltas,
		schemaObs(hp.man, res.SchemaHash, res.SchemaIssue, res.Samples),
		d.outboxPayloadFn(),
		locs...,
	); err != nil {
		return 0, fmt.Errorf("daemon: persisting the sqlite cycle: %w", err)
	}
	d.putCursors(cursorRow)
	d.saveBaselines(baselines)
	return len(res.Samples), nil
}

// brainTargetCycle: antigravity (jsonl_brain) — the WHOLE root per pass (the
// same "full read" model as sqlite_table_scan): the parser lists and reads
// every `brain/<uuid>/` transcript each cycle. There is NO cursor nor dedup
// state (the session totals are cumulative; the caller diffs against the
// baseline, §6.1). Antigravity transcripts are small (hundreds of KB).
func (d *Daemon) brainTargetCycle(ctx context.Context, hp *harnessPipeline, root string, now time.Time) (int, error) {
	opts := parse.JSONLBrainScanOptions{KnownSchemaHashes: KnownSchemaHashes}
	res, err := hp.brain.Scan(root, now, hp.redactor, opts)
	if err != nil {
		return 0, err
	}
	deltas, baselines := d.deltasDe(ctx, res.Samples)
	// A1/§9.5: only a pass that PARSED a line observed a shape (an empty
	// brain/ dir hashes the empty shape set, which is not an observation).
	var obs []store.SchemaObsRow
	if res.ParsedLines > 0 {
		obs = schemaObs(hp.man, res.SchemaHash, res.SchemaIssue, res.Samples)
	}
	// agent_locations (v1.7, LOCAL-ONLY): title + workspace decoded from the
	// summaries protobuf go ONLY to that table (never samples/attrs/outbox).
	locs := locationsFromBrain(res, d.host, now.UnixMilli())
	if len(res.Agents) > 0 || len(res.Samples) > 0 || len(deltas) > 0 || len(obs) > 0 || len(locs) > 0 {
		if err := d.store.PersistCycle(ctx, agentRows(res.Agents), res.Samples,
			nil, deltas, obs,
			d.outboxPayloadFn(), locs...); err != nil {
			return 0, fmt.Errorf("daemon: persisting the jsonl_brain cycle: %w", err)
		}
	}
	d.saveBaselines(baselines)
	return len(res.Samples), nil
}

// rolloutTargetCycle: codex (jsonl_rollout) — the WHOLE root per pass (same
// full-read model as jsonl_brain/sqlite: the strategy walks the dated
// sessions/ tree and reads every rollout; no cursor nor dedup state — the
// tokens are the cumulative thread_token_usage and the caller diffs against
// the baseline, §6.1).
func (d *Daemon) rolloutTargetCycle(ctx context.Context, hp *harnessPipeline, root string, now time.Time) (int, error) {
	opts := parse.JSONLRolloutScanOptions{KnownSchemaHashes: KnownSchemaHashes}
	res, err := hp.rollout.Scan(root, now, hp.redactor, opts)
	if err != nil {
		return 0, err
	}
	deltas, baselines := d.deltasDe(ctx, res.Samples)
	// A1/§9.5: only a pass that PARSED a line observed a shape.
	var obs []store.SchemaObsRow
	if res.ParsedLines > 0 {
		obs = schemaObs(hp.man, res.SchemaHash, res.SchemaIssue, res.Samples)
	}
	// agent_locations (LOCAL-ONLY): cwd from session_meta, title from the
	// state DB (pattern-redacted before persisting) and verified sub-agent
	// display name go ONLY to that table (never samples/attrs/outbox).
	locs := locationsFromRollout(res, d.host, now.UnixMilli())
	if len(res.Agents) > 0 || len(res.Samples) > 0 || len(deltas) > 0 || len(obs) > 0 || len(locs) > 0 {
		if err := d.store.PersistCycle(ctx, agentRows(res.Agents), res.Samples,
			nil, deltas, obs,
			d.outboxPayloadFn(), locs...); err != nil {
			return 0, fmt.Errorf("daemon: persisting the jsonl_rollout cycle: %w", err)
		}
	}
	d.saveBaselines(baselines)
	return len(res.Samples), nil
}

// locationsFromRollout builds the agent_locations rows for a jsonl_rollout
// scan (LOCAL-ONLY): workspace from session_meta.cwd, the content-derived
// title from state_5.sqlite and the verified sub-agent display name (both
// pattern-redacted before persisting). A session with none of them stays out
// (the upsert keeps the previous row; never invented).
func locationsFromRollout(res *parse.JSONLRolloutScanResult, host string, nowMS int64) []store.AgentLocationRow {
	out := make([]store.AgentLocationRow, 0, len(res.Files))
	for _, f := range res.Files {
		ws := strings.TrimSpace(f.Workspace)
		title := strings.TrimSpace(f.Title)
		sub := strings.TrimSpace(f.Subagent)
		if ws == "" && title == "" && sub == "" {
			continue
		}
		if title != "" {
			title = redact.PatternRedact(title)
		}
		if sub != "" {
			sub = redact.PatternRedact(sub)
		}
		out = append(out, store.AgentLocationRow{
			AgentID:          f.AgentID,
			WorkingDirectory: ws,
			Host:             host,
			DisplayName:      agentloc.Display(ws, f.AgentID),
			Title:            title,
			Subagent:         sub,
			UpdatedAt:        nowMS,
		})
	}
	return out
}

// jsonlTargetCycle: claude-code — ONE slug dir per pass (H4: the cursor is
// per session-uuid FILE, never per slug; H6d: non-transcripts tolerated).
// safe-source = <hash(slug)>/<rel> (C4); the dedup state shares that key to
// travel with its cursor (H1).
//
// onlyChanged: ONLY the sources with new data get a sample, a cursor row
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
func (d *Daemon) jsonlTargetCycle(ctx context.Context, hp *harnessPipeline, slugDir string, now time.Time, onlyChanged bool, solo []string) (int, error) {
	slugHash := safeSource(d.key, filepath.ToSlash(filepath.Base(slugDir)))
	opts := parse.JSONLScanOptions{KnownSchemaHashes: KnownSchemaHashes, OnlyChanged: onlyChanged, Only: solo}
	cwds := map[string]string{} // rel → CWD remembered in memory (§6.2)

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
			return 0, fmt.Errorf("daemon: listing the sources: %w", err)
		}
	}
	relToFuente := map[string]string{}
	prevInodes := map[string]string{} // rel → file-id of the legacy cursor
	fuentes := make([]string, 0, len(rels))
	for _, rel := range rels {
		fuente := slugHash + "/" + rel
		relToFuente[rel] = fuente
		fuentes = append(fuentes, fuente)
	}
	// The cursors are read from the in-memory CACHE (§9.4): the daemon is
	// the only writer of the table, so the cache cannot become stale. One
	// query per cycle was the biggest CPU cost of the event storm (the SQL
	// statement was compiled on every call).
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
	// The accumulated state (H1) is loaded ON DEMAND: the parser asks for the
	// one of the sources whose state it needs (the ones it samples or merges).
	// Loading a state costs a query to the buffer, and under an event storm
	// the sources whose bytes did NOT change are the majority: asking for
	// all of them was the dominant cost of the daemon (§9.4).
	//
	// resetRels: the sources whose file was replaced (new file-id): their
	// legacy state does NOT apply (they are re-parsed from 0 with a fresh
	// state).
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
			cwds[fuente] = cwd // the cache key is the same safe source
		}
		return st
	}

	res, err := hp.jsonl.Scan(slugDir, now, hp.redactor, opts)
	if err != nil {
		return 0, fmt.Errorf("daemon: jsonl scan: %w", err)
	}

	// FILE-ID (Task re-scoped 5, point 6): a legacy cursor with a file-id
	// DIFFERENT from the one observed now means the file is NOT the
	// continuation of the transcript (delete + recreate — the native
	// Windows/NTFS file-id detects it): the cursor offset would fall IN THE
	// MIDDLE of the new file and the legacy state does not apply → a FULL
	// re-parse with a fresh state for those sources (once; the cursor is
	// re-derived and the file-id is updated). The dedup state of the source
	// is FORGOTTEN in the store (Forget: it deletes its rows and its meta
	// row) — the full re-parse writes the fresh state of the new file;
	// without the Forget, a replaced source could carry rows of ids that no
	// longer exist until the next delta (and the old accumulated state never
	// applies to a new file).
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
			resetRels[rel] = true // the legacy state does not apply to the new file
			if fuente, ok := relToFuente[rel]; ok {
				d.dedup.Forget(fuente)
			}
		}
		if res, err = hp.jsonl.Scan(slugDir, now, hp.redactor, opts); err != nil {
			return 0, fmt.Errorf("daemon: jsonl scan (re-parse for the new file-id): %w", err)
		}
		d.log.Logger().Debug("daemon: new file-id in the sources of the target — full re-parse with a fresh state",
			"harness", hp.man.Harness, "sources", len(resets))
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
		if onlyChanged && !changed[rel] {
			continue
		}
		cursorRows = append(cursorRows, store.CursorRow{
			Fuente:    relToFuente[rel],
			Cursor:    jsonlCursorValue(off),
			Inode:     res.Inodes[rel], // OS file-id/inode (survives renames, H5)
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
			return 0, fmt.Errorf("daemon: persisting the jsonl cycle: %w", err)
		}
		d.putCursors(cursorRows)
	}
	d.saveBaselines(baselines)
	// The dedup state travels under the SAME safe-source key as its cursor
	// (H1/C4). res.States arrives with the parser's rel key (the step 3
	// boundary intact); the rekey to the cursors key is done HERE, in the
	// step 4 wiring — a defect detected in the §9.4 audit: without it,
	// State() never found the state again (Ingest persisted it with the rel
	// key) and the parser rebuilt every pass with only the new lines: the
	// session accumulated values were lost on every cycle and the §6.1
	// deltas came out truncated/clamped.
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
		if onlyChanged && !fr.Changed {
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
	// The dedup state is ingested AFTER the commit (a crash between the two
	// is SAFE: re-reading the old offset reproduces the same accumulated
	// values, H1 "last value wins"). The remembered CWD travels only in
	// memory.
	//
	// ONLY if there is something to ingest: an empty Ingest still triggers
	// the global cap count (a COUNT over the full dedup table — millions of
	// rows at the §9.4 scale), and under an event storm that count per
	// cycle was the dominant cost of the daemon (§9.4/R9).
	if len(resIngest.States) > 0 {
		d.dedup.Ingest(&resIngest, func(fuente string) string { return cwds[fuente] })
	}
	// agent_locations (v1.6, LOCAL-ONLY): the cwd of the lines (H3) goes
	// ONLY to ITS table — never to samples/attrs/outbox (the redact boundary
	// does not change). After Ingest, the remembered/injected cwd is in the
	// dedup state (the daemon's memory, §6.2): the sources WITHOUT new
	// lines this cycle keep their previous cwd. The second write is
	// idempotent (upsert) and a crash between the two is safe: the next
	// cycle repeats it.
	locs := locationsFromJSONL(res, relToFuente, d.dedup, d.host, now.UnixMilli(), onlyChanged)
	if len(locs) > 0 {
		if err := d.store.PersistCycle(ctx, nil, nil, nil, nil, nil, nil, locs...); err != nil {
			return 0, fmt.Errorf("daemon: persisting agent_locations: %w", err)
		}
	}
	return len(res.Samples), nil
}

// deltasDe computes the rollup deltas (§6.1) and applies the budget
// thresholds (§1.5) over a batch of samples. It returns the deltas and the
// new accumulated values per agent (the base for the next cycle).
//
// The budget is evaluated by the sample DELTA (REQUIRED by §1.5 per window):
// the parsers emit session ACCUMULATED values, so passing *s.Tokens to
// BudgetEval would inflate the window with the WHOLE history — the threshold
// must fire on the consumption of the window: the deltas already persisted in
// the rollup within the window + the delta of THIS sample (not yet
// persisted).
func (d *Daemon) deltasDe(ctx context.Context, samples []model.Sample) ([]store.RollupDelta, map[string]aggregate.Cumulative) {
	out := make([]store.RollupDelta, 0, len(samples))
	baselines := map[string]aggregate.Cumulative{}
	budget := d.getBudget()
	var windowSince int64
	if budget.WindowMS > 0 {
		windowSince = time.Now().Add(-time.Duration(budget.WindowMS) * time.Millisecond).UnixMilli()
	}
	for i := range samples {
		s := &samples[i]
		prev, ok := d.baselines[s.AgentID]
		if !ok {
			prev = d.loadBaseline(s.AgentID)
		}
		delta := aggregate.DeltaOf(prev, *s)
		// Budget per window (§1.5 WARNING/CRITICAL per consumption):
		// it ONLY RAISES — it never degrades an UNKNOWN nor a CRITICAL of E1.
		if budget.WindowMS > 0 {
			tok, cost, _, err := d.store.SumWindow(ctx, s.AgentID, windowSince)
			if err == nil {
				// The delta of THIS sample is not in the rollup yet.
				windowTok := tok + delta.TokensIn + delta.TokensOut
				windowCost := cost
				if delta.HasCost {
					windowCost += delta.Cost
				}
				if par, hit := aggregate.BudgetEval(windowTok, windowCost, budget); hit {
					if par.Estado().Severity() > s.Estado.Severity() {
						s.Aplicar(par) // state+motive of the typed pair (§1.5)
					}
				}
			}
		}
		// The delta was computed BEFORE the budget evaluation: its max_estado
		// must reflect the FINAL state of the sample (the budget raise
		// included).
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

// loadBaseline loads the last persisted sample of the agent from the DB (the
// base of the accumulated values; the compaction keeps one ANCHOR per agent
// exactly for this, C5). It uses CumulativeOf to extract EXACTLY what it
// would extract from the in-memory sample (delta consistency).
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

// outboxPayloadFn produces the sync_outbox payload for each persisted sample
// (§5: JSON already redacted; the store applies the 8 KB truncation).
func (d *Daemon) outboxPayloadFn() func(int64, model.Sample) (string, string, error) {
	return func(seq int64, s model.Sample) (string, string, error) {
		b, err := json.Marshal(s)
		if err != nil {
			return "", "", err
		}
		return aggregate.OutboxKind(s), string(b), nil
	}
}

// agentRows converts the agents records of the parsers (§5; D6/X2:
// persisted parent_agent_id; NULL = root).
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

// locationsFromSQLite builds the agent_locations rows (v1.6,
// LOCAL-ONLY §5) from a sqlite scan: session_v2.directory (forward slashes
// even on Windows, O1 — it is NOT normalized) is the clear path that ONLY
// goes to that table. res.Sessions and res.Agents are index-aligned (the
// parser emits them in the same iteration). Sessions without a directory →
// no new row (the upsert keeps the previous one; "(unknown)" is for presentation).
func locationsFromSQLite(harness string, res *parse.SQLiteScanResult, host string, nowMS int64) []store.AgentLocationRow {
	out := make([]store.AgentLocationRow, 0, len(res.Sessions))
	for i := range res.Sessions {
		sess, ag := res.Sessions[i], res.Agents[i]
		if strings.TrimSpace(sess.Directory) == "" {
			continue // no data: nothing new to persist (R5: never rebuild)
		}
		out = append(out, store.AgentLocationRow{
			AgentID:          ag.AgentID,
			WorkingDirectory: sess.Directory, // forward-slashes (O1), as-is
			Host:             host,
			DisplayName:      agentloc.Display(sess.Directory, ag.AgentID),
			UpdatedAt:        nowMS,
		})
	}
	return out
}

// locationsFromJSONL builds the agent_locations rows (v1.6,
// LOCAL-ONLY §5) from a JSONL scan: the cwd of the lines (H3, input of the
// hash) is the clear path that ONLY goes to that table. The cwd per source
// comes from the dedup state already INGESTED (the parser brings only the
// sources touched this cycle; Ingest injects the remembered cwd — the
// daemon's memory, §6.2). Source without a cwd → no new row (the upsert
// keeps the previous one; R5: NEVER rebuild the path from the slug).
func locationsFromJSONL(res *parse.JSONLScanResult, relToFuente map[string]string, dedup *aggregate.DedupStateStore, host string, nowMS int64, onlyChanged bool) []store.AgentLocationRow {
	out := make([]store.AgentLocationRow, 0, len(res.Files))
	for _, f := range res.Files {
		if onlyChanged && !f.Changed {
			continue // the source did not change: its location is already persisted
		}
		fuente := relToFuente[f.Fuente]
		if fuente == "" {
			fuente = f.Fuente // no associated cursor (first cold pass)
		}
		cwd := ""
		if st, c := dedup.State(fuente); st != nil {
			cwd = c
		}
		if strings.TrimSpace(cwd) == "" {
			continue // no data: nothing new to persist (R5)
		}
		out = append(out, store.AgentLocationRow{
			AgentID:          f.AgentID,
			WorkingDirectory: cwd, // exactly as the line gave it (H3)
			Host:             host,
			DisplayName:      agentloc.Display(cwd, f.AgentID),
			UpdatedAt:        nowMS,
		})
	}
	return out
}

// locationsFromBrain builds the agent_locations rows for a jsonl_brain scan
// (v1.7/v1.8, LOCAL-ONLY): the workspace decoded from the summaries protobuf,
// the real session title and — for a verified subagent — its display name
// (both pattern-redacted before persisting: content/descriptor-derived text
// may carry secrets). A session with none of them stays out (the upsert keeps
// the previous row; never invented).
func locationsFromBrain(res *parse.JSONLBrainScanResult, host string, nowMS int64) []store.AgentLocationRow {
	out := make([]store.AgentLocationRow, 0, len(res.Files))
	for _, f := range res.Files {
		ws := strings.TrimSpace(f.Workspace)
		title := strings.TrimSpace(f.Title)
		sub := strings.TrimSpace(f.Subagent)
		if ws == "" && title == "" && sub == "" {
			continue
		}
		if title != "" {
			title = redact.PatternRedact(title)
		}
		if sub != "" {
			sub = redact.PatternRedact(sub)
		}
		out = append(out, store.AgentLocationRow{
			AgentID:          f.AgentID,
			WorkingDirectory: ws,
			Host:             host,
			DisplayName:      agentloc.Display(ws, f.AgentID),
			Title:            title,
			Subagent:         sub,
			UpdatedAt:        nowMS,
		})
	}
	return out
}

// schemaObs produces the shape observation of the cycle (A1/§9.5): the
// counters are the cycle's deltas; last_seen/first_seen are the max/min
// of the store's upsert.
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
