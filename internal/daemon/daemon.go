// Package daemon implements the resident cycle (§1.4, §7, §12 step 4):
//
//   - an OS-level lock on <datadir>/daemon.lock with the PID + date inside
//     (flock/LockFileEx, C2 — NEVER a SQLite lock; the kernel releases it on
//     death; the fallback row meta.daemon_pid is queryable without the lock);
//   - a watcher over DIRECTORIES with a hot set and slow reconciliation
//     (D9/§2.5);
//   - process corroboration with gopsutil every 15 s (D3/A2);
//   - per-source parsers with a cursor (the step 3 boundary, untouched) →
//     aggregate (deltas §6.1, budget §1.5, cap H1) → store (single WAL
//     writer, samples/cursors/sync_outbox/samples_rollup C5);
//   - signals: clean shutdown (SIGINT/SIGTERM; on Windows CTRL+C through the
//     console handler); one-shot mode `watch --once` (§7).
//
// stale and daemon_not_running are NOT emitted here (C1): they are a READ
// evaluation of step 5 (status/doctor); the daemon leaves meta.daemon_pid
// and last_reconcile so the read can tell them apart.
package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mirlum/scout/internal/aggregate"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
	"github.com/mirlum/scout/internal/watcher"
)

// Daemon is the resident cycle.
type Daemon struct {
	cfg config.Config
	ps  paths.PathSet
	log *logging.Sink

	lock      *daemonLock
	store     *store.Store
	key       *redact.Key
	watcher   *watcher.Watcher
	dedup     *aggregate.DedupStateStore
	pipelines []*harnessPipeline
	budget    aggregate.Budget
	baselines map[string]aggregate.Cumulative

	// cursorMu serializes the cursor cache (§9.4). The daemon is the ONLY
	// writer of the table (C2: one daemon per user; the CLI opens the
	// buffer read-only), so the cache is loaded ONCE at startup and updated
	// with the rows that the daemon itself writes.
	//
	// The event path needs the cursor of the reported sources in EVERY
	// cycle: reading them from SQL was the biggest CPU cost of the event
	// storm (the statement was compiled again on every call).
	cursorMu sync.Mutex
	cursors  map[string]store.CursorRow

	// pending: the scans waiting for the debounce window, coalesced per
	// target (P4). The watcher handler fills them from ITS goroutine; the
	// debounce timer scans them all in a single pass.
	//
	// The QUIET WINDOW (P4): the scan happens when the filesystem activity
	// PAUSES (debounce ms without events), not when the first event
	// arrives. pendLast is the time of the NEWEST pending event: the flush
	// waits until it is older than the window. Under an event storm this
	// reads each source ONCE per burst instead of once per report (§9.4:
	// on Windows, opening a file that was just written costs ~8 ms — the
	// antivirus scan of the fresh write).
	//
	// pendFirst is the time of the OLDEST pending event: the MAX-WAIT
	// (eventMaxWait) bounds how long a reported source waits for its scan
	// even if the activity NEVER pauses (a storm that lasts minutes). The
	// event path stays the primary mechanism; the reconciliation is only
	// the safety net (DESIGN §1.1 principle 2, §6.1).
	pendMu       sync.Mutex
	pend         map[string]*scanJob
	pendFirst    time.Time
	pendLast     time.Time
	debounceTime *time.Timer

	// maxWait bounds the delay of the event path (0 = the default). It is a
	// field so the tests can shorten it; the production value is
	// eventMaxWait.
	maxWait time.Duration

	// host is the host_id of meta (§5, future sync; v1.6: agent_locations.host).
	host string

	// binaryVersion is reported in the central heartbeat (cli.Version).
	binaryVersion string

	// cfgMu guards cfg and budget: config.patch updates both atomically while
	// the resident loops read them.
	cfgMu      sync.RWMutex
	configPath string
	// patchMu serializes config.patch executions (read-modify-write of the
	// config file + revision).
	patchMu sync.Mutex

	// stopMu serializes the cleanup with the pipeline scans in flight
	// (the debounce flush, P4): a flush that arrives late cannot touch a
	// store/log already closed and nil-ed by the cleanup.
	stopMu sync.Mutex
}

// setHostID escribe meta.host_id SOLO si falta (§5: "host_id en meta", sync
// future; stable per installation — it is not rewritten on every startup).
func setHostID(st *store.Store, host string) error {
	v, err := st.GetMeta("host_id")
	switch {
	case err == nil && strings.TrimSpace(v) != "":
		return nil // already there: stable host_id (§5)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return st.SetMeta("host_id", host)
}

// Options parametriza Run (test y CLI).
type Options struct {
	Once          bool           // `watch --once`: one cycle and out (§7)
	Config        *config.Config // nil = design defaults
	Paths         *paths.PathSet // nil = real resolution of the environment
	Log           *logging.Sink  // nil = sink propio en <datadir>/scout.log
	BinaryVersion string         // reported in the central heartbeat (default "dev")
	ConfigPath    string         // config file path for config.patch (nil = resolved from ps.ConfigDir)
}

// Run runs the daemon (resident or one-shot). The double-start error is
// ErrDaemonEnUso with a clear message (§1.4 coexistence).
func Run(ctx context.Context, opts Options) error {
	cfg := config.Defaults()
	if opts.Config != nil {
		cfg = *opts.Config
	}
	var ps paths.PathSet
	if opts.Paths != nil {
		ps = *opts.Paths
	} else {
		resolved, err := paths.Default()
		if err != nil {
			return fmt.Errorf("daemon: resolviendo datadir: %w", err)
		}
		ps = resolved
	}
	if err := ps.Ensure(); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}

	sink := opts.Log
	if sink == nil {
		l, err := logging.Open(filepath.Join(ps.Datadir, "scout.log"), logging.Options{
			Stderr: cfg.Log.Stderr, Level: cfg.Log.Level,
		})
		if err != nil {
			return fmt.Errorf("daemon: %w", err)
		}
		sink = l
	}
	log := sink.Logger()
	log.Info("daemon: arrancando", "once", opts.Once, "datadir", ps.Datadir, "pid", os.Getpid())

	binaryVersion := opts.BinaryVersion
	if binaryVersion == "" {
		binaryVersion = "dev"
	}
	configPath := opts.ConfigPath
	if configPath == "" {
		configPath, _ = config.FindFile(ps.ConfigDir)
	}
	d := &Daemon{
		cfg: cfg, ps: ps, log: sink, binaryVersion: binaryVersion, configPath: configPath,
		baselines: map[string]aggregate.Cumulative{},
	}
	d.budget = aggregate.Budget{
		WindowMS:       cfg.Status.ActiveWindow.DurationMs(),
		WarningTokens:  cfg.Thresholds.TokensWarn,
		CriticalTokens: cfg.Thresholds.TokensCritical,
		WarningCost:    cfg.Thresholds.CostWarnUSD,
		CriticalCost:   cfg.Thresholds.CostCriticalUSD,
	}

	// OS-level lock (C2): it fails CLEARLY if another daemon holds it.
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		sink.Close()
		return err
	}
	d.lock = l
	log.Info("daemon: lock tomado", "lock", ps.DaemonLock)

	// SQLite buffer (single writer, WAL, D5/C2).
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: %w", err)
	}
	d.store = st
	// meta.daemon_pid: fallback row queryable WITHOUT the lock (C2/§1.4).
	if err := st.SetMeta("daemon_pid", fmt.Sprint(os.Getpid())); err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: meta.daemon_pid: %w", err)
	}

	// Local hash key (§6.2, ADR-0009): created on the first startup.
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: %w", err)
	}
	d.key = key
	if err := st.SetMeta("hash_key_id", key.Fingerprint()); err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: meta.hash_key_id: %w", err)
	}

	// meta.host_id (§5, sync futuro; v1.6 lo usa agent_locations.host):
	// OS hostname, written ONLY if missing (stable for §11).
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "unknown-host" // agent_locations.exige host NOT NULL (§5 v1.6)
	}
	if err := setHostID(st, host); err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: meta.host_id: %w", err)
	}
	d.host, err = st.GetMeta("host_id")
	if err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: leyendo meta.host_id: %w", err)
	}

	// Pipelines per harness (embedded manifests + manifests.d, ADR-0007):
	// the thresholds of the state contract come from the config (§7).
	pl, errs, err := buildPipelines(ps, key, parseThresholdsOf(cfg))
	if err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: %w", err)
	}
	d.pipelines = pl
	for file, e := range errs {
		// An invalid manifest disables ONLY that harness (§3.1).
		log.Error("daemon: invalid manifest — harness disabled", "file", file, "err", e.Error())
	}
	if len(d.pipelines) == 0 {
		log.Warn("daemon: no harness with data for this OS (doctor reports it, step 5)")
	}

	// Task 7/I5: the normalization of the hash input (winpath) can
	// change the cursor key of a known source — the inherited row
	// is cleaned up (the cursor is re-derived in the first cycle without loss).
	if err := limpiarCursorsHeredados(st, d.pipelines, key); err != nil {
		log.Warn("daemon: legacy cursors cleanup failed (rowids are re-derived anyway)", "err", err.Error())
	}

	// Dedup state persisted BY ROWS in the buffer (H1, §5 v1.5 —
	// Task re-scoped 5; no longer parser_state.json) with a per-source cap and
	// a GLOBAL cap at Store scale (v1.5 §9.4). Load migrates the legacy JSON if
	// it exists; the state load is ON DEMAND (State per source in the
	// cycle — O(active state), not O(history)).
	dedup := aggregate.NewDedupStateStore(st, filepath.Join(ps.Datadir, "parser_state.json"),
		cfg.Aggregate.DedupStateCap, cfg.Aggregate.DedupStateTotalCap)
	descartado, err := dedup.Load()
	if err != nil {
		log.Warn(err.Error()) // corrupt state → rebuild from cursors
	}
	if descartado {
		// Legacy v1 format (the parser's rel keys, step 4 defect):
		// discarded on load — the user must know that the first
		// run after the update re-derives the accumulated values (§6.2: only the
		// decision, never content).
		log.Warn("daemon: discarded v1 dedup state — the session accumulations are re-derived on the next pass")
	}
	d.dedup = dedup

	// Watcher over DIRECTORIES (D9) with hot set + reconciliation (§2.5).
	roots := watcherRoots(d.pipelines)
	w, err := watcher.New(watcher.Config{
		HotWindow:         cfg.Watcher.HotWindow.D(),
		ReconcileInterval: cfg.Watcher.ReconcileInterval.D(),
		ReconcileEnabled:  cfg.Watcher.ReconcileEnabled,
	}, roots, log)
	if err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: %w", err)
	}
	d.watcher = w

	// Immediate first cycle (one-shot: a SINGLE cycle).
	if err := d.runCycle(ctx, time.Now()); err != nil {
		log.Error("daemon: first cycle failed", "err", err.Error())
	}
	if opts.Once {
		log.Info("daemon: one-shot cycle finished")
		d.cleanup()
		return nil
	}

	// The handler is registered BEFORE the watcher starts: the watcher calls
	// it INLINE (its own goroutine), so the daemon does not need a second
	// goroutine with a channel in between — every channel handoff wakes an
	// OS thread, and under an event storm that wake-up was the biggest CPU
	// item of the daemon (§9.4/R9).
	w.SetHandler(func(ev watcher.Event) {
		// The handler runs in the watcher goroutine: the panic policy is the
		// daemon's one (§6.2 + exit 70).
		d.conRecover("watcher event handler", func() { d.onWatcherEvent(ctx, ev) })
	})
	w.Start(ctx)
	// The EVENT-driven pace (§1.1 principle 2): filesystem activity → an
	// immediate scan of the affected source; the reconciliation tick stays as
	// the safety net (D2), not as the primary mechanism.
	// Task 6 (revision): with the panic recover — the defer of main does NOT
	// run for a goroutine (panicDeGoroutine: policy §6.2 + exit 70).
	go d.conRecover("watcher events", func() { d.eventBridge(ctx) })

	// Signals: clean shutdown (SIGINT/SIGTERM; Windows: CTRL+C from the console).
	ctx, cancel := context.WithCancel(ctx)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go d.conRecover("signals", func() {
		select {
		case <-sigs:
			log.Info("daemon: signal received — clean shutdown (§7)")
			cancel()
		case <-ctx.Done():
		}
	})

	tickers := d.startTickers(ctx)
	defer stopTickers(tickers)
	// Central sync (phase 2): only if this node is enrolled (opt-in). The
	// heartbeat and outbox loops are independent of each other and of the
	// watcher tickers; stopCentral cancels them and waits before cleanup
	// closes the store.
	stopCentral := d.startCentralSync(ctx)
	<-ctx.Done()
	if stopCentral != nil {
		stopCentral()
	}

	log.Info("daemon: cerrando (el lock lo libera el kernel incluso sin esto, C2)")
	d.cleanup()
	return nil
}

// tickers of the resident cycle (§6.1: event-driven pace + slow tick).
type tickers struct {
	reconcile  *time.Ticker
	procs      *time.Ticker
	compact    *time.Ticker
	checkpoint *time.Ticker
}

func (d *Daemon) startTickers(ctx context.Context) *tickers {
	t := &tickers{}
	// Task 6 (revision): each ticker runs on its OWN stack — the
	// goroutine carries the panic recover (conRecover → panicDeGoroutine:
	// policy §6.2 + exit 70); the defer of main does not cover it.
	run := func(name string, interval time.Duration, fn func()) *time.Ticker {
		tk := time.NewTicker(interval)
		go d.conRecover("ticker "+name, func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-tk.C:
					fn()
				}
			}
		})
		return tk
	}
	// conStop applies the SAME pattern as scanPending (stopMu): a tick
	// that arrives late to the shutdown cannot touch a store/log already closed
	// and nil-ed by the cleanup (the regression of the intermittent panic in
	// the reconciliation ticker; the event scans were already serialized, §1.4).
	conStop := func(fn func()) {
		d.stopMu.Lock()
		defer d.stopMu.Unlock()
		if d.store == nil || d.log == nil {
			return // cleanup already ran: nothing to do (the kernel releases the lock)
		}
		fn()
	}
	// Slow reconciliation (D2/§2.5): the watcher already runs it internally if
	// it is enabled; the daemon complements it with a COMPLETE cycle (the
	// states are recalculated with the "now": degradation tick, §6.1).
	initCfg := d.getConfig()
	if initCfg.Watcher.ReconcileEnabled {
		t.reconcile = run("reconciliation", initCfg.Watcher.ReconcileInterval.D(), func() {
			conStop(func() {
				if err := d.runCycle(ctx, time.Now()); err != nil {
					d.log.Logger().Error("daemon: reconciliation cycle failed", "err", err.Error())
				}
			})
		})
	}
	// Process corroboration (D3/A2: default 15 s, HARNESS level).
	t.procs = run("processes", initCfg.Process.Interval.D(), func() {
		conStop(func() {
			hs := make([]string, 0, len(d.pipelines))
			for _, hp := range d.pipelines {
				hs = append(hs, hp.man.Harness)
			}
			res, err := watcher.ProbeProcesses(ctx, hs)
			if err != nil {
				d.log.Logger().Debug("daemon: process sampling failed (best-effort, A2)", "err", err.Error())
				return
			}
			for h, hp := range res {
				// A2/R12: corroboration by HARNESS guaranteed; the association
				// per session only if the cwd is readable (doctor reports it, step 5).
				d.log.Logger().Debug("daemon: process corroboration", "harness", h,
					"procs", hp.Procs, "cwds_legibles", hp.WithCWD,
					"session_cwd_available", hp.SessionCWDAvailable())
			}
		})
	})
	// Compaction/retention (C5/§5): checked per tick; it runs when it is due
	// compact_interval o al superar max_raw_rows.
	var lastCompact time.Time
	t.compact = run("compaction", time.Hour, func() {
		conStop(func() {
			d.compactSiToca(ctx, &lastCompact)
		})
	})
	// WAL checkpoint of the OWN buffer (§5: 60 s; NEVER over the DBs of
	// harnesses, §3.1 c).
	t.checkpoint = run("checkpoint", 60*time.Second, func() {
		conStop(func() {
			if err := d.store.CheckpointWAL(ctx); err != nil {
				d.log.Logger().Debug("daemon: wal_checkpoint con error", "err", err.Error())
			}
		})
	})
	return t
}

// onWatcherEvent reacts to the watcher events (§1.1 principle 2) with a
// COALESCING per target (P4): every event marks its scan as pending and a
// timer (watcher.debounce, default 500 ms) flushes EVERYTHING pending in ONE
// pass. Without coalescing, a burst of events from the opencode -wal (one
// event per transaction) would trigger a full 78 MB scan per event and break
// the <2 % CPU budget under a storm (§9.4/R9). Distinct targets are scanned
// once each; a single failure does not abort the daemon: the reconciliation
// retries.
//
// The watcher calls this handler INLINE, from ITS goroutine: there is no
// second goroutine with a channel in between. Every channel handoff wakes an
// OS thread, and under an event storm that wake-up was the biggest CPU item
// of the daemon (§9.4/R9).
func (d *Daemon) onWatcherEvent(ctx context.Context, ev watcher.Event) {
	j, ok := d.eventJob(ev)
	if !ok {
		return
	}
	d.pendMu.Lock()
	if d.pend == nil {
		d.pend = map[string]*scanJob{}
	}
	wasEmpty := len(d.pend) == 0
	if prev, ok := d.pend[j.key]; ok {
		// Same target: the reported sources are ACCUMULATED (the coalesced
		// scan covers all of them), not replaced. The file is added DIRECTLY
		// to the pending job: the per-event map of eventJob was an
		// allocation per event (the storm's garbage, §9.4 budget).
		switch {
		case j.whole:
			prev.whole = true
			prev.files = nil
		case !prev.whole && ev.File != "":
			if prev.files == nil {
				prev.files = map[string]struct{}{}
			}
			prev.files[ev.File] = struct{}{}
		}
	} else {
		job := j
		if !j.whole && ev.File != "" {
			job.files = map[string]struct{}{ev.File: {}}
		}
		d.pend[j.key] = &job
	}
	// The QUIET WINDOW (P4): every event RE-ARMS the timer for the whole
	// debounce window. The scan happens when the filesystem activity PAUSES
	// (the window closes), not when the first event arrives.
	//
	// WHY the quiet window and not a leading one (§9.4 budget): under an
	// event storm the same source is reported over and over (the writer
	// appends to it again and again). With a leading window the daemon
	// re-opens and re-reads that source on EVERY report — and on Windows
	// opening a file that was just written costs ~8 ms (the antivirus /
	// minifilter scan of the fresh write: measured on windows/amd64,
	// ~640 us of CPU charged to the daemon). With the quiet window the
	// source is read ONCE per burst: the storm scenario (50 writes/s over
	// 1000 sources) went from 6000 opens to 1000 — six times less work,
	// with the same data (the cursor advances over all the appended bytes
	// in the single read).
	//
	// A storm that NEVER pauses is covered by the MAX-WAIT (eventMaxWait):
	// the scan happens anyway when the OLDEST pending source has waited
	// too long. Without it the event path would starve under sustained
	// activity and only the slow reconciliation would pick the data up —
	// the reconciliation is the safety net, not the primary mechanism
	// (DESIGN §1.1 principle 2).
	now := time.Now()
	if wasEmpty {
		d.pendFirst = now
	}
	d.pendLast = now
	immediate := d.armDebounceLocked(ctx)
	d.pendMu.Unlock()
	if immediate {
		// The debounce is disabled: one scan per event (the historical
		// behaviour). The flush runs OUTSIDE the lock.
		d.flushPending(ctx)
	}
}

// eventMaxWait is the MAXIMUM delay of the event path: a reported source is
// scanned at most this long after the report, even if the filesystem activity
// never pauses (a storm that lasts minutes).
//
// WHY a bound and not only the quiet window (§9.4 budget): the quiet window
// alone starves the event path under sustained activity — the sources pile
// up until the activity pauses. With the bound the daemon keeps the event
// path as the PRIMARY mechanism (DESIGN §1.1 principle 2: "events first",
// the reconciliation is only the low-frequency safety net) and the CPU stays
// inside the budget: the storm scenario (50 writes/s over 1000 sources)
// spends 1000 file opens per bound, not one per report.
//
// The value matches the default reconciliation interval (60 s): the data of
// a source is never more than one reconciliation period old.
const eventMaxWait = 60 * time.Second

// maxWaitOf returns the maximum delay of the event path (the default when
// the field is not set).
func (d *Daemon) maxWaitOf() time.Duration {
	if d.maxWait > 0 {
		return d.maxWait
	}
	return eventMaxWait
}

// armDebounceLocked (re)arms the quiet-window timer. The caller holds
// pendMu.
//
// The timer fires at the FIRST of the two deadlines:
//
//   - the QUIET WINDOW: the activity paused (debounce ms without events);
//   - the MAX-WAIT: the oldest pending source has waited too long.
//
// It returns true when the pending jobs must be scanned IMMEDIATELY (the
// debounce is disabled): the caller unlocks before flushing.
func (d *Daemon) armDebounceLocked(ctx context.Context) bool {
	debounce := d.getConfig().Watcher.Debounce.D()
	if debounce <= 0 {
		// No debounce: one scan per event (the historical behaviour).
		d.debounceTime = nil
		return true
	}
	wait := debounce
	if left := d.maxWaitOf() - time.Since(d.pendFirst); left < wait {
		wait = left
	}
	if wait <= 0 {
		// The max-wait is already exhausted: scan now.
		d.debounceTime = nil
		return true
	}
	if d.debounceTime == nil {
		d.debounceTime = time.AfterFunc(wait, func() { d.flushPending(ctx) })
		return false
	}
	// Reset re-arms the timer for the deadline measured from NOW.
	// If the callback is already running, Go schedules it again: the
	// callback is idempotent (it takes the pending jobs under the lock),
	// so a double invocation is harmless.
	d.debounceTime.Reset(wait)
	return false
}

// flushPending scans the pending jobs WHEN the filesystem activity pauses OR
// when the max-wait expires.
//
// If the newest event is younger than the debounce window AND the oldest
// pending source has not waited long enough, the activity has NOT paused
// yet: the jobs stay pending and the timer is re-armed for the first of the
// two deadlines. Nothing is lost — the sources keep accumulating and the
// next window scans them all at once.
func (d *Daemon) flushPending(ctx context.Context) {
	now := time.Now()
	debounce := d.getConfig().Watcher.Debounce.D()
	d.pendMu.Lock()
	if len(d.pend) == 0 {
		d.debounceTime = nil
		d.pendMu.Unlock()
		return
	}
	var quietLeft time.Duration
	if debounce > 0 {
		quietLeft = debounce - now.Sub(d.pendLast)
	}
	maxLeft := d.maxWaitOf() - now.Sub(d.pendFirst)
	if quietLeft > 0 && maxLeft > 0 {
		// Neither deadline has expired: wait for the first of the two
		// (the pending jobs keep accumulating).
		wait := quietLeft
		if maxLeft < wait {
			wait = maxLeft
		}
		if d.debounceTime == nil {
			d.debounceTime = time.AfterFunc(wait, func() { d.flushPending(ctx) })
		} else {
			d.debounceTime.Reset(wait)
		}
		d.pendMu.Unlock()
		return
	}
	jobs := d.pend
	d.pend = map[string]*scanJob{}
	d.pendFirst = time.Time{}
	d.debounceTime = nil
	d.pendMu.Unlock()
	// The AfterFunc callback runs on its OWN stack (created by the
	// runtime): the same recover as the rest of the long-lived goroutines
	// (Task 6, revision) — the flush scan is where the
	// intermittent panic regression that motivated stopMu happened.
	d.conRecover("debounce flush (event scan)", func() {
		d.scanPending(ctx, jobs)
	})
}

// eventBridge keeps a daemon goroutine for the event path: the watcher
// calls the handler in its own goroutine, so the panic test hook (Encargo 6)
// lives here — a panic in a daemon goroutine must be recovered by the daemon
// (redacted message + stack, exit 70).
func (d *Daemon) eventBridge(ctx context.Context) {
	// TEST hook (Encargo 6, revision — same pattern as SCOUT_FORCE_PANIC in
	// main): forces a panic INSIDE this goroutine to check the goroutine
	// recover (the defer of main does NOT cover it). It is never documented
	// as general use.
	if msg := os.Getenv("SCOUT_TEST_PANIC_GOROUTINE"); msg != "" {
		panic(msg)
	}
	<-ctx.Done()
}

// scanJob is a pending scan (coalesced per target, P4).
type scanJob struct {
	hp     *harnessPipeline
	target string // dir de slug (jsonl) o root (sqlite)
	key    string // clave de coalescido: harness + target
	// files: the sources reported by the watcher (rel to the target). nil =
	// the whole target must be scanned (a new/removed directory, or a
	// reconcile). The event path scans ONLY these sources: re-scanning the
	// whole slug dir on every event was the storm amplification (§9.4).
	files map[string]struct{}
	// whole: the whole target must be scanned (it wins over files).
	whole bool
}

// eventJob translates a watcher event into the equivalent pending scan
// (ONLY the affected source, §1.2 flow 1): the watched root + rel = the
// first-level slug dir for jsonl, the root itself for sqlite.
func (d *Daemon) eventJob(ev watcher.Event) (scanJob, bool) {
	var hp *harnessPipeline
	for _, cand := range d.pipelines {
		for _, root := range cand.roots {
			if root == ev.Root {
				hp = cand
			}
		}
	}
	if hp == nil || !hp.installed {
		return scanJob{}, false
	}
	switch hp.man.Strategy {
	case parse.StrategyJSONLLineSchema:
		slugDir := ev.Root
		if ev.Rel != "" {
			// Defense in depth (R1): ONLY first-level targets. A
			// nested rel (>=2 segments, e.g. <uuid>/subagents) is NOT a
			// slug dir: scanning it as such would create the phantom source
			// hash("subagents")/… with a double count of the subagents. The parser
			// explores INSIDE the slug dir (including subagents/, H2).
			if strings.Contains(ev.Rel, "/") {
				return scanJob{}, false
			}
			slugDir = filepath.Join(ev.Root, filepath.FromSlash(ev.Rel))
		}
		if ev.Kind == watcher.OpRemove {
			// The source may have DISAPPEARED (rotation): the stat detects it
			// and the reconciliation forgets it (D9). The stat is ONLY done for
			// the REMOVALS: on a write the dir exists (the
			// watcher has just seen an event inside it) and the per-event stat
			// was an extra syscall on the hot path of the storm
			// (§9.4).
			if st, serr := os.Stat(slugDir); serr != nil || !st.IsDir() {
				return scanJob{}, false
			}
		}
		j := scanJob{hp: hp, target: slugDir, key: hp.man.Harness + "\x00" + slugDir}
		if ev.File == "" {
			// The event is of the DIRECTORY (new/removed) or of the
			// reconciliation: the COMPLETE target must be scanned.
			j.whole = true
		}
		return j, true
	case parse.StrategySQLiteTableScan, parse.StrategyJSONLBrain, parse.StrategyJSONLRollout:
		// These read the WHOLE target each pass (the root holds the .db, the
		// brain/<uuid> session dirs, or the sessions/YYYY/MM/DD rollouts) —
		// no per-slug first-level split.
		return scanJob{hp: hp, target: ev.Root, key: hp.man.Harness + "\x00" + ev.Root}, true
	default:
		return scanJob{}, false
	}
}

// scanPending runs the coalesced scans of a flush. It
// serializes with the cleanup (stopMu): a flush that arrives late to the shutdown
// finishes BEFORE the cleanup closes and nil-s the store/log.
func (d *Daemon) scanPending(ctx context.Context, jobs map[string]*scanJob) {
	d.stopMu.Lock()
	defer d.stopMu.Unlock()
	if d.store == nil {
		// The shutdown already happened (cleanup): the pending ones are covered by
		// the reconciliation of the next startup (D2) — do not touch a closed
		// store.
		return
	}
	for _, j := range jobs {
		now := time.Now()
		var err error
		switch j.hp.man.Strategy {
		case parse.StrategyJSONLLineSchema:
			// EVENT path: only the sources the watcher reported are scanned
			// (and only the ones with new data emit a sample/cursor/
			// location). §9.4 budget — the per-source work for the
			// untouched sources of the target was the storm's dominant cost.
			var solo []string
			if !j.whole {
				solo = sortedFiles(j.files)
				if len(solo) == 0 {
					continue // nothing reported: nothing to scan
				}
			}
			_, err = d.jsonlTargetCycle(ctx, j.hp, j.target, now, true, solo)
		case parse.StrategySQLiteTableScan:
			_, err = d.sqliteTargetCycle(ctx, j.hp, j.target, now)
		case parse.StrategyJSONLBrain:
			_, err = d.brainTargetCycle(ctx, j.hp, j.target, now)
		case parse.StrategyJSONLRollout:
			_, err = d.rolloutTargetCycle(ctx, j.hp, j.target, now)
		}
		if err != nil {
			d.log.Logger().Debug("daemon: event scan failed (retry via reconciliation)",
				"harness", j.hp.man.Harness, "err", err.Error())
		}
	}
}

// sortedFiles returns the sources of a job in a deterministic order.
func sortedFiles(files map[string]struct{}) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, len(files))
	for f := range files {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// compactSiToca runs the compaction when it is due (§5: nightly or by
// filas).
func (d *Daemon) compactSiToca(ctx context.Context, last *time.Time) {
	now := time.Now()
	cfg := d.getConfig()
	if !last.IsZero() && now.Sub(*last) < cfg.Retention.CompactInterval.D() {
		if n, err := d.store.CountRawSamples(ctx); err == nil && n < cfg.Retention.MaxRawRows {
			return
		}
	}
	st, err := d.store.Compact(ctx, now, store.Retention{
		RawDays:       cfg.Retention.RawDays,
		RollupDays:    cfg.Retention.RollupDays,
		OutboxDays:    cfg.Retention.OutboxDays,
		AgentIdleDays: cfg.Retention.AgentIdleDays,
		MaxRawRows:    cfg.Retention.MaxRawRows,
		DiskCapMB:     cfg.Retention.DiskCapMB,
	})
	if err != nil {
		d.log.Logger().Error("daemon: compaction failed", "err", err.Error())
		return
	}
	*last = now
	d.log.Logger().Info("daemon: compaction", "buckets", st.RolledBuckets, "raw_deleted", st.DeletedRaw,
		"rollup_borrado", st.DeletedRollup, "agents_podados", st.PrunedAgents,
		"outbox_recortado", st.TrimmedOutbox, "agresiva", st.Aggressive)
}

func stopTickers(t *tickers) {
	if t == nil {
		return
	}
	for _, tk := range []*time.Ticker{t.reconcile, t.procs, t.compact, t.checkpoint} {
		if tk != nil {
			tk.Stop()
		}
	}
}

// cleanup releases EVERYTHING in inverse order (watcher → store → lock → log).
// The kernel lock is already released if the process died (C2). stopMu waits for
// the pipeline scans in flight to finish (the debounce flush, P4).
func (d *Daemon) cleanup() {
	d.stopMu.Lock()
	defer d.stopMu.Unlock()
	if d.watcher != nil {
		d.watcher.Close()
		d.watcher = nil
	}
	if d.store != nil {
		d.store.Close()
		d.store = nil
	}
	if d.lock != nil {
		d.lock.release()
		d.lock = nil
	}
	if d.log != nil {
		d.log.Close()
		d.log = nil
	}
}

// watcherRoots builds the watcher's roots from the pipelines (§2.0:
// the watcher watches DIRECTORIES resolved per OS; an unresolvable path is not
// an error — the harness disappears from status, §2.0).
func watcherRoots(pipelines []*harnessPipeline) []watcher.Root {
	var out []watcher.Root
	for _, hp := range pipelines {
		if !hp.installed {
			continue
		}
		for _, dir := range hp.roots {
			out = append(out, watcher.Root{Dir: dir, Harness: hp.man.Harness, Strategy: hp.man.Strategy})
		}
	}
	return out
}
