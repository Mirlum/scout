// Parser dedup-state cap policy (H1, §12 step 4).
//
// Boundary: the parser (jsonl_line_schema) does NOT persist (step 3); it
// produces the cumulative JSONLSourceState and the AGGREGATOR decides how to
// persist and cap it. The daemon returns that state on the next pass through
// JSONLScanOptions.States.
//
// ── DECISION (v1.5, §9.4 budget): three caps with FIFO CONSOLIDATION ──
//
// Why not pure LRU: an evicted, forgotten entry would cause the next
// occurrence of that message.id (if there were one) to be counted again —
// and, more importantly, it would SHRINK the cumulative totals that the
// parser reconstructs with sumUsage (the sample's tokens_input/output attrs
// are SESSION CUMULATIVES, H5: a resume REOPENS the same file and may span
// days). Losing an old entry's value = series that move backward = clamped
// negative deltas = period tokens that are never counted.
//
// Consolidation avoids BOTH problems without touching the parser: the oldest
// entries are SUMMED into one synthetic entry ("__consolidated__"). sumUsage
// does not change (addition is associative), so:
//   - the session cumulative totals remain EXACT;
//   - dedup for RECENT ids remains intact (the hot end is never evicted: the
//     cap evicts from the FIFO front);
//   - memory is O(cap) per source.
//
// The three caps (config aggregate.*):
//  1. PER-SOURCE cap (default 512, consolidate): evict the oldest half from
//     the FIFO front while len(Usage) > cap.
//  2. GLOBAL cap at Store scale (dedup_state_total_cap, default 32768,
//     enforceTotalCap): the per-source cap leaves the total growing linearly
//     with the number of sources (1000 × 257 ≈ 257k entries ≈ tens of MB —
//     the §9.4 budget finding). While the total exceeds the cap, consolidate
//     the LEAST RECENTLY ACTIVE source (smaller last_seen; ties →
//     alphabetical, deterministic) down to its hot window (dedupHotFloor):
//     recently active sources retain more detail; dormant sources retain
//     only the consolidated total. Cumulative totals are NOT lost: they live
//     in __consolidated__ and, for deltas, in the last persisted sample
//     (§6.1/C5) — the dedup state does not need the complete history per
//     source, only recent entries + totals (rationale: sumUsage feeds the
//     sample's CUMULATIVE attrs and deltas derive against the last persisted
//     sample, not against the state).
//  3. MAP RECONSTRUCTION after each consolidation (rebuildUsage): eviction
//     (delete) does not return a Go map's bucket memory — the array retains
//     its historical capacity.
//
// ── STORE: SQLite BY ROWS (Task re-scoped 5, §5 v1.5) ──
// The state lives in the buffer ITSELF: dedup_sources (one metadata row per
// source) + dedup_state (ONE row per (source, message.id) with its FIFO ord)
// — no longer the parser_state.json JSON document. LOCAL-ONLY (like
// agent_locations): outside the sync contract, with no cleartext CWD (§6.2).
// The POLICY (caps, FIFO, __consolidated__, global cap) does not change: the
// store changes.
//
//   - INCREMENTAL writing by batch: the pass's diff against the previous
//     state — upserts of new/changed ids + deletes of evicted ids. The full
//     tree is NEVER materialized (inherits the guarantee of the streaming
//     Save it replaces: a batch is ≤ cap entries per source and runs in ONE
//     transaction per Ingest — one cycle target).
//   - ON-DEMAND loading: startup loads NOTHING (the JSON document loaded
//     the full tree); State(source) runs the SELECT only when the cycle
//     touches that source — O(active state), not O(history). Memory no longer
//     depends on marshaling/unmarshaling the complete document, and the
//     global cap bounds it as before (dormant sources are consolidated to
//     their hot window; dormant detail lives ONLY in the rows).
//   - Retention (§6.1): sources not touched for agent_idle_days are pruned
//     during Compact (store.PruneDedupStale) — their cumulative value already
//     lives in samples.
//
// ── Documented trade-offs (accepted) ──
//  1. attrs["turns"] = len(st.Usage) from the parser: after consolidating N
//     entries into 1, `turns` undercounts by N−1 turns; with the GLOBAL cap,
//     the undercount is larger for dormant sources (down to turns=1). It is
//     a presentation-derived counter, not a billing metric — accepted in
//     exchange for not touching the parser (the step 3 boundary).
//  2. If an ALREADY consolidated id reappears (only possible if the same
//     message.id arrives in a pass after consolidation), its new value would
//     be summed again → double-counting THAT entry. It is impossible in the
//     normal flow: append-only + offset cursor (each line is read once); a
//     complete re-parse of a rewritten file uses resetState (fresh state,
//     without inherited consolidation); and a turn split across two passes
//     lives at the FIFO TAIL (ids touched in the latest pass move to the end
//     of the order, Ingest). The residual window requires cap+256 new entries
//     in ONE pass — outside every realistic profile. The GLOBAL cap applies
//     the same trade-off to dormant sources: their open turn (if any) is the
//     tail id, which the hot window preserves.
//  3. FIFO order is maintained in the AGGREGATOR (insertion order of new
//     ids + ids TOUCHED at the end between passes), not in the parser: that
//     is the price of the boundary.
//
// ── Durability ──
// CURSORS live in the buffer IN THE SAME transaction as samples
// (store.PersistCycle — evidence in a test in Task re-scoped 5, point 1). The
// dedup state is written IN BATCHES within the cycle (one Ingest = one target
// = one transaction, AFTER the samples/cursor commit): the window between the
// samples commit and the dedup batch is SAFE through idempotence — rereading
// the cursor offset with an older state reproduces the same cumulative values
// ("last value wins" H1), and the delta against the last persisted sample is
// 0; double-counting is impossible because the CURSOR governs rereading, never
// the state. Previously the window was the WHOLE cycle (one Save at the end);
// the per-target batch narrows it to ONE target. A failed batch transaction
// leaves the prior queued (flush preserves it): the diff is redone against
// the state that IS in SQL (the transaction is atomic — nothing was left
// half-written), never against advanced memory.
package aggregate

import (
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/store"
)

// ConsolidatedKey is the synthetic entry where evicted entries are summed
// (the session's total remains EXACT; see above).
const ConsolidatedKey = "__consolidated__"

// DedupStateStore manages the dedup state persisted per source
// (JSONLSourceState, H1), with per-source and GLOBAL caps and FIFO
// consolidation. The store is the SQLite BY-ROW buffer (§5 v1.5); the policy
// does not change.
type DedupStateStore struct {
	// s is the buffer (the cycle's only writer). The state is internal to
	// step 4: status/doctor/export never read it.
	s      *store.Store
	legacy string // legacy <datadir>/parser_state.json (migrated in Load)
	cap    int
	// totalCap is the GLOBAL cap for usage entries across all sources;
	// 0 = no cap, only single-source unit tests.
	totalCap int
	// entries is the total number of usage entries in CACHED sources (the
	// invariant maintained by Ingest/consolidate*/Forget/load — avoids an
	// O(source) recount per source; SQL provides the REAL total for the
	// global cap after the flush; see enforceTotalCap).
	entries int
	// states maps safe source (the same key as cursors.fuente) → state.
	// Store CACHE: only touched/loaded sources; a dormant source lives ONLY
	// in the SQLite rows (loaded on demand).
	states map[string]*parse.JSONLSourceState
	// loaded tracks sources whose cache is already synchronized with the
	// store (loaded from SQL or ingested by Ingest) — the diff requires a
	// faithful prior.
	loaded map[string]bool
	// order maps source → ids in INSERTION order (the cap's FIFO); ids
	// TOUCHED in the latest pass go to the end (hot window).
	order map[string][]string
	// nextOrd maps source → next ord (per-source FIFO sequence, §5).
	nextOrd map[string]int64
	// updatedAt maps source → epoch ms of the latest Ingest touch
	// (consolidation does NOT refresh the touch: it does not alter the global
	// cap's activity order).
	updatedAt map[string]int64
	// cwds holds cleartext CWDs ONLY in memory (never persisted, §6.2).
	cwds map[string]string
	// pendingPrior maps source → the state before the pending diff (the SQL
	// reference point after the last successful flush; it is PRESERVED if the
	// flush fails — the diff is redone against the REAL SQL state).
	pendingPrior map[string]*parse.JSONLSourceState
	// directLots holds pending batches WITHOUT a diff (load-time
	// consolidations).
	directLots []store.DedupLot
	// lastErr is the first write/load error (best-effort fail-open; the state
	// is reconstructed from the cursor); Save returns it to the cycle.
	lastErr error
}

// NewDedupStateStore constructs the state store over the SQLite buffer.
// legacyPath is the legacy <datadir>/parser_state.json (migrated in Load;
// empty = no legacy file). cap ≤ 0 → no per-source cap and totalCap ≤ 0 →
// no global cap (used by single-source unit tests; the daemon always passes
// the config defaults: 512 and 32768).
func NewDedupStateStore(s *store.Store, legacyPath string, cap, totalCap int) *DedupStateStore {
	return &DedupStateStore{
		s:            s,
		legacy:       legacyPath,
		cap:          cap,
		totalCap:     totalCap,
		states:       map[string]*parse.JSONLSourceState{},
		loaded:       map[string]bool{},
		order:        map[string][]string{},
		nextOrd:      map[string]int64{},
		updatedAt:    map[string]int64{},
		cwds:         map[string]string{},
		pendingPrior: map[string]*parse.JSONLSourceState{},
	}
}

// Load migrates the legacy parser_state.json state to the buffer's rows
// (Task re-scoped 5): startup NO LONGER loads the tree into memory — loading
// is on demand (State). DOCUMENTED CHOICE: the file is RETIRED in the same
// successful migration (deleted), with no read fallback — the legacy format is
// complete and the migration is atomic (one buffer transaction), so a fallback
// would only preserve an orphan file that could be imported TWICE. It is kept
// only if the migration fails (corrupt/SQL): it will return an error on every
// startup until resolved (the state is reconstructed from the cursors, as
// before).
//
// discarded=true: the legacy file was v1 (parser-relative keys, a step 4
// defect — not recoverable: rel → safe source requires the hash key) → there
// is nothing to import; the file is still retired and the caller logs a
// WARN.
func (d *DedupStateStore) Load() (discarded bool, err error) {
	if d.s == nil || d.legacy == "" {
		return false, nil
	}
	b, err := os.ReadFile(d.legacy)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil // no legacy file (or already migrated and retired)
		}
		return false, fmt.Errorf("aggregate: reading dedup state %s: %w", d.legacy, err)
	}
	var raw struct {
		Version int `json:"version"`
		Sources map[string]struct {
			State persistedJSONLState `json:"state"`
			Order []string            `json:"order"`
		} `json:"sources"`
	}
	if err := unmarshalStrict(b, &raw); err != nil {
		// The file is PRESERVED: the failure is reported on every startup;
		// the state is reconstructed from the cursors (H1's "last value wins"
		// makes reparsing safe).
		return false, fmt.Errorf("aggregate: corrupt dedup state %s (it is reconstructed from the cursors): %w", d.legacy, err)
	}
	switch raw.Version {
	case 2:
	case 1:
		// Unusable legacy state (relative keys): retire the file and warn.
		if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
			return true, fmt.Errorf("aggregate: retiring v1 dedup state %s: %w", d.legacy, rmErr)
		}
		return true, nil
	default:
		if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
			return false, fmt.Errorf("aggregate: retiring dedup state %s with unknown version %d: %w", d.legacy, raw.Version, rmErr)
		}
		return false, fmt.Errorf("aggregate: dedup state %s has unknown version %d (it is reconstructed from the cursors)", d.legacy, raw.Version)
	}
	// The legacy file may be orphaned if an earlier migration already
	// imported its data (the delete failed): dedup_sources is populated →
	// retire it WITHOUT reimporting (since v1.5 the buffer is the only truth).
	if n, closeErr := d.s.CountDedupSources(context.Background()); closeErr == nil && n > 0 {
		if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
			return false, fmt.Errorf("aggregate: retiring already migrated dedup state %s: %w", d.legacy, rmErr)
		}
		return false, nil
	}
	// ATOMIC migration: ALL sources in the JSON go into ONE buffer transaction
	// (without losing state entries halfway — the task's requirement).
	now := time.Now().UnixMilli()
	lots := make([]store.DedupLot, 0, len(raw.Sources))
	for source, src := range raw.Sources {
		st := src.State.toState()
		upserts, nextOrd := importRows(st, src.Order)
		lots = append(lots, store.DedupLot{
			Meta: store.DedupSourceRow{
				Source: source, FirstSeenMS: st.FirstSeenMS, LastSeenMS: st.LastSeenMS,
				LastTimestamp: st.LastTimestamp, Model: st.Model, Version: st.Version,
				SessionID: st.SessionID, SpawnedAgents: spawnedFrom(st),
				ToolCalls: int64(st.ToolCalls), NextOrd: nextOrd, UpdatedAt: now,
			},
			Upserts: upserts,
		})
	}
	if err := d.s.ImportDedupSources(lots); err != nil {
		// The file is preserved: the next run retries (the import is an
		// atomic transaction — nothing was left half-written).
		return false, fmt.Errorf("aggregate: migrating dedup state %s to the buffer: %w", d.legacy, err)
	}
	if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
		// The migration ALREADY imported (atomic transaction): the residual
		// file is retired on the next startup (Load detects populated
		// dedup_sources).
		return false, fmt.Errorf("aggregate: retiring migrated dedup state %s: %w", d.legacy, rmErr)
	}
	return false, nil
}

// State returns a source's persisted state (for the parser's options) and the
// remembered CWD. It loads ON DEMAND from the buffer's rows (O(active state)):
// the first time the cycle touches the source; then it serves from the cache.
// SQL error → fail-open (nil state: the parser reconstructs it from the
// cursor — H1's "last value wins", the same behavior as a corrupt JSON file);
// the error remains in lastErr.
func (d *DedupStateStore) State(source string) (*parse.JSONLSourceState, string) {
	if st, ok := d.states[source]; ok {
		return st, d.cwds[source]
	}
	if !d.loaded[source] {
		d.load(source)
	}
	return d.states[source], d.cwds[source]
}

// load brings ONE source from the store into the cache (metadata + rows
// ordered by ord = the reconstructed FIFO). The CWD NEVER travels (§6.2):
// after a restart, the next line with a cwd restores it (the parser merges it,
// "last value wins").
func (d *DedupStateStore) load(source string) {
	d.loaded[source] = true
	meta, rows, ok, err := d.s.LoadDedupSource(source)
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: loading dedup state for the source: %w", err)
		}
		return // fail-open: no state → reconstruction from the cursor
	}
	if !ok {
		return // first pass: nothing persisted
	}
	st := &parse.JSONLSourceState{
		Fuente: source, Usage: map[string]parse.JSONLUsage{},
		FirstSeenMS: meta.FirstSeenMS, LastSeenMS: meta.LastSeenMS,
		LastTimestamp: meta.LastTimestamp, Model: meta.Model,
		Version: meta.Version, SessionID: meta.SessionID,
		SpawnedAgents: map[string]struct{}{}, ToolCalls: int(meta.ToolCalls),
	}
	for _, a := range meta.SpawnedAgents {
		st.SpawnedAgents[a] = struct{}{}
	}
	order := make([]string, 0, len(rows))
	for _, r := range rows {
		st.Usage[r.ID] = parse.JSONLUsage{
			InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
			CacheReadTokens: r.CacheRead, CacheCreationTokens: r.CacheCreation,
		}
		order = append(order, r.ID)
	}
	// The reconstructed SELECT order (ord ASC) must be in the CACHE before
	// recapping: consolidate evicts from the FIFO FRONT and rebuilds
	// d.order; assigning it afterward would leave already evicted ids in the
	// order.
	d.order[source] = order
	if d.cap > 0 && len(st.Usage) > d.cap {
		// Defense in depth (a legacy/corrupt source may exceed the cap):
		// recap BEFORE exposing it (exact totals) and queue the consolidation
		// batch (SQL does not know about it without the batch).
		//
		// The FIFO sequence starts from the PERSISTED next_ord
		// (meta.NextOrd): Load does not populate d.nextOrd, so the
		// consolidation batch receives meta.NextOrd (not an empty map) and
		// advances it in its Meta: the consolidated entry is born at the END
		// of the FIFO with ord=next_ord, not at ord=0 by reusing existing
		// ords.
		evicted := d.consolidate(source, st)
		lot := consolidationLot(source, st, evicted, meta)
		d.directLots = append(d.directLots, lot)
		meta.NextOrd = lot.Meta.NextOrd
	}
	d.states[source] = st
	d.nextOrd[source] = meta.NextOrd
	d.updatedAt[source] = meta.UpdatedAt
	d.entries += len(st.Usage)
}

// Ingest absorbs the result of a JSONL parser pass: the returned state has
// already been merged with the previous one by the parser ("last value wins",
// H1); here the insertion order of new ids is recorded, ids TOUCHED (value
// changed in this pass) go to the end of the FIFO (the hot window covers the
// open turn from the latest pass), the per-source cap with consolidation is
// applied, and the GLOBAL cap is applied at Store scale.
// cwdCache injects the CWD remembered in memory if the merged state does not
// carry it. res.States keys must be safe sources (the same keys as cursors —
// the daemon rekeys from the parser's relative key).
//
// Writing to the store happens IN BATCHES within the cycle (one Ingest = one
// target): see the package's Durability section.
func (d *DedupStateStore) Ingest(res *parse.JSONLScanResult, cwdCache func(source string) string) {
	if res == nil {
		return
	}
	for source, st := range res.States {
		if st == nil {
			continue
		}
		if st.CWD == "" && cwdCache != nil {
			if cwd := cwdCache(source); cwd != "" {
				st.CWD = cwd
			}
		}
		if st.CWD != "" {
			d.cwds[source] = st.CWD
		}
		// Diff invariant: the prior must faithfully match what was persisted.
		if !d.loaded[source] {
			d.load(source)
		}
		prior := d.states[source]
		priorOrder := map[string]struct{}{}
		for _, id := range d.order[source] {
			priorOrder[id] = struct{}{}
		}
		var newIDs []string
		for id := range st.Usage {
			if _, ok := priorOrder[id]; !ok {
				newIDs = append(newIDs, id)
			}
		}
		// Determinism: the actual arrival order is not observable from
		// outside the parser; alphabetical order for NEW ids is stable
		// between passes (any eviction order preserves the EXACT totals
		// through consolidation — FIFO is an "oldest first" heuristic).
		sort.Strings(newIDs)
		d.order[source] = append(d.order[source], newIDs...)
		if prior != nil {
			for id, u := range st.Usage {
				if pu, ok := prior.Usage[id]; ok && pu != u {
					d.removeOrder(source, id)
					d.order[source] = append(d.order[source], id)
				}
			}
		}
		d.states[source] = st
		d.entries += len(st.Usage)
		if prior != nil {
			d.entries -= len(prior.Usage)
		}
		if d.cap > 0 {
			before := len(st.Usage)
			d.consolidate(source, st) // the flush's diff computes the deletes
			// The NET change is not len(evicted): the consolidated entry is
			// added (744 evicted → 257 live = −743).
			d.entries -= before - len(st.Usage)
		}
		if _, pending := d.pendingPrior[source]; !pending {
			// The diff's reference point: the state before THIS pass. If a
			// diff was already pending (flush failed), the OLDEST is
			// PRESERVED: it is the one that matches SQL (the transaction is
			// atomic — nothing was left half-written).
			d.pendingPrior[source] = prior
		}
		// The state returned to the parser has no cwd in the store: the
		// cycle's in-memory object may retain it (it travels only through
		// redaction); the STORE omits it (metaForState).
	}
	// The GLOBAL cap runs only after the flush wrote something: counting the
	// rows queries the COMPLETE table (millions of rows at §9.4 scale), and
	// repeating it every cycle without changes was the daemon's dominant cost
	// during an event storm (4.5 cycles/s × a COUNT over 2 M rows). Without
	// changes, the total did not change: the cap remains as it was after the
	// last enforcement.
	hadPending := len(d.pendingPrior) > 0 || len(d.directLots) > 0
	if err := d.flush(); err != nil {
		// Failed flush: the diff remains queued (prior preserved) and the
		// GLOBAL cap does not run during this Ingest (it runs with healthy
		// SQL — memory remains bounded by the per-source cap; the global cap
		// is reapplied on the next successful Ingest).
		return
	}
	if !hadPending {
		return
	}
	d.enforceTotalCap()
	if err := d.flush(); err != nil {
		_ = err // global-cap consolidations are queued; lastErr already says so
	}
}

// flush writes pending diffs to the store (upserts of new/changed ids with
// their FIFO sequence ord, deletes of evicted ids, and the metadata row with
// next_ord) and direct batches (load-time consolidations). ONE transaction
// per call (one cycle batch). The CWD NEVER travels (§6.2). On error, the
// diffs remain queued (the preserved prior is the one that matches SQL — see
// Ingest).
func (d *DedupStateStore) flush() error {
	if len(d.pendingPrior) == 0 && len(d.directLots) == 0 {
		return d.lastErr
	}
	now := time.Now().UnixMilli()
	lots := d.directLots
	d.directLots = nil
	for source, prior := range d.pendingPrior {
		st := d.states[source]
		if st == nil {
			continue // Forget during the cycle: the delete already ran
		}
		// Upserts: FIFO ids (new or changed — last value wins, H1). The ord
		// is assigned at the id's ACTUAL FIFO position (new/touched ids are
		// at the end of the order; unchanged ids retain their persisted ord
		// — their relative position did not change). Without a prior (first
		// pass): the ENTIRE state is upserted.
		ord := d.nextOrd[source]
		var upserts []store.DedupUsageRow
		for _, id := range d.order[source] {
			u, ok := st.Usage[id]
			if !ok {
				continue // evicted/reset: its row goes in deletes, not here
			}
			if prior != nil {
				if pu, ok := prior.Usage[id]; ok && pu == u {
					continue // unchanged: the row already exists (incremental diff)
				}
			}
			upserts = append(upserts, store.DedupUsageRow{
				Source: source, ID: id,
				InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
				CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
				Ord: ord,
			})
			ord++
		}
		// Remainder without an order (anomalous): assign a deterministic ord
		// at the end.
		var untracked []string
		for id := range st.Usage {
			if !listContains(d.order[source], id) {
				untracked = append(untracked, id)
			}
		}
		sort.Strings(untracked)
		for _, id := range untracked {
			u := st.Usage[id]
			upserts = append(upserts, store.DedupUsageRow{
				Source: source, ID: id,
				InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
				CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
				Ord: ord,
			})
			ord++
			d.order[source] = append(d.order[source], id)
		}
		d.nextOrd[source] = ord
		// Deletes: ids in the prior that are now absent (cap evictions/state
		// reset — H1). Deleting a nonexistent row is inert.
		var deletes []string
		if prior != nil {
			for id := range prior.Usage {
				if _, ok := st.Usage[id]; !ok {
					deletes = append(deletes, id)
				}
			}
			sort.Strings(deletes)
		}
		lots = append(lots, store.DedupLot{
			Meta:    metaForState(source, st, d.nextOrd[source], now),
			Upserts: upserts,
			Deletes: deletes,
		})
		d.updatedAt[source] = now
	}
	if err := d.s.WriteDedupSources(lots); err != nil {
		// Diffs remain queued: the preserved prior still matches SQL.
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: writing the row-based dedup state: %w", err)
		}
		return err
	}
	for source := range d.pendingPrior {
		delete(d.pendingPrior, source)
	}
	return d.lastErr
}

// enforceTotalCap applies the GLOBAL cap at Store scale (see the package's
// DECISION): while the store's total row count exceeds totalCap, consolidate
// the least recently active sources down to their hot window. If all sources
// are at the floor and the total still exceeds it, the floor is halved by
// sweep; at the limit the total is bounded by the number of sources (one
// consolidated entry per source). Without a cap (totalCap ≤ 0): no-op. The
// total comes from SQL (the truth after the flush); CACHED sources are
// consolidated in memory + a batch (flush), while SQL-ONLY sources are
// consolidated by SQL (their own transaction — consolidation is idempotent:
// a crash leaves it over the cap and the next Ingest reapplies it).
func (d *DedupStateStore) enforceTotalCap() {
	if d.totalCap <= 0 {
		return
	}
	ctx := context.Background()
	total, err := d.s.CountDedupRows(ctx)
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: counting the global dedup cap: %w", err)
		}
		return
	}
	if total <= int64(d.totalCap) {
		return
	}
	stats, err := d.s.DedupSourcesByActivity(ctx)
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: obtaining sources for the global dedup cap: %w", err)
		}
		return
	}
	for floor := dedupHotFloor; ; floor /= 2 {
		if total <= int64(d.totalCap) {
			return
		}
		minimum := max(floor, 2)
		progressed := false
		for _, stat := range stats {
			if total <= int64(d.totalCap) {
				return
			}
			if int(stat.Rows) <= minimum {
				continue
			}
			if st, ok := d.states[stat.Source]; ok {
				// CACHED: consolidate in memory and write the batch (the
				// flush carries it in the SAME transaction as the other
				// consolidations in this sweep). The cache remains (the
				// activity order needs it on the next cycle).
				before := len(st.Usage)
				evicted := d.consolidateTo(stat.Source, st, minimum)
				if len(evicted) > 0 {
					net := before - len(st.Usage)
					d.entries -= net
					total -= int64(net)
					d.directLots = append(d.directLots, consolidationLot(
						stat.Source, st, evicted, consolidationMeta(d, stat.Source, st)))
					progressed = true
				}
				continue
			}
			// SQL ONLY (an unloaded dormant source): consolidate through SQL
			// — dormant detail never enters memory.
			ev, closeErr := d.s.ConsolidateDedupSource(ctx, stat.Source, minimum)
			if closeErr != nil {
				if d.lastErr == nil {
					d.lastErr = fmt.Errorf("aggregate: consolidating a dormant source for the global cap: %w", closeErr)
				}
				return
			}
			if ev > 0 {
				total -= int64(ev)
				progressed = true
			}
		}
		if !progressed || floor <= 2 {
			return
		}
	}
}

// Forget deletes a source's state (cursor reset / source removed): its
// cumulative value already lives in the persisted samples. It also discards
// the consolidation batches that `load` queued for the source: if the
// file-id changes in the SAME cycle, the next flush would write the OLD
// file's __consolidated__ + its metadata in the same transaction as the fresh
// diff; because prior == nil there would be no deletes and the old cumulative
// value would survive in the new file. Filtering here (before the DELETE) is
// the simplest approach: it adds no extra transaction and leaves the store
// as if the source had never been queued.
func (d *DedupStateStore) Forget(source string) {
	if st, ok := d.states[source]; ok {
		d.entries -= len(st.Usage)
	}
	delete(d.states, source)
	delete(d.loaded, source)
	delete(d.order, source)
	delete(d.nextOrd, source)
	delete(d.updatedAt, source)
	delete(d.pendingPrior, source)
	delete(d.cwds, source)
	if len(d.directLots) > 0 {
		remaining := d.directLots[:0]
		for _, lot := range d.directLots {
			if lot.Meta.Source != source {
				remaining = append(remaining, lot)
			}
		}
		d.directLots = remaining
	}
	if d.s != nil {
		if err := d.s.DeleteDedupSource(source); err != nil && d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: forgetting the source in the dedup store: %w", err)
		}
	}
}

// Len reports how many sources the store has (diagnostics/doctor): the SQL
// sources — the complete truth, not only the cache.
func (d *DedupStateStore) Len() int {
	n, err := d.s.CountDedupSources(context.Background())
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: counting dedup sources: %w", err)
		}
		return len(d.states)
	}
	return n
}

// Save persists pending state (the diffs are written in batches during each
// Ingest; here only the residual remains — e.g. a load-time consolidation
// after a failed flush) and returns the first error accumulated during the
// cycle. The name is retained for pipeline compatibility (the streaming Save
// for the JSON it replaces no longer materializes anything: there is no tree
// to serialize).
func (d *DedupStateStore) Save() error {
	if err := d.flush(); err != nil {
		return err
	}
	err := d.lastErr
	d.lastErr = nil
	return err
}

// ---------------------------------------------------------------------------
// FIFO consolidation (the caps) — the EXACT v1.5 policy, except each eviction
// now returns the ids for the incremental write batch.

// consolidate applies the PER-SOURCE cap: while len(Usage) > cap, evict the
// oldest half (the FIFO front) by summing it into ConsolidatedKey. If the
// order does not cover every entry (anomalous case: merged state with ids
// outside the order), the remainder is evicted in lexicographic order — the
// cap is ALWAYS satisfied and the totals remain exact (consolidation is
// associative). It returns the evicted ids (for the write batch); after
// eviction, the map and order are RECONSTRUCTED (rebuildUsage: delete does not
// return the buckets).
func (d *DedupStateStore) consolidate(source string, st *parse.JSONLSourceState) []string {
	before := len(st.Usage)
	var evicted []string
	for len(st.Usage) > d.cap {
		evictCount := len(st.Usage) - d.cap/2
		if evictCount > len(d.order[source]) {
			evictCount = len(d.order[source])
		}
		if evictCount <= 0 && len(d.order[source]) > 0 {
			break
		}
		var sum parse.JSONLUsage
		if len(d.order[source]) > 0 {
			ids := d.order[source][:evictCount]
			for _, id := range ids {
				sum = sum.Add(st.Usage[id])
				delete(st.Usage, id)
				evicted = append(evicted, id)
			}
			d.order[source] = d.order[source][evictCount:]
		} else {
			// Remainder without an order (anomalous): deterministic eviction
			// by key.
			keys := make([]string, 0, len(st.Usage))
			for id := range st.Usage {
				if id != ConsolidatedKey {
					keys = append(keys, id)
				}
			}
			sort.Strings(keys)
			for _, id := range keys {
				if len(st.Usage) <= d.cap {
					break
				}
				sum = sum.Add(st.Usage[id])
				delete(st.Usage, id)
				evicted = append(evicted, id)
				d.removeOrder(source, id)
			}
		}
		st.Usage[ConsolidatedKey] = st.Usage[ConsolidatedKey].Add(sum)
	}
	if evictedCount := before - len(st.Usage); evictedCount > 0 {
		rebuildUsage(st)
		d.order[source] = rebuildOrder(d.order[source])
		return evicted
	}
	return nil
}

// consolidateTo consolidates ONE source down to an EXACT target number of
// entries (one eviction from the FIFO front; remainders without an order are
// evicted by key). The GLOBAL cap uses it — the per-source cap retains
// consolidate and its tested behavior. It returns the evicted ids (an empty
// slice when already below the target).
func (d *DedupStateStore) consolidateTo(source string, st *parse.JSONLSourceState, target int) []string {
	before := len(st.Usage)
	if before <= target {
		return nil
	}
	var evicted []string
	var sum parse.JSONLUsage
	if len(d.order[source]) > 0 {
		evictCount := before - target
		if evictCount > len(d.order[source]) {
			evictCount = len(d.order[source])
		}
		ids := d.order[source][:evictCount]
		for _, id := range ids {
			sum = sum.Add(st.Usage[id])
			delete(st.Usage, id)
			evicted = append(evicted, id)
		}
		d.order[source] = d.order[source][evictCount:]
	}
	// Remainder without an order (anomalous): deterministic eviction by key
	// down to the target (the cap is ALWAYS satisfied; consolidation is
	// associative).
	keys := make([]string, 0, len(st.Usage))
	for id := range st.Usage {
		if id != ConsolidatedKey {
			keys = append(keys, id)
		}
	}
	sort.Strings(keys)
	for _, id := range keys {
		if len(st.Usage) <= target {
			break
		}
		sum = sum.Add(st.Usage[id])
		delete(st.Usage, id)
		evicted = append(evicted, id)
		d.removeOrder(source, id)
	}
	st.Usage[ConsolidatedKey] = st.Usage[ConsolidatedKey].Add(sum)
	rebuildUsage(st)
	d.order[source] = rebuildOrder(d.order[source])
	return evicted
}

// dedupHotFloor is the minimum hot window that the GLOBAL cap preserves per
// source (the MOST RECENT FIFO ids). Rationale: lines arrive in file order
// and the pass stops at the end of the last complete line — the ONLY id that
// can reappear in the next pass (a turn split across passes, H1) lives at
// the tail of the order. 64 comfortably covers very long turns and repeatedly
// touched ids; under cap pressure the floor is halved by sweep
// (enforceTotalCap) down to the operational minimum (2: __consolidated__ +
// one hot entry).
const dedupHotFloor = 64

// rebuildUsage RECONSTRUCTS the usage map at the actual content size:
// eviction (delete) does not return the bucket memory — the bucket array
// retains the map's historical capacity (cap 3 of the package's DECISION:
// the dominant resident-memory factor at §9.4 scale).
func rebuildUsage(st *parse.JSONLSourceState) {
	usage := make(map[string]parse.JSONLUsage, len(st.Usage))
	for k, v := range st.Usage {
		usage[k] = v
	}
	st.Usage = usage
}

// rebuildOrder trims the order's backing array after a front eviction (the
// same reasoning as rebuildUsage; later appends reallocate by themselves when
// the trimmed array is exhausted).
func rebuildOrder(order []string) []string {
	if len(order) == cap(order) || cap(order)-len(order) < len(order)/4 {
		return order
	}
	out := make([]string, len(order))
	copy(out, order)
	return out
}

// removeOrder removes an id from the order (fallback for an entry without an
// order).
func (d *DedupStateStore) removeOrder(source, id string) {
	list := d.order[source]
	for i, k := range list {
		if k == id {
			d.order[source] = append(list[:i:i], list[i+1:]...)
			return
		}
	}
}

// ---------------------------------------------------------------------------
// State ↔ store-row conversion (§5 v1.5). The CWD NEVER travels (§6.2).

// metaForState constructs the metadata row for a TOUCHED source (fresh
// updated_at — a real cycle touch).
func metaForState(source string, st *parse.JSONLSourceState, nextOrd, now int64) store.DedupSourceRow {
	return store.DedupSourceRow{
		Source: source, FirstSeenMS: st.FirstSeenMS, LastSeenMS: st.LastSeenMS,
		LastTimestamp: st.LastTimestamp, Model: st.Model, Version: st.Version,
		SessionID: st.SessionID, SpawnedAgents: spawnedFrom(st),
		ToolCalls: int64(st.ToolCalls), NextOrd: nextOrd, UpdatedAt: now,
	}
}

// consolidationMeta constructs the metadata row for a CONSOLIDATION (the
// source was NOT touched by the cycle: updated_at is PRESERVED — consolidation
// does not alter the global cap's activity order).
func consolidationMeta(d *DedupStateStore, source string, st *parse.JSONLSourceState) store.DedupSourceRow {
	return store.DedupSourceRow{
		Source: source, FirstSeenMS: st.FirstSeenMS, LastSeenMS: st.LastSeenMS,
		LastTimestamp: st.LastTimestamp, Model: st.Model, Version: st.Version,
		SessionID: st.SessionID, SpawnedAgents: spawnedFrom(st),
		ToolCalls: int64(st.ToolCalls), NextOrd: d.nextOrd[source],
		UpdatedAt: d.updatedAt[source],
	}
}

// consolidationLot constructs the batch WITHOUT a diff for a consolidation:
// deletes for the evicted ids + upsert of the consolidated entry with a FRESH
// ord (it goes to the end of the FIFO, like the in-memory path: a touched id
// goes to the tail) + metadata with next_ord advanced.
func consolidationLot(source string, st *parse.JSONLSourceState, evicted []string, meta store.DedupSourceRow) store.DedupLot {
	ord := meta.NextOrd
	meta.NextOrd = ord + 1
	var upserts []store.DedupUsageRow
	if u, ok := st.Usage[ConsolidatedKey]; ok {
		upserts = append(upserts, store.DedupUsageRow{
			Source: source, ID: ConsolidatedKey,
			InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
			Ord: ord,
		})
	}
	return store.DedupLot{Meta: meta, Upserts: upserts, Deletes: evicted}
}

// spawnedFrom lists the seeded agentIds (sorted and deterministic).
func spawnedFrom(st *parse.JSONLSourceState) []string {
	if len(st.SpawnedAgents) == 0 {
		return nil
	}
	out := make([]string, 0, len(st.SpawnedAgents))
	for a := range st.SpawnedAgents {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// importRows converts a legacy JSON state into store rows: the ord comes from
// the persisted FIFO order; remainders without an order go last
// (alphabetical and deterministic). It also returns the resulting next_ord.
func importRows(st *parse.JSONLSourceState, order []string) ([]store.DedupUsageRow, int64) {
	seen := map[string]bool{}
	var out []store.DedupUsageRow
	var ord int64
	rowFor := func(id string) store.DedupUsageRow {
		u := st.Usage[id]
		return store.DedupUsageRow{
			Source: st.Fuente, ID: id,
			InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
			Ord: ord,
		}
	}
	for _, id := range order {
		if _, ok := st.Usage[id]; !ok {
			continue // order id without a row (partially corrupt JSON): inert
		}
		out = append(out, rowFor(id))
		seen[id] = true
		ord++
	}
	var untracked []string
	for id := range st.Usage {
		if !seen[id] {
			untracked = append(untracked, id)
		}
	}
	sort.Strings(untracked)
	for _, id := range untracked {
		out = append(out, rowFor(id))
		ord++
	}
	return out, ord
}

func listContains(list []string, id string) bool {
	for _, k := range list {
		if k == id {
			return true
		}
	}
	return false
}

// The average byte cap does not apply: the cap counts ENTRIES (turns), not
// bytes — see config aggregate.dedup_state_cap (per source) and
// aggregate.dedup_state_total_cap (global at Store scale).
