// Package daemon implementa el ciclo residente (§1.4, §7, §12 paso 4):
//
//   - lock a nivel de SO sobre <datadir>/daemon.lock con PID + fecha dentro
//     (flock/LockFileEx, C2 — JAMÁS bloqueo del SQLite; el kernel libera al
//     morir; fila de respaldo meta.daemon_pid consultable sin lock);
//   - watcher por DIRECTORIOS con hot set y reconciliación lenta (D9/§2.5);
//   - corroboración de procesos con gopsutil cada 15 s (D3/A2);
//   - parsers por fuente con cursor (frontera del paso 3, sin tocar) →
//     aggregate (deltas §6.1, presupuesto §1.5, cap H1) → store (escritor
//     único WAL, samples/cursors/sync_outbox/samples_rollup C5);
//   - señales: shutdown limpio (SIGINT/SIGTERM; en Windows CTRL+C por el
//     handler de consola); modo one-shot `watch --once` (§7).
//
// stale y daemon_not_running NO se emiten aquí (C1): son evaluación EN
// LECTURA del paso 5 (status/doctor); el daemon deja meta.daemon_pid y
// last_reconcile para que la lectura pueda distinguirlos.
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

// Daemon es el ciclo residente.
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

	// cursorMu serializa la caché de cursors (§9.4). El daemon es el ÚNICO
	// escritor de la tabla (C2: un daemon por usuario; la CLI abre el
	// buffer en solo lectura), así que la caché se carga UNA vez al
	// arrancar y se actualiza con las filas que el propio daemon escribe.
	//
	// El event path necesita el cursor de las fuentes reportadas en CADA
	// ciclo: leerlos de SQL era el mayor coste de CPU de la tormenta de
	// eventos (la sentencia se compilaba de nuevo en cada llamada).
	cursorMu sync.Mutex
	cursors  map[string]store.CursorRow

	// pending: the scans waiting for the debounce window, coalesced per
	// target (P4). The watcher handler fills them from ITS goroutine; the
	// debounce timer scans them all in a single pass.
	pendMu       sync.Mutex
	pend         map[string]*scanJob
	debounceTime *time.Timer

	// host es el host_id de meta (§5, sync futuro; v1.6: agent_locations.host).
	host string

	// stopMu serializa el cleanup con los escaneos del pipeline en vuelo
	// (el flush del debounce del consumeEvents, P4): un flush que llega
	// tarde no puede tocar un store/log ya cerrado y nil-eado por cleanup.
	stopMu sync.Mutex
}

// setHostID escribe meta.host_id SOLO si falta (§5: "host_id en meta", sync
// futuro; estable por instalación — no se reescribe en cada arranque).
func setHostID(st *store.Store, host string) error {
	v, err := st.GetMeta("host_id")
	switch {
	case err == nil && strings.TrimSpace(v) != "":
		return nil // ya está: host_id estable (§5)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return st.SetMeta("host_id", host)
}

// Options parametriza Run (test y CLI).
type Options struct {
	Once   bool           // `watch --once`: un ciclo y sale (§7)
	Config *config.Config // nil = defaults del diseño
	Paths  *paths.PathSet // nil = resolución real del entorno
	Log    *logging.Sink  // nil = sink propio en <datadir>/scout.log
}

// Run corre el daemon (residente u one-shot). El error de doble arranque es
// ErrDaemonEnUso con mensaje claro (§1.4 coexistencia).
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

	d := &Daemon{
		cfg: cfg, ps: ps, log: sink,
		baselines: map[string]aggregate.Cumulative{},
	}
	d.budget = aggregate.Budget{
		WindowMS:       cfg.Status.ActiveWindow.DurationMs(),
		WarningTokens:  cfg.Thresholds.TokensWarn,
		CriticalTokens: cfg.Thresholds.TokensCritical,
		WarningCost:    cfg.Thresholds.CostWarnUSD,
		CriticalCost:   cfg.Thresholds.CostCriticalUSD,
	}

	// Lock a nivel de SO (C2): falla CLARO si otro daemon lo tiene.
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		sink.Close()
		return err
	}
	d.lock = l
	log.Info("daemon: lock tomado", "lock", ps.DaemonLock)

	// Buffer SQLite (escritor único, WAL, D5/C2).
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: %w", err)
	}
	d.store = st
	// meta.daemon_pid: fila de respaldo consultable SIN lock (C2/§1.4).
	if err := st.SetMeta("daemon_pid", fmt.Sprint(os.Getpid())); err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: meta.daemon_pid: %w", err)
	}

	// Clave local de hash (§6.2, ADR-0009): se crea en el primer arranque.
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
	// hostname del OS, escrito SOLO si falta (estable p/ §11).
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

	// Pipelines por harness (manifiestos embebidos + manifests.d, ADR-0007):
	// los umbrales del contrato de estados llegan de config (§7).
	pl, errs, err := buildPipelines(ps, key, parseThresholdsOf(cfg))
	if err != nil {
		d.cleanup()
		return fmt.Errorf("daemon: %w", err)
	}
	d.pipelines = pl
	for file, e := range errs {
		// Un manifiesto inválido deshabilita SOLO ese harness (§3.1).
		log.Error("daemon: manifiesto inválido — harness deshabilitado", "archivo", file, "err", e.Error())
	}
	if len(d.pipelines) == 0 {
		log.Warn("daemon: ningún harness con datos para este OS (doctor lo reporta, paso 5)")
	}

	// Encargo 7/I5: la normalización de la entrada del hash (winpath) puede
	// cambiar la clave de cursors de una fuente conocida — la fila heredada
	// se limpia (el cursor se re-deriva en el primer ciclo sin pérdida).
	if err := limpiarCursorsHeredados(st, d.pipelines, key); err != nil {
		log.Warn("daemon: limpieza de cursors heredados falló (los rowids se re-derivan igual)", "err", err.Error())
	}

	// Estado de dedup persistido POR FILAS en el buffer (H1, §5 v1.5 —
	// Encargo re-acotado 5; ya no parser_state.json) con cap por fuente y
	// cap GLOBAL a escala Store (v1.5 §9.4). Load migra el JSON legado si
	// existe; la carga del estado es POR DEMANDA (State por fuente en el
	// ciclo — O(estado activo), no O(histórico)).
	dedup := aggregate.NewDedupStateStore(st, filepath.Join(ps.Datadir, "parser_state.json"),
		cfg.Aggregate.DedupStateCap, cfg.Aggregate.DedupStateTotalCap)
	descartado, err := dedup.Load()
	if err != nil {
		log.Warn(err.Error()) // estado corrupto → reconstrucción desde cursores
	}
	if descartado {
		// Formato v1 legado (claves rel del parser, defecto del paso 4):
		// descartado al cargar — el usuario debe saber que la primera
		// corrida tras actualizar re-deriva los acumulados (§6.2: solo la
		// decisión, jamás contenido).
		log.Warn("daemon: estado de dedup v1 descartado — los acumulados de sesión se re-derivarán en la próxima pasada")
	}
	d.dedup = dedup

	// Watcher por DIRECTORIOS (D9) con hot set + reconciliación (§2.5).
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

	// Primer ciclo inmediato (one-shot: ÚNICO ciclo).
	if err := d.ciclo(ctx, time.Now()); err != nil {
		log.Error("daemon: primer ciclo con error", "err", err.Error())
	}
	if opts.Once {
		log.Info("daemon: ciclo one-shot terminado")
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
	// Ritmo EVENTO-dirigido (§1.1 principio 2): actividad del FS → escaneo
	// inmediato de la fuente afectada; el tick de reconciliación queda como
	// red de seguridad (D2), no como mecanismo primario.
	// Encargo 6 (revisión): con recover del pánico — el defer de main NO
	// corre para un goroutine (panicDeGoroutine: política §6.2 + exit 70).
	go d.conRecover("watcher events", func() { d.eventBridge(ctx) })

	// Señales: shutdown limpio (SIGINT/SIGTERM; Windows: CTRL+C por consola).
	ctx, cancel := context.WithCancel(ctx)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go d.conRecover("señales", func() {
		select {
		case <-sigs:
			log.Info("daemon: señal recibida — shutdown limpio (§7)")
			cancel()
		case <-ctx.Done():
		}
	})

	tickers := d.startTickers(ctx)
	defer stopTickers(tickers)
	<-ctx.Done()

	log.Info("daemon: cerrando (el lock lo libera el kernel incluso sin esto, C2)")
	d.cleanup()
	return nil
}

// tickers del ciclo residente (§6.1: ritmo dirigido por eventos + tick lento).
type tickers struct {
	reconcile  *time.Ticker
	procs      *time.Ticker
	compact    *time.Ticker
	checkpoint *time.Ticker
}

func (d *Daemon) startTickers(ctx context.Context) *tickers {
	t := &tickers{}
	// Encargo 6 (revisión): cada ticker corre en su PROPIA pila — el
	// goroutine lleva recover del pánico (conRecover → panicDeGoroutine:
	// política §6.2 + exit 70); el defer de main no lo cubre.
	run := func(nombre string, interval time.Duration, fn func()) *time.Ticker {
		tk := time.NewTicker(interval)
		go d.conRecover("ticker "+nombre, func() {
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
	// conStop aplica el MISMO patrón de escanearPendientes (stopMu): un tick
	// que llega tarde al shutdown no puede tocar un store/log ya cerrado y
	// nil-eado por cleanup (regresión del panico intermitente en el ticker de
	// reconciliación; los escaneos por evento ya estaban serializados, §1.4).
	conStop := func(fn func()) {
		d.stopMu.Lock()
		defer d.stopMu.Unlock()
		if d.store == nil || d.log == nil {
			return // cleanup ya pasó: nada que hacer (el kernel libera el lock)
		}
		fn()
	}
	// Reconciliación lenta (D2/§2.5): el watcher ya la corre internamente si
	// está activada; el daemon la complementa con un ciclo COMPLETO (los
	// estados se recalculan con el "ahora": tick de degradación, §6.1).
	if d.cfg.Watcher.ReconcileEnabled {
		t.reconcile = run("reconciliación", d.cfg.Watcher.ReconcileInterval.D(), func() {
			conStop(func() {
				if err := d.ciclo(ctx, time.Now()); err != nil {
					d.log.Logger().Error("daemon: ciclo de reconciliación con error", "err", err.Error())
				}
			})
		})
	}
	// Corroboración de procesos (D3/A2: default 15 s, nivel de HARNESS).
	t.procs = run("procesos", d.cfg.Process.Interval.D(), func() {
		conStop(func() {
			hs := make([]string, 0, len(d.pipelines))
			for _, hp := range d.pipelines {
				hs = append(hs, hp.man.Harness)
			}
			res, err := watcher.ProbeProcesses(ctx, hs)
			if err != nil {
				d.log.Logger().Debug("daemon: muestreo de procesos con error (best-effort, A2)", "err", err.Error())
				return
			}
			for h, hp := range res {
				// A2/R12: corroboración por HARNESS garantizada; la asociación
				// por sesión solo si el cwd es legible (doctor lo reporta, paso 5).
				d.log.Logger().Debug("daemon: corroboración de procesos", "harness", h,
					"procs", hp.Procs, "cwds_legibles", hp.WithCWD,
					"asociacion_por_sesion", hp.SessionCWDAvailable())
			}
		})
	})
	// Compactación/retención (C5/§5): comprobación por tick; corre al vencer
	// compact_interval o al superar max_raw_rows.
	var lastCompact time.Time
	t.compact = run("compactación", time.Hour, func() {
		conStop(func() {
			d.compactSiToca(ctx, &lastCompact)
		})
	})
	// WAL checkpoint del buffer PROPIO (§5: 60 s; jamás sobre BDs de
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
	j, ok := d.jobDeEvento(ev)
	if !ok {
		return
	}
	d.pendMu.Lock()
	if d.pend == nil {
		d.pend = map[string]*scanJob{}
	}
	if prev, ok := d.pend[j.key]; ok {
		// Same target: the reported sources are ACCUMULATED (the coalesced
		// scan covers all of them), not replaced.
		prev.addFiles(j)
	} else {
		job := j
		d.pend[j.key] = &job
	}
	// The FIRST event arms the timer; the ones that arrive inside the
	// window only accumulate the target (coalescing, P4).
	if d.cfg.Watcher.Debounce.D() > 0 && d.debounceTime == nil {
		d.debounceTime = time.AfterFunc(d.cfg.Watcher.Debounce.D(), func() { d.flushPending(ctx) })
	}
	d.pendMu.Unlock()
}

// flushPending scans EVERYTHING pending (the debounce window, P4).
func (d *Daemon) flushPending(ctx context.Context) {
	d.pendMu.Lock()
	jobs := d.pend
	d.pend = map[string]*scanJob{}
	d.debounceTime = nil
	d.pendMu.Unlock()
	// El callback del AfterFunc corre en SU PROPIA pila (creada por el
	// runtime): mismo recover que el resto de goroutines de larga vida
	// (Encargo 6, revisión) — el escaneo del flush es donde ocurrió la
	// regresión del pánico intermitente que motivó stopMu.
	d.conRecover("flush del debounce (escaneo por evento)", func() {
		d.escanearPendientes(ctx, jobs)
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

// scanJob es un escaneo pendiente (coalescido por target, P4).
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

// addFiles merges the sources of another job of the same target: a job
// that needs the whole target wins over the per-file ones.
func (j *scanJob) addFiles(o scanJob) {
	if o.whole {
		j.whole = true
		j.files = nil
		return
	}
	if j.whole || o.files == nil {
		return
	}
	for f := range o.files {
		j.files[f] = struct{}{}
	}
}

// jobDeEvento traduce un evento del watcher al escaneo pendiente equivalente
// (SOLO la fuente afectada, §1.2 flujo 1): el root vigilado + rel = dir de
// slug de PRIMER nivel para jsonl, el root mismo para sqlite.
func (d *Daemon) jobDeEvento(ev watcher.Event) (scanJob, bool) {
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
			// Defensa en profundidad (R1): SOLO targets de PRIMER nivel. Un
			// rel anidado (≥2 segmentos, p. ej. <uuid>/subagents) NO es un
			// dir de slug: escanearlo como tal crearía la fuente fantasma
			// hash("subagents")/… con doble conteo de subagentes. El parser
			// explora DENTRO del dir de slug (incluye subagents/, H2).
			if strings.Contains(ev.Rel, "/") {
				return scanJob{}, false
			}
			slugDir = filepath.Join(ev.Root, filepath.FromSlash(ev.Rel))
		}
		if ev.Kind == watcher.OpRemove {
			// La fuente puede haber DESAPARECIDO (rotación): el stat lo
			// detecta y la reconciliación la olvida (D9). El stat SOLO se
			// hace para las REMOCIONES: en una escritura el dir existe (el
			// watcher acaba de ver un evento dentro) y el stat por evento
			// era una syscall de más en el camino caliente de la tormenta
			// (§9.4).
			if st, serr := os.Stat(slugDir); serr != nil || !st.IsDir() {
				return scanJob{}, false
			}
		}
		j := scanJob{hp: hp, target: slugDir, key: hp.man.Harness + "\x00" + slugDir}
		if ev.File != "" {
			j.files = map[string]struct{}{ev.File: {}}
		} else {
			// El evento es del DIRECTORIO (nuevo/eliminado) o de la
			// reconciliación: hay que escanear el target COMPLETO.
			j.whole = true
		}
		return j, true
	case parse.StrategySQLiteTableScan:
		return scanJob{hp: hp, target: ev.Root, key: hp.man.Harness + "\x00" + ev.Root}, true
	default:
		return scanJob{}, false
	}
}

// escanearPendientes ejecuta los escaneos coalescidos de un flush. Se
// serializa con el cleanup (stopMu): un flush que llega tarde al shutdown
// termina ANTES de que cleanup cierre y nil-ee el store/log.
func (d *Daemon) escanearPendientes(ctx context.Context, jobs map[string]*scanJob) {
	d.stopMu.Lock()
	defer d.stopMu.Unlock()
	if d.store == nil {
		// El shutdown ya pasó (cleanup): los pendientes quedan cubiertos por
		// la reconciliación del próximo arranque (D2) — no tocar un store
		// cerrado.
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
			_, err = d.cicloJSONLTarget(ctx, j.hp, j.target, now, true, solo)
		case parse.StrategySQLiteTableScan:
			_, err = d.cicloSQLiteTarget(ctx, j.hp, j.target, now)
		}
		if err != nil {
			d.log.Logger().Debug("daemon: escaneo por evento con error (reintento por reconciliación)",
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

// compactSiToca ejecuta la compactación cuando toca (§5: nocturna o por
// filas).
func (d *Daemon) compactSiToca(ctx context.Context, last *time.Time) {
	now := time.Now()
	if !last.IsZero() && now.Sub(*last) < d.cfg.Retention.CompactInterval.D() {
		if n, err := d.store.CountRawSamples(ctx); err == nil && n < d.cfg.Retention.MaxRawRows {
			return
		}
	}
	st, err := d.store.Compact(ctx, now, store.Retention{
		RawDays:       d.cfg.Retention.RawDays,
		RollupDays:    d.cfg.Retention.RollupDays,
		OutboxDays:    d.cfg.Retention.OutboxDays,
		AgentIdleDays: d.cfg.Retention.AgentIdleDays,
		MaxRawRows:    d.cfg.Retention.MaxRawRows,
		DiskCapMB:     d.cfg.Retention.DiskCapMB,
	})
	if err != nil {
		d.log.Logger().Error("daemon: compactación con error", "err", err.Error())
		return
	}
	*last = now
	d.log.Logger().Info("daemon: compactación", "buckets", st.RolledBuckets, "crudo_borrado", st.DeletedRaw,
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

// cleanup libera TODO en orden inverso (watcher → store → lock → log). El
// lock del kernel ya está liberado si el proceso murió (C2). stopMu espera a
// que terminen los escaneos del pipeline en vuelo (flush del debounce, P4).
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

// watcherRoots construye los roots del watcher desde los pipelines (§2.0:
// el watcher vigila DIRECTORIOS resueltos por OS; una ruta no resoluble no
// es error — el harness desaparece de status, §2.0).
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
