// Package watcher implements filesystem monitoring by DIRECTORIES (D9, §1.2
// D2/ADR-0010) with a hot set and slow reconciliation (§2.5, C3):
//
//   - fsnotify over RDCW (Windows, natively recursive), inotify (Linux), and
//     kqueue (macOS — FSEvents rejected: it requires cgo, which is incompatible
//     with CGO_ENABLED=0). Kqueue opens one descriptor per file within each
//     watched directory: the hot set bounds the number of active directories,
//     and at startup RLIMIT_NOFILE is raised soft→hard (R3); if that is not
//     possible, a more aggressive hot set + warning — NEVER a silent EMFILE.
//   - Hot set (watcher.hot_window, default 15 min): only directories with
//     recent activity are watched actively. SLOW RECONCILIATION
//     (default 60 s, can be disabled in config) covers the rest and promotes/
//     demotes them from the hot set (R11: delayed detection up to 60 s in
//     cold dirs; immediate promotion upon discovering new sources).
//   - The watcher watches directories, NEVER individual files (D9): transcripts
//     rotate and change names; the directory is the stable unit. The
//     extraction cursor remains per source (§5 cursors).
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

// Event operations (the daemon reacts by scanning the affected source).
const (
	OpCreate    = "create"    // new source discovered (immediate hot-set promotion, R11)
	OpWrite     = "write"     // source grew/modified
	OpRemove    = "remove"    // source disappeared (transcript rotation)
	OpReconcile = "reconcile" // activity discovered by slow reconciliation
)

// Event is the signal that the watcher produces for the pipeline.
type Event struct {
	Root string // watched root (absolute path resolved by paths.Expand)
	Rel  string // path relative to the root, slash-separated, of the affected TARGET ("" = root)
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

// Root is a watched root directory, resolved by the OS from the manifest
// (§3.1 paths; resolution is already done by the daemon with paths.Expand).
type Root struct {
	Dir      string // absolute path
	Harness  string
	Strategy string // manifest strategy (determines the scan targets)
}

// Config holds the watcher configuration (defaults in internal/config).
type Config struct {
	HotWindow         time.Duration
	ReconcileInterval time.Duration
	ReconcileEnabled  bool
}

// NOFILEStatus records the attempt to raise RLIMIT_NOFILE (§2.5, R3): what
// doctor (step 5) will report; it does not apply on Windows (N/A).
type NOFILEStatus struct {
	Raised bool
	Soft   uint64
	Hard   uint64
	Err    error
	N_A    bool // platform without RLIMIT_NOFILE (Windows)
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

// Watcher watches roots by directory with a hot set + reconciliation.
type Watcher struct {
	cfg   Config
	roots []Root
	// prefixes[i] = roots[i].Dir + separator: the boundary of the root, used
	// by the event hot path to reduce a path to its root WITHOUT allocating
	// (the prefix is computed once, at construction).
	prefixes []string
	byDir    map[string]Root
	fsw      *fsnotify.Watcher
	events   chan Event
	log      *slog.Logger
	nofile   NOFILEStatus

	mu      sync.Mutex
	hot     map[string]time.Time // target (absolute dir) → last known activity
	watched map[string]struct{}  // targets currently in fsnotify (in addition to the roots)
	closed  bool
	// handler: the callback that receives the events INLINE, in the
	// watcher's own goroutine. With a handler the events are NOT delivered
	// through the Events() channel: the consumer does not need a second
	// goroutine, and the channel handoff that wakes an OS thread on every
	// event disappears (the biggest CPU item of the daemon under an event
	// storm, §9.4).
	handler func(Event)
}

// New constructs the watcher. On POSIX it raises RLIMIT_NOFILE soft→hard at
// startup (§2.5/R3): if it cannot (or the hard limit is low), it reduces the
// hot window to 1/4 (a more aggressive hot set: FEWER directories in fsnotify)
// and records that in NOFILE() for doctor — never a silent failure.
func New(cfg Config, roots []Root, log *slog.Logger) (*Watcher, error) {
	if log == nil {
		log = slog.Default()
	}
	if len(roots) == 0 {
		// Daemon with no harnesses with data on this OS (D3): watcher IDLE —
		// the daemon remains alive (doctor reports it, step 5; manifests with
		// new paths appear upon restart).
		log.Warn("watcher: no roots to watch (no harness with data on this OS)")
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
			log.Warn("RLIMIT_NOFILE could not be raised (R3): more aggressive hot set; doctor reports it",
				"err", nofile.Err.Error())
			cfg.HotWindow = max(time.Minute, cfg.HotWindow/4)
		case nofile.Hard < 1024:
			log.Warn("RLIMIT_NOFILE hard limit too low (R3, kqueue opens one descriptor per file): more aggressive hot set; doctor reports it",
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
		cfg:      cfg,
		roots:    roots,
		prefixes: rootPrefixes(roots),
		byDir:    map[string]Root{},
		fsw:      fsw,
		events:   make(chan Event, 1024),
		log:      log,
		nofile:   nofile,
		hot:      map[string]time.Time{},
		watched:  map[string]struct{}{},
	}
	for _, r := range roots {
		w.byDir[r.Dir] = r
		// The root is ALWAYS watched: it is cheap (one per root) and it is the
		// unit that discovers new sources (D9).
		if err := fsw.Add(r.Dir); err != nil {
			fsw.Close()
			return nil, fmt.Errorf("watcher: vigilando root %s: %w", r.Dir, err)
		}
	}
	return w, nil
}

// NOFILE returns the state of the RLIMIT_NOFILE attempt (for doctor, step 5).
func (w *Watcher) NOFILE() NOFILEStatus { return w.nofile }

// HotSet returns the actively watched targets (excluding the roots, which are
// always watched): what doctor (§2.5, step 5) reports.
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

// Events is the event channel (buffered; on overflow events are dropped with
// a log entry — slow reconciliation is the safety net, D2).
func (w *Watcher) Events() <-chan Event { return w.events }

// SetHandler registers the callback that receives events INLINE, in the
// watcher's goroutine. With a handler, events are NOT delivered through the
// Events() channel: the consumer does not need a second goroutine, and the
// channel handoff that wakes an OS thread on every event disappears (§9.4).
//
// The handler is called WITHOUT the watcher's lock: the consumer can call
// back into the watcher (hot set) without risking deadlock.
func (w *Watcher) SetHandler(h func(Event)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handler = h
}

// Targets returns the scan targets of a root (D9/§3.3):
//   - sqlite_table_scan: the root itself (it contains the .db);
//   - jsonl_line_schema: the SUBDIRECTORIES of the root (slug dirs;
//     claude-code: ~/.claude/projects/<proyecto>/). The parser explores
//     inside (including subagents/, H2); the watcher watches the slug dir.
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
		// sqlite_table_scan (and any strategy with a single source at the
		// root): the root is the target.
		return []string{r.Dir}
	}
}

// rootPrefixes builds the boundary prefix of every root (dir + separator):
// the event hot path uses it to reduce a path to its root without allocating.
func rootPrefixes(roots []Root) []string {
	out := make([]string, len(roots))
	for i, r := range roots {
		out[i] = r.Dir + string(os.PathSeparator)
	}
	return out
}

// relOf computes the relative path (slash-separated) of dir with respect to its root.
//
// The fast path is a prefix slice: the watched path is always under its root,
// so the relative path is the remainder of the string. filepath.Rel is the
// fallback for the shapes the prefix does not cover (§9.4: the storm's hot
// path must not allocate per event).
func (w *Watcher) relOf(dir string) (Root, string, bool) {
	for i, r := range w.roots {
		if dir == r.Dir {
			return r, "", true
		}
		if i < len(w.prefixes) && strings.HasPrefix(dir, w.prefixes[i]) {
			return r, filepath.ToSlash(dir[len(w.prefixes[i]):]), true
		}
		if rel, err := filepath.Rel(r.Dir, dir); err == nil && !strings.HasPrefix(rel, "..") {
			return r, filepath.ToSlash(rel), true
		}
	}
	return Root{}, "", false
}

// targetOf reduces an arbitrary path (file or dir) to the root's scan
// TARGET: for jsonl, the first-level dir under the root (slug dir); for
// sqlite, the root itself.
//
// The hot path (the event storm) does NOT allocate: the first segment of the
// relative path is a SLICE of the event's own path (the separator is the
// only difference between the OS and the slash form, and the segment has no
// separator inside).
func (w *Watcher) targetOf(path string) (Root, string, bool) {
	for i, r := range w.roots {
		if path == r.Dir {
			return r, "", true
		}
		if i >= len(w.prefixes) || !strings.HasPrefix(path, w.prefixes[i]) {
			continue
		}
		rest := path[len(w.prefixes[i]):]
		if r.Strategy == "jsonl_line_schema" && rest != "" {
			// The first segment of the rel (the slug dir). IndexAny instead of
			// SplitN: the hot path must not allocate a slice per event.
			if j := strings.IndexAny(rest, `/\`); j >= 0 {
				rest = rest[:j]
			}
			if rest != "" {
				return r, rest, true
			}
		}
		return r, filepath.ToSlash(rest), true
	}
	// Fallback: the path is not under a root by prefix (a shape the prefix
	// does not cover): the relative path decides.
	return w.relOf(path)
}

// Start launches the internal loop (fsnotify + reconciliation if enabled)
// until ctx is canceled or Close() is called. Events arrive through Events().
func (w *Watcher) Start(ctx context.Context) {
	go w.loop(ctx)
}

func (w *Watcher) loop(ctx context.Context) {
	var reconcileC <-chan time.Time
	if w.cfg.ReconcileEnabled {
		t := time.NewTicker(w.cfg.ReconcileInterval)
		defer t.Stop()
		reconcileC = t.C
		// Initial reconciliation: decides which targets enter the hot set.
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
			// R3: watcher errors NEVER pass silently (an unreported EMFILE
			// would leave cold sources unwatched without warning).
			w.log.Error("watcher: fsnotify error (R3: doctor reports it; slow reconciliation covers it)", "err", err.Error())
		case <-reconcileC:
			w.Reconcile(time.Now())
		}
	}
}

// onFSEvent translates an fsnotify event into a pipeline Event and maintains
// the hot set (immediate promotion on activity or a new source, R11).
func (w *Watcher) onFSEvent(ev fsnotify.Event) {
	path := ev.Name
	// -shm: SQLite shared memory is touched by ANY reader — the parser itself
	// (mode=ro) writes it when reading — so it is noise by construction: an
	// -shm event self-triggers (scan → read → -shm → event → scan…) and would
	// break the <2% CPU budget under a storm (P4/§9.4/R9). The REAL heartbeat
	// is the -wal (O7); a -shm without an associated -wal is covered by slow
	// reconciliation (D2).
	if strings.HasSuffix(path, "-shm") {
		return
	}
	if ev.Has(fsnotify.Create) {
		// The stat is ONLY done for CREATE events: a Write is never a new
		// directory, and stat'ing each event was an extra syscall on the
		// event storm's hot path (§9.4). The check of the event kind comes
		// FIRST: evaluating it after the stat meant paying the syscall on
		// EVERY event (on Windows a stat of a just-written file costs
		// ~0.16 ms of CPU — at 50 events/s that was most of the storm's
		// CPU).
		if st, err := os.Stat(path); err == nil && st.IsDir() {
			// New directory under a root (e.g. a new claude-code slug):
			// new source → IMMEDIATE promotion to the hot set (R11) and a create
			// event.
			//
			// The event carries the REDUCED TARGET (targetOf → first-level dir in
			// jsonl), never the full rel: a NESTED dir (e.g.
			// <uuid>/subagents) is no longer emitted as if it were a slug dir, so
			// the daemon does not scan it as the phantom source hash("subagents")/…
			// (double-counting subagents). The new dir is promoted COMPLETE:
			// watching <uuid>/subagents also closes the POSIX gap for nested dirs
			// (R11: what the parent dir's FS does not report is covered by the
			// watch on it and by slow reconciliation, D2).
			if r, target, ok := w.targetOf(path); ok {
				w.promote(path, time.Now())
				w.emit(Event{Root: r.Dir, Rel: target, Kind: OpCreate, Ts: time.Now()})
				return
			}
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
	// The target's absolute path is computed ONCE and shared by the promotion
	// and the file reduction (§9.4: the storm's hot path must not allocate
	// per event). The join is a plain concatenation: the target is a single
	// segment (no separator inside), so filepath.Join's cleaning is not
	// needed and the hot path saves an allocation.
	targetDir := r.Dir + string(os.PathSeparator) + target
	w.promote(targetDir, time.Now())
	w.emit(Event{Root: r.Dir, Rel: target, Kind: kind, Ts: time.Now(), File: fileOf(targetDir, path)})
}

// fileOf computes the affected FILE relative to the scan target (the slug
// dir for jsonl, the root for sqlite). "" = the target itself: the caller
// must scan the WHOLE target (a directory appeared or disappeared).
//
// The fast path is a prefix slice: the watched path is always under the
// target dir, so the relative path is the remainder of the string. The
// fallback (filepath.Rel) covers the shapes the prefix does not (a path
// outside the target → "").
func fileOf(targetDir, path string) string {
	if targetDir == path {
		return ""
	}
	prefix := targetDir + string(os.PathSeparator)
	if strings.HasPrefix(path, prefix) {
		return filepath.ToSlash(path[len(prefix):])
	}
	rel, err := filepath.Rel(targetDir, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "" // the target itself, or a path outside it
	}
	return filepath.ToSlash(rel)
}

// rootOf finds the root that contains path.
//
// NOTE (P2, step 5): it uses strings.HasPrefix WITHOUT a separator boundary —
// "/a/bx" would match the root "/a/b". It currently has no callers (event
// reduction uses relOf/targetOf, which compare with filepath.Rel and DO
// respect the boundary); if it is reused in step 5, add the boundary: path == r.Dir ||
// strings.HasPrefix(path, r.Dir+string(os.PathSeparator)).
func (w *Watcher) rootOf(path string) string {
	for _, r := range w.roots {
		if strings.HasPrefix(path, r.Dir) {
			return r.Dir
		}
	}
	return ""
}

// promote marks recent activity for the target and adds it to the hot set if
// it was not already there (immediate promotion, R11).
func (w *Watcher) promote(target string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hot[target] = now
	if _, ok := w.watched[target]; !ok {
		if err := w.fsw.Add(target); err != nil {
			// R3: no silent failure — the log records it; reconciliation
			// covers the target.
			w.log.Error("watcher: could not watch the target (R3: doctor reports it)", "err", err.Error())
			return
		}
		w.watched[target] = struct{}{}
	}
}

// demote removes the target from the hot set (reconciliation: cold > hot_window).
func (w *Watcher) demote(target string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.watched[target]; !ok {
		return
	}
	if err := w.fsw.Remove(target); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
		w.log.Debug("watcher: demotion", "err", err.Error())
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
		w.log.Warn("watcher: event channel full — event dropped (reconciliation recovers it, D2)",
			"kind", ev.Kind)
		return
	}
	w.mu.Unlock()
	h(ev)
}

// activityOf measures the most recent activity of a target (newest mtime of
// the dir and its entries, with bounded depth — cheap stat, without opening
// watch descriptors; for sqlite it includes -wal/-shm, O7: the WAL mtime is
// the best heartbeat).
func activityOf(dir string, strategy string, depth int) (time.Time, bool) {
	st, err := os.Stat(dir)
	if err != nil {
		return time.Time{}, false
	}
	best := st.ModTime()
	if strategy == "sqlite_table_scan" {
		// NOTE (P3, step 5): this branch is currently DEAD for real targets:
		// the sqlite target is the ROOT (which CONTAINS the .db), not the .db —
		// real sidecars are <root>/<x>.db-wal, not <root>-wal. The real
		// heartbeat arrives through the recursion below (the sidecars are
		// entries of the root, O7). It is preserved and documented in case the
		// target becomes the .db itself.
		for _, suf := range []string{"-wal", "-shm"} {
			if s2, err := os.Stat(dir + suf); err == nil {
				// -wal/-shm are siblings of the .db: this does not apply with
				// dir=<root>/<x>.db; the sqlite root contains the .db —
				// sidecars alongside the .db inside the root.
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

// Reconcile performs ONE slow verification pass (§2.5, D2/R11): it measures
// the activity of each target, promotes hot targets, demotes cold ones
// (> hot_window without activity), and returns events for discovered
// activity. It is a cheap mtime sweep, not a source poll.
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
	// Demotion: watched targets with no activity within the hot window.
	cutoff := now.Add(-w.cfg.HotWindow)
	w.mu.Lock()
	var frozen []string
	for target := range w.watched {
		if isRootDir(w.roots, target) {
			continue // the root is ALWAYS watched (discovers new sources, D9)
		}
		if last, ok := w.hot[target]; !ok || last.Before(cutoff) {
			frozen = append(frozen, target)
		}
	}
	w.mu.Unlock()
	for _, target := range frozen {
		w.demote(target)
		w.log.Debug("watcher: target demoted from the hot set", "dir", target)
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

// Close closes the watcher (idempotent).
func (w *Watcher) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	return w.fsw.Close()
}
