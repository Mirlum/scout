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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/duvango/mirlum/internal/aggregate"
	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/harness/parse"
	"github.com/duvango/mirlum/internal/logging"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/redact"
	"github.com/duvango/mirlum/internal/store"
	"github.com/duvango/mirlum/internal/watcher"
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
	Log    *logging.Sink  // nil = sink propio en <datadir>/mirlum.log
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
		l, err := logging.Open(filepath.Join(ps.Datadir, "mirlum.log"), logging.Options{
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

	w.Start(ctx)
	// Ritmo EVENTO-dirigido (§1.1 principio 2): actividad del FS → escaneo
	// inmediato de la fuente afectada; el tick de reconciliación queda como
	// red de seguridad (D2), no como mecanismo primario.
	// Encargo 6 (revisión): con recover del pánico — el defer de main NO
	// corre para un goroutine (panicDeGoroutine: política §6.2 + exit 70).
	go d.conRecover("consumeEvents", func() { d.consumeEvents(ctx) })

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

// consumeEvents reacciona a los eventos del watcher (§1.1 principio 2) con un
// COALESCER por target (P4): cada evento marca su escaneo como pendiente y un
// temporizador (watcher.debounce, default 500 ms) flushed TODO lo pendiente
// en UNA pasada. Sin coalescer, una ráfaga de eventos del -wal de opencode
// (un evento por transacción) dispararía un escaneo completo de 78 MB por
// evento y rompería el presupuesto <2% CPU bajo tormenta (§9.4/R9). Los
// targets distintos se escanean una vez cada uno; un fallo puntual no aborta
// el daemon: la reconciliación reintenta.
func (d *Daemon) consumeEvents(ctx context.Context) {
	debounce := d.cfg.Watcher.Debounce.D()
	var (
		mu    sync.Mutex
		pend  = map[string]scanJob{}
		timer *time.Timer
	)
	flush := func() {
		mu.Lock()
		jobs := pend
		pend = map[string]scanJob{}
		timer = nil
		mu.Unlock()
		// El callback del AfterFunc corre en SU PROPIA pila (creada por el
		// runtime): mismo recover que el resto de goroutines de larga vida
		// (Encargo 6, revisión) — el escaneo del flush es donde ocurrió la
		// regresión del pánico intermitente que motivó stopMu.
		d.conRecover("flush del debounce (escaneo por evento)", func() {
			d.escanearPendientes(ctx, jobs)
		})
	}
	// Gancho de TEST (Encargo 6, revisión — mismo patrón que
	// MIRLUM_FORCE_PANIC en main): fuerza un pánico DENTRO de este
	// goroutine para verificar el recover del goroutine (el defer de main NO
	// lo cubre). Jamás se documenta como uso general.
	if msg := os.Getenv("MIRLUM_TEST_PANIC_GOROUTINE"); msg != "" {
		panic(msg)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-d.watcher.Events():
			if !ok {
				return
			}
			j, ok := d.jobDeEvento(ev)
			if !ok {
				continue
			}
			mu.Lock()
			pend[j.key] = j
			// El PRIMER evento arma el temporizador; los que llegan dentro
			// de la ventana solo acumulan el target (coalescer, P4).
			if debounce > 0 && timer == nil {
				timer = time.AfterFunc(debounce, flush)
			}
			mu.Unlock()
		}
	}
}

// scanJob es un escaneo pendiente (coalescido por target, P4).
type scanJob struct {
	hp     *harnessPipeline
	target string // dir de slug (jsonl) o root (sqlite)
	key    string // clave de coalescido: harness + target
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
		if st, serr := os.Stat(slugDir); serr != nil || !st.IsDir() {
			return scanJob{}, false // fuente eliminada (rotación): la reconciliación la olvida, D9
		}
		return scanJob{hp: hp, target: slugDir, key: hp.man.Harness + "\x00" + slugDir}, true
	case parse.StrategySQLiteTableScan:
		return scanJob{hp: hp, target: ev.Root, key: hp.man.Harness + "\x00" + ev.Root}, true
	default:
		return scanJob{}, false
	}
}

// escanearPendientes ejecuta los escaneos coalescidos de un flush. Se
// serializa con el cleanup (stopMu): un flush que llega tarde al shutdown
// termina ANTES de que cleanup cierre y nil-ee el store/log.
func (d *Daemon) escanearPendientes(ctx context.Context, jobs map[string]scanJob) {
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
			_, err = d.cicloJSONLTarget(ctx, j.hp, j.target, now)
		case parse.StrategySQLiteTableScan:
			_, err = d.cicloSQLiteTarget(ctx, j.hp, j.target, now)
		}
		if err != nil {
			d.log.Logger().Debug("daemon: escaneo por evento con error (reintento por reconciliación)",
				"harness", j.hp.man.Harness, "err", err.Error())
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
