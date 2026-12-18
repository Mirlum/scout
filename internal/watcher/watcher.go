// Package watcher implementa la vigilancia del FS por DIRECTORIOS (D9, §1.2
// D2/ADR-0010) con hot set y reconciliación lenta (§2.5, C3):
//
//   - fsnotify sobre RDCW (Windows, recursivo nativo), inotify (Linux) y
//     kqueue (macOS — FSEvents descartado: requiere cgo, incompatible con
//     CGO_ENABLED=0). Kqueue abre un descriptor por archivo dentro de cada
//     directorio vigilado: el hot set acota el número de directorios activos
//     y al arrancar se sube RLIMIT_NOFILE soft→hard (R3); si no se puede,
//     hot set más agresivo + warning — NUNCA EMFILE silencioso.
//   - Hot set (watcher.hot_window, default 15 min): solo se vigilan
//     activamente los directorios con actividad reciente. La RECONCILIACIÓN
//     LENTA (default 60 s, desactivable en config) cubre el resto y
//     promueve/demueve del hot set (R11: detección diferida hasta 60 s en
//     dirs fríos; promoción inmediata al descubrir fuentes nuevas).
//   - El watcher vigila directorios, NUNCA archivos individuales (D9): los
//     transcripts rotan y cambian de nombre; el directorio es la unidad
//     estable. El cursor de extracción sigue siendo por fuente (§5 cursors).
package watcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Ops de evento (el daemon reacciona escaneando la fuente afectada).
const (
	OpCreate    = "create"    // fuente nueva descubierta (promoción inmediata del hot set, R11)
	OpWrite     = "write"     // fuente creció/modificó
	OpRemove    = "remove"    // fuente desapareció (rotación del transcript)
	OpReconcile = "reconcile" // actividad descubierta por la reconciliación lenta
)

// Event es la señal que el watcher produce para el pipeline.
type Event struct {
	Root string // root vigilado (ruta absoluta resuelta por paths.Expand)
	Rel  string // ruta relativa al root, slash-separated, del OBJETIVO afectado ("" = root)
	Kind string // OpCreate | OpWrite | OpRemove | OpReconcile
	Ts   time.Time
	// File: the affected FILE relative to the scan TARGET (slash-separated);
	// "" = the target itself (a new/removed directory, or a reconcile).
	//
	// The watcher watches DIRECTORIES (D9) — the transcripts rotate and
	// change their name, so the directory is the stable unit — but the
	// event still knows WHICH file changed: the daemon scans that file
	// instead of the whole target dir. Re-scanning the whole dir on every
	// event was the storm amplification (§9.4 budget).
	File string
}

// Root es un directorio raíz vigilado, resuelto por OS desde el manifiesto
// (§3.1 paths; la resolución ya la hace el daemon con paths.Expand).
type Root struct {
	Dir      string // ruta absoluta
	Harness  string
	Strategy string // estrategia del manifiesto (determina los objetivos de escaneo)
}

// Config del watcher (defaults en internal/config).
type Config struct {
	HotWindow         time.Duration
	ReconcileInterval time.Duration
	ReconcileEnabled  bool
}

// NOFILEStatus registra el intento de subir RLIMIT_NOFILE (§2.5, R3): lo que
// doctor (paso 5) reportará; en Windows no aplica (N/A).
type NOFILEStatus struct {
	Raised bool
	Soft   uint64
	Hard   uint64
	Err    error
	N_A    bool // plataforma sin RLIMIT_NOFILE (Windows)
}

// eventBufferSize is the size of the fsnotify events channel.
//
// The fsnotify channel is UNBUFFERED by default on inotify/kqueue (0) and
// holds 50 slots on Windows. With an unbuffered channel every event is a
// BLOCKING handoff between the fsnotify reader goroutine and the watcher
// loop: one thread park/unpark per event. Under an event storm that wake-up
// was the biggest CPU item of the daemon (§9.4/R9). With a buffered channel
// the reader pushes without blocking and the watcher drains the events in
// batches: the wake-up goes from one per event to one per batch.
//
// The buffer bounds the memory (every event carries its path) and NO event
// is lost: fsnotify BLOCKS on send when the channel is full (it does not
// drop).
const eventBufferSize = 1024

// Watcher vigila los roots por directorios con hot set + reconciliación.
type Watcher struct {
	cfg    Config
	roots  []Root
	byDir  map[string]Root
	fsw    *fsnotify.Watcher
	events chan Event
	log    *slog.Logger
	nofile NOFILEStatus

	mu      sync.Mutex
	hot     map[string]time.Time // objetivo (dir abs) → última actividad conocida
	watched map[string]struct{}  // objetivos actualmente en fsnotify (además de los roots)
	closed  bool
	// handler: the callback that receives the events INLINE, in the
	// watcher's own goroutine. With a handler the events are NOT delivered
	// through the Events() channel: the consumer does not need a second
	// goroutine, and the channel handoff that wakes an OS thread on every
	// event disappears (the biggest CPU item of the daemon under an event
	// storm, §9.4).
	handler func(Event)
}

// New construye el watcher. En POSIX sube RLIMIT_NOFILE soft→hard al
// arrancar (§2.5/R3): si no puede (o el hard limit es bajo), reduce el hot
// window a 1/4 (hot set más agresivo: MENOS directorios en fsnotify) y lo
// deja registrado en NOFILE() para doctor — nunca un fallo silencioso.
func New(cfg Config, roots []Root, log *slog.Logger) (*Watcher, error) {
	if log == nil {
		log = slog.Default()
	}
	if len(roots) == 0 {
		// Daemon sin harnesses con datos en este OS (D3): watcher IDLE — el
		// daemon sigue vivo (doctor lo reporta, paso 5; los manifiestos con
		// rutas nuevas aparecen al rearrancar).
		log.Warn("watcher: sin roots que vigilar (ningún harness con datos en este OS)")
		fsw, err := fsnotify.NewBufferedWatcher(eventBufferSize)
		if err != nil {
			return nil, fmt.Errorf("watcher: fsnotify: %w", err)
		}
		return &Watcher{
			cfg: cfg, roots: nil, byDir: map[string]Root{},
			fsw: fsw, events: make(chan Event, 1), log: log,
			hot: map[string]time.Time{}, watched: map[string]struct{}{},
		}, nil
	}
	for _, r := range roots {
		if st, err := os.Stat(r.Dir); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("watcher: root %s no existe o no es directorio: %w", r.Dir, err)
		}
	}
	nofile := raiseNOFILE()
	if !nofile.N_A {
		switch {
		case nofile.Err != nil:
			log.Warn("RLIMIT_NOFILE no se pudo subir (R3): hot set más agresivo; doctor lo reporta",
				"err", nofile.Err.Error())
			cfg.HotWindow = max(time.Minute, cfg.HotWindow/4)
		case nofile.Hard < 1024:
			log.Warn("RLIMIT_NOFILE hard limit bajo (R3, kqueue abre descriptor por archivo): hot set más agresivo; doctor lo reporta",
				"soft", nofile.Soft, "hard", nofile.Hard)
			cfg.HotWindow = max(time.Minute, cfg.HotWindow/4)
		default:
			log.Info("RLIMIT_NOFILE", "soft", nofile.Soft, "hard", nofile.Hard, "raised", nofile.Raised)
		}
	}
	// The events channel is BUFFERED (see eventBufferSize): the fsnotify
	// reader goroutine pushes without blocking and the watcher loop drains
	// the events in batches — a thread park/unpark per event was the
	// dominant CPU cost of the daemon under an event storm (§9.4/R9).
	fsw, err := fsnotify.NewBufferedWatcher(eventBufferSize)
	if err != nil {
		return nil, fmt.Errorf("watcher: fsnotify: %w", err)
	}
	w := &Watcher{
		cfg:     cfg,
		roots:   roots,
		byDir:   map[string]Root{},
		fsw:     fsw,
		events:  make(chan Event, 1024),
		log:     log,
		nofile:  nofile,
		hot:     map[string]time.Time{},
		watched: map[string]struct{}{},
	}
	for _, r := range roots {
		w.byDir[r.Dir] = r
		// El root SIEMPRE vigilado: barato (uno por root) y es la unidad que
		// descubre fuentes nuevas (D9).
		if err := fsw.Add(r.Dir); err != nil {
			fsw.Close()
			return nil, fmt.Errorf("watcher: vigilando root %s: %w", r.Dir, err)
		}
	}
	return w, nil
}

// NOFILE devuelve el estado del intento RLIMIT_NOFILE (para doctor, paso 5).
func (w *Watcher) NOFILE() NOFILEStatus { return w.nofile }

// HotSet devuelve los objetivos vigilados activamente (excluye los roots,
// que siempre lo están): lo que doctor (§2.5, paso 5) reporta.
func (w *Watcher) HotSet() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.watched))
	for target := range w.watched {
		if isRootDir(w.roots, target) {
			continue
		}
		out = append(out, target)
	}
	sort.Strings(out)
	return out
}

// Events es el canal de eventos (buffered; en desbordamiento se descarta con
// log — la reconciliación lenta es la red de seguridad, D2).
func (w *Watcher) Events() <-chan Event { return w.events }

// SetHandler registra el callback que recibe los eventos EN LÍNEA, en el
// goroutine del watcher. Con handler, los eventos NO se entregan por el canal
// Events(): el consumidor no necesita un segundo goroutine, y el traspaso de
// canal que despierta un hilo del SO en cada evento desaparece (§9.4).
//
// El handler se llama SIN el lock del watcher: el consumidor puede llamar
// back al watcher (hot set) sin riesgo de deadlock.
func (w *Watcher) SetHandler(h func(Event)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handler = h
}

// Targets devuelve los objetivos de escaneo de un root (D9/§3.3):
//   - sqlite_table_scan: el root mismo (contiene el .db);
//   - jsonl_line_schema: los SUBDIRECTORIOS del root (dirs de slug;
//     claude-code: ~/.claude/projects/<proyecto>/). El parser explora dentro
//     (incluye subagents/, H2); el watcher vigila el dir del slug.
func Targets(r Root) []string {
	switch r.Strategy {
	case "jsonl_line_schema":
		entries, err := os.ReadDir(r.Dir)
		if err != nil {
			return nil
		}
		var out []string
		for _, e := range entries {
			if e.IsDir() {
				out = append(out, filepath.Join(r.Dir, e.Name()))
			}
		}
		sort.Strings(out)
		return out
	default:
		// sqlite_table_scan (y cualquier estrategia con fuente única en el
		// root): el root es el objetivo.
		return []string{r.Dir}
	}
}

// relOf calcula la ruta relativa (slash) de dir respecto a su root.
func (w *Watcher) relOf(dir string) (Root, string, bool) {
	for _, r := range w.roots {
		if dir == r.Dir {
			return r, "", true
		}
		if rel, err := filepath.Rel(r.Dir, dir); err == nil && !strings.HasPrefix(rel, "..") {
			return r, filepath.ToSlash(rel), true
		}
	}
	return Root{}, "", false
}

// targetOf reduce un path arbitrario (archivo o dir) al OBJETIVO de escaneo
// del root: para jsonl, el dir de primer nivel bajo el root (dir de slug);
// para sqlite, el root mismo.
func (w *Watcher) targetOf(path string) (Root, string, bool) {
	r, rel, ok := w.relOf(path)
	if !ok {
		return Root{}, "", false
	}
	if r.Strategy == "jsonl_line_schema" && rel != "" {
		seg := strings.SplitN(rel, "/", 2)
		if len(seg) > 0 && seg[0] != "" {
			return r, seg[0], true
		}
	}
	return r, rel, true
}

// Start lanza el bucle interno (fsnotify + reconciliación si está activada)
// hasta que ctx se cancela o Close(). Los eventos llegan por Events().
func (w *Watcher) Start(ctx context.Context) {
	go w.loop(ctx)
}

func (w *Watcher) loop(ctx context.Context) {
	var reconcileC <-chan time.Time
	if w.cfg.ReconcileEnabled {
		t := time.NewTicker(w.cfg.ReconcileInterval)
		defer t.Stop()
		reconcileC = t.C
		// Reconciliación inicial: decide qué objetivos entran al hot set.
		w.Reconcile(time.Now())
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			w.onFSEvent(ev)
		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			// R3: los errores del watcher NUNCA pasan en silencio (un EMFILE
			// no reportado dejaría fuentes frías sin vigilancia sin aviso).
			w.log.Error("watcher: error de fsnotify (R3: doctor lo reporta; la reconciliación lenta cubre)", "err", err.Error())
		case <-reconcileC:
			w.Reconcile(time.Now())
		}
	}
}

// onFSEvent traduce un evento fsnotify a Event del pipeline y mantiene el
// hot set (promoción inmediata en actividad o fuente nueva, R11).
func (w *Watcher) onFSEvent(ev fsnotify.Event) {
	path := ev.Name
	// -shm: la memoria compartida de SQLite la toca CUALQUIER lector — el
	// propio parser (mode=ro) la escribe al leer — así que es ruido por
	// construcción: un evento de -shm se auto-dispara (escaneo → lectura →
	// -shm → evento → escaneo…) y rompería el presupuesto <2% CPU bajo
	// tormenta (P4/§9.4/R9). El latido REAL es el -wal (O7); un -shm sin
	// -wal asociado lo cubre la reconciliación lenta (D2).
	if strings.HasSuffix(path, "-shm") {
		return
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() && ev.Has(fsnotify.Create) {
		// Directorio nuevo bajo un root (p. ej. slug nuevo de claude-code):
		// fuente nueva → promoción INMEDIATA al hot set (R11) y evento create.
		//
		// El stat SOLO se hace para los eventos CREATE: un Write nunca es un
		// directorio nuevo, y el stat por evento era una syscall de más en el
		// camino caliente de la tormenta de eventos (§9.4).
		//
		// El evento lleva el OBJETIVO REDUCIDO (targetOf → dir de primer
		// nivel en jsonl), jamás el rel completo: un dir ANIDADO (p. ej.
		// <uuid>/subagents) ya no se emite como si fuera un dir de slug, así
		// el daemon no lo escanea como fuente fantasma hash("subagents")/…
		// (doble conteo de subagentes). El dir nuevo se promociona COMPLETO:
		// vigilar <uuid>/subagents cierra además el hueco POSIX de dirs
		// anidados (R11: lo que el FS del dir padre no reporta queda cubierto
		// por el watch propio y por la reconciliación lenta, D2).
		if r, target, ok := w.targetOf(path); ok {
			w.promote(path, time.Now())
			w.emit(Event{Root: r.Dir, Rel: target, Kind: OpCreate, Ts: time.Now()})
			return
		}
	}
	r, target, ok := w.targetOf(path)
	if !ok {
		return
	}
	kind := OpWrite
	if ev.Has(fsnotify.Create) {
		kind = OpCreate
	} else if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
		kind = OpRemove
	}
	w.promote(filepath.Join(r.Dir, filepath.FromSlash(target)), time.Now())
	w.emit(Event{Root: r.Dir, Rel: target, Kind: kind, Ts: time.Now(), File: fileOf(r, target, path)})
}

// fileOf computes the affected FILE relative to the scan target (the slug
// dir for jsonl, the root for sqlite). "" = the target itself: the caller
// must scan the WHOLE target (a directory appeared or disappeared).
func fileOf(r Root, target, path string) string {
	if target == "" {
		return ""
	}
	targetDir := filepath.Join(r.Dir, filepath.FromSlash(target))
	rel, err := filepath.Rel(targetDir, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "" // the target itself, or a path outside it
	}
	return filepath.ToSlash(rel)
}

// rootOf busca el root que contiene path.
//
// NOTA (P2, paso 5): usa strings.HasPrefix SIN frontera de separador —
// "/a/bx" matchearía el root "/a/b". Hoy no tiene callers (la reducción de
// eventos usa relOf/targetOf, que comparan con filepath.Rel y SÍ respetan la
// frontera); si se reusa en el paso 5, añadir la frontera: path == r.Dir ||
// strings.HasPrefix(path, r.Dir+string(os.PathSeparator)).
func (w *Watcher) rootOf(path string) string {
	for _, r := range w.roots {
		if strings.HasPrefix(path, r.Dir) {
			return r.Dir
		}
	}
	return ""
}

// promote marca actividad reciente del objetivo y lo mete al hot set si no
// estaba (promoción inmediata, R11).
func (w *Watcher) promote(target string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hot[target] = now
	if _, ok := w.watched[target]; !ok {
		if err := w.fsw.Add(target); err != nil {
			// R3: sin fallo silencioso — el log deja constancia; la
			// reconciliación cubre el objetivo.
			w.log.Error("watcher: no se pudo vigilar el objetivo (R3: doctor lo reporta)", "err", err.Error())
			return
		}
		w.watched[target] = struct{}{}
	}
}

// demote saca el objetivo del hot set (reconciliación: frío > hot_window).
func (w *Watcher) demote(target string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.watched[target]; !ok {
		return
	}
	if err := w.fsw.Remove(target); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
		w.log.Debug("watcher: democión", "err", err.Error())
	}
	delete(w.watched, target)
}

// emit delivers the event without blocking (the daemon has its own pace; a
// drop is covered by the slow reconciliation, D2). With a registered handler
// the event is delivered INLINE (same goroutine): the consumer does not need
// a goroutine of its own per event.
func (w *Watcher) emit(ev Event) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	h := w.handler
	if h == nil {
		select {
		case w.events <- ev:
			w.mu.Unlock()
			return
		default:
		}
		w.mu.Unlock()
		w.log.Warn("watcher: canal de eventos lleno — evento descartado (la reconciliación lo recupera, D2)",
			"kind", ev.Kind)
		return
	}
	w.mu.Unlock()
	h(ev)
}

// activityOf mide la actividad más reciente de un objetivo (mtime más nuevo
// del dir y sus entradas, con profundidad acotada — stat barato, sin abrir
// descriptores de watch; para sqlite incluye -wal/-shm, O7: el mtime del WAL
// es el mejor latido).
func activityOf(dir string, strategy string, depth int) (time.Time, bool) {
	st, err := os.Stat(dir)
	if err != nil {
		return time.Time{}, false
	}
	best := st.ModTime()
	if strategy == "sqlite_table_scan" {
		// NOTA (P3, paso 5): esta rama es hoy MUERTA para los targets reales:
		// el target sqlite es el ROOT (que CONTIENE el .db), no el .db — los
		// sidecars reales son <root>/<x>.db-wal, no <root>-wal. El latido
		// real llega por la recursión de abajo (los sidecars son entradas del
		// root, O7). Se conserva documentada por si el target pasa a ser el
		// propio .db.
		for _, suf := range []string{"-wal", "-shm"} {
			if s2, err := os.Stat(dir + suf); err == nil {
				// -wal/-shm son hermanos del .db: con dir=<root>/<x>.db no
				// aplica; el root sqlite contiene el .db — sidecars junto al
				// .db dentro del root.
				if s2.ModTime().After(best) {
					best = s2.ModTime()
				}
			}
		}
	}
	if depth <= 0 {
		return best, true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return best, true
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if m, ok := activityOf(p, strategy, depth-1); ok && m.After(best) {
				best = m
			}
			continue
		}
		if s2, err := os.Stat(p); err == nil && s2.ModTime().After(best) {
			best = s2.ModTime()
		}
	}
	return best, true
}

// Reconcile ejecuta UNA pasada lenta de verificación (§2.5, D2/R11): mide la
// actividad de cada objetivo, promueve los calientes, demueve los fríos
// (> hot_window sin actividad) y devuelve los eventos de actividad
// descubierta. Es un barrido barato de mtime, no un sondeo de fuentes.
func (w *Watcher) Reconcile(now time.Time) []Event {
	var out []Event
	for _, r := range w.roots {
		for _, target := range Targets(r) {
			m, ok := activityOf(target, r.Strategy, 3)
			if !ok {
				continue
			}
			rel, _ := filepath.Rel(r.Dir, target)
			ev := Event{Root: r.Dir, Rel: filepath.ToSlash(rel), Kind: OpReconcile, Ts: now}
			w.mu.Lock()
			prev, seenBefore := w.hot[target]
			w.mu.Unlock()
			changed := !seenBefore || m.After(prev)
			if changed {
				w.promote(target, m)
				out = append(out, ev)
			}
		}
	}
	// Democión: objetivos vigilados sin actividad dentro del hot window.
	cutoff := now.Add(-w.cfg.HotWindow)
	w.mu.Lock()
	var fríos []string
	for target := range w.watched {
		if isRootDir(w.roots, target) {
			continue // el root SIEMPRE vigilado (descubre fuentes nuevas, D9)
		}
		if last, ok := w.hot[target]; !ok || last.Before(cutoff) {
			fríos = append(fríos, target)
		}
	}
	w.mu.Unlock()
	for _, target := range fríos {
		w.demote(target)
		w.log.Debug("watcher: objetivo demovido del hot set", "dir", target)
	}
	return out
}

func isRootDir(roots []Root, dir string) bool {
	for _, r := range roots {
		if r.Dir == dir {
			return true
		}
	}
	return false
}

// Close cierra el watcher (idempotente).
func (w *Watcher) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	return w.fsw.Close()
}
