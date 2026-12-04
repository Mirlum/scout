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
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"agentwatch/internal/aggregate"
	"agentwatch/internal/config"
	"agentwatch/internal/harness/parse"
	"agentwatch/internal/logging"
	"agentwatch/internal/paths"
	"agentwatch/internal/redact"
	"agentwatch/internal/store"
	"agentwatch/internal/watcher"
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
}

// Options parametriza Run (test y CLI).
type Options struct {
	Once   bool           // `watch --once`: un ciclo y sale (§7)
	Config *config.Config // nil = defaults del diseño
	Paths  *paths.PathSet // nil = resolución real del entorno
	Log    *logging.Sink  // nil = sink propio en <datadir>/agentwatch.log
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
		l, err := logging.Open(filepath.Join(ps.Datadir, "agentwatch.log"), logging.Options{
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
		WarningTokens:  cfg.Thresholds.WarningTokensWindow,
		CriticalTokens: cfg.Thresholds.CriticalTokensWindow,
		WarningCost:    cfg.Thresholds.WarningCostWindow,
		CriticalCost:   cfg.Thresholds.CriticalCostWindow,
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

	// Estado de dedup persistido (H1; §6.2: sin CWD en claro).
	dedup := aggregate.NewDedupStateStore(filepath.Join(ps.Datadir, "parser_state.json"), cfg.Aggregate.DedupStateCap)
	if err := dedup.Load(); err != nil {
		log.Warn(err.Error()) // estado corrupto → reconstrucción desde cursores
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

	w.Start(ctx)
	// Ritmo EVENTO-dirigido (§1.1 principio 2): actividad del FS → escaneo
	// inmediato de la fuente afectada; el tick de reconciliación queda como
	// red de seguridad (D2), no como mecanismo primario.
	go d.consumeEvents(ctx)

	// Señales: shutdown limpio (SIGINT/SIGTERM; Windows: CTRL+C por consola).
	ctx, cancel := context.WithCancel(ctx)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		select {
		case <-sigs:
			log.Info("daemon: señal recibida — shutdown limpio (§7)")
			cancel()
		case <-ctx.Done():
		}
	}()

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
	run := func(interval time.Duration, fn func()) *time.Ticker {
		tk := time.NewTicker(interval)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-tk.C:
					fn()
				}
			}
		}()
		return tk
	}
	// Reconciliación lenta (D2/§2.5): el watcher ya la corre internamente si
	// está activada; el daemon la complementa con un ciclo COMPLETO (los
	// estados se recalculan con el "ahora": tick de degradación, §6.1).
	if d.cfg.Watcher.ReconcileEnabled {
		t.reconcile = run(d.cfg.Watcher.ReconcileInterval.D(), func() {
			if err := d.ciclo(ctx, time.Now()); err != nil {
				d.log.Logger().Error("daemon: ciclo de reconciliación con error", "err", err.Error())
			}
		})
	}
	// Corroboración de procesos (D3/A2: default 15 s, nivel de HARNESS).
	t.procs = run(d.cfg.Process.Interval.D(), func() {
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
	// Compactación/retención (C5/§5): comprobación por tick; corre al vencer
	// compact_interval o al superar max_raw_rows.
	var lastCompact time.Time
	t.compact = run(time.Hour, func() {
		d.compactSiToca(ctx, &lastCompact)
	})
	// WAL checkpoint del buffer PROPIO (§5: 60 s; jamás sobre BDs de
	// harnesses, §3.1 c).
	t.checkpoint = run(60*time.Second, func() {
		if err := d.store.CheckpointWAL(ctx); err != nil {
			d.log.Logger().Debug("daemon: wal_checkpoint con error", "err", err.Error())
		}
	})
	return t
}

// consumeEvents reacciona a los eventos del watcher (§1.2 flujo 1): escanea
// SOLO la fuente afectada (el root vigilado + rel = dir de slug para jsonl,
// el root mismo para sqlite). Un fallo puntual no aborta el daemon: la
// reconciliación reintenta.
func (d *Daemon) consumeEvents(ctx context.Context) {
	for ev := range d.watcher.Events() {
		if ctx.Err() != nil {
			return
		}
		var hp *harnessPipeline
		for _, cand := range d.pipelines {
			for _, root := range cand.roots {
				if root == ev.Root {
					hp = cand
				}
			}
		}
		if hp == nil || !hp.installed {
			continue
		}
		now := time.Now()
		var err error
		switch hp.man.Strategy {
		case parse.StrategyJSONLLineSchema:
			slugDir := ev.Root
			if ev.Rel != "" {
				slugDir = filepath.Join(ev.Root, filepath.FromSlash(ev.Rel))
			}
			if st, serr := os.Stat(slugDir); serr != nil || !st.IsDir() {
				continue // fuente eliminada (rotación): la reconciliación la olvida, D9
			}
			_, err = d.cicloJSONLTarget(ctx, hp, slugDir, now)
		case parse.StrategySQLiteTableScan:
			_, err = d.cicloSQLiteTarget(ctx, hp, ev.Root, now)
		default:
			continue
		}
		if err != nil {
			d.log.Logger().Debug("daemon: escaneo por evento con error (reintento por reconciliación)",
				"harness", hp.man.Harness, "err", err.Error())
		}
	}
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
// lock del kernel ya está liberado si el proceso murió (C2).
func (d *Daemon) cleanup() {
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
