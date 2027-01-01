package watcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// mkTree creates root/<slug>/<uuid>.jsonl (claude-code layout, D9: the watcher
// watches root and slug dirs, never individual files).
func mkTree(t *testing.T, root, slug, uuid string) string {
	t.Helper()
	dir := filepath.Join(root, slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, uuid+".jsonl")
	if err := os.WriteFile(f, []byte("{\"type\":\"user\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func jsonlRoot(dir string) []Root {
	return []Root{{Dir: dir, Harness: "claude-code", Strategy: "jsonl_line_schema"}}
}

func sqliteRoot(dir string) []Root {
	return []Root{{Dir: dir, Harness: "opencode", Strategy: "sqlite_table_scan"}}
}

// waitForEvent consumes Events() until it finds a matching event (or times out).
func waitForEvent(t *testing.T, w *Watcher, match func(Event) bool) Event {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-w.Events():
			if !ok {
				t.Fatal("event channel closed unexpectedly")
			}
			if match(ev) {
				return ev
			}
		case <-deadline:
			t.Fatal("timeout waiting for event (FS event detection failed)")
		}
	}
}

// TestDeteccionPorEventos: creation and growth detected through OS FS events
// (RDCW Windows — natively recursive; inotify/kqueue after the slug dir is
// promoted to the hot set). Runs on all 3 platforms (§9.3).
func TestDeteccionPorEventos(t *testing.T) {
	root := t.TempDir()
	slug := mkTree(t, root, "-Users-dev-CLIENTES", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")

	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)

	// Reconciliation promotes the existing slug dir to the hot set (on
	// Windows the RDCW root is already recursive; on POSIX the slug dir
	// must be watched to see the transcript grow).
	w.Reconcile(time.Now())
	if got := w.HotSet(); len(got) != 1 {
		t.Fatalf("hot set = %v, want the promoted slug dir", got)
	}

	// Transcript growth (append) → event from FS events.
	f := filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	fh, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString("{\"type\":\"assistant\"}\n"); err != nil {
		fh.Close()
		t.Fatal(err)
	}
	fh.Close()
	ev := waitForEvent(t, w, func(e Event) bool { return e.Kind == OpWrite || e.Kind == OpCreate })
	if ev.Root != root {
		t.Errorf("event root = %q, want %q", ev.Root, root)
	}
	if !strings.Contains(ev.Rel, "a1b2c3d4") && ev.Rel != "" {
		// D9: the watcher reports the target (slug dir), never the individual
		// file; in the recursive Windows root, the target is the slug.
		t.Logf("event rel = %q (the target may be the slug dir or the root)", ev.Rel)
	}

	// New source (new slug dir under the root) → OpCreate with immediate
	// promotion to the hot set (R11).
	mkTree(t, root, "-Users-dev-CLIENTES-2", "b2c3d4e5-f6a7-4b2c-9d3e-4f5a6b7c8d9e")
	waitForEvent(t, w, func(e Event) bool { return e.Kind == OpCreate && strings.Contains(e.Rel, "CLIENTES-2") })
	if got := w.HotSet(); len(got) != 2 {
		t.Fatalf("hot set after new source = %v, want 2 (immediate promotion, R11)", got)
	}
}

// TestEventoInformaElArchivoAfectado (§9.4 budget): the event carries the
// FILE that changed, relative to the scan target. The daemon uses it to
// scan ONLY that source instead of the whole target dir — re-scanning the
// dir on every event was the storm amplification (the untouched sources of
// the dir were stat'ed, opened and closed for nothing).
//
// The event about a DIRECTORY keeps File empty: the caller must scan the
// whole target (a new dir can hold sources nobody reported yet).
func TestEventoInformaElArchivoAfectado(t *testing.T) {
	root := t.TempDir()
	slug := mkTree(t, root, "proyecto", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	uuidDir := filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	nested := filepath.Join(uuidDir, "subagents")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(transcript, []byte("{\"type\":\"assistant\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(nested, "agent-2c8e4d55.jsonl")
	if err := os.WriteFile(sub, []byte("{\"type\":\"assistant\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.Reconcile(time.Now())

	// A FILE of the target: the event names it.
	w.onFSEvent(fsnotify.Event{Name: transcript, Op: fsnotify.Write})
	ev := waitForEvent(t, w, func(e Event) bool { return e.Kind == OpWrite })
	if ev.Rel != "proyecto" {
		t.Fatalf("event rel = %q, want the target %q", ev.Rel, "proyecto")
	}
	if ev.File != "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl" {
		t.Fatalf("event file = %q, want the transcript name", ev.File)
	}

	// A NESTED file (the subagent transcript): the rel is relative to the
	// TARGET (the slug dir), not to the root.
	w.onFSEvent(fsnotify.Event{Name: sub, Op: fsnotify.Write})
	ev = waitForEvent(t, w, func(e Event) bool { return e.Kind == OpWrite && e.File != "" && strings.Contains(e.File, "subagents") })
	if ev.File != "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d/subagents/agent-2c8e4d55.jsonl" {
		t.Fatalf("event file = %q, want the subagent rel inside the target", ev.File)
	}

	// A DIRECTORY: the whole target must be scanned (File empty).
	otro := filepath.Join(root, "proyecto-2")
	if err := os.MkdirAll(otro, 0o755); err != nil {
		t.Fatal(err)
	}
	w.onFSEvent(fsnotify.Event{Name: otro, Op: fsnotify.Create})
	ev = waitForEvent(t, w, func(e Event) bool { return e.Kind == OpCreate && e.Rel == "proyecto-2" })
	if ev.File != "" {
		t.Fatalf("event file = %q, want \"\" (a directory event needs the whole target)", ev.File)
	}
}

// TestEventoDirAnidadoReduceAlTarget (R1 regression): a NESTED dir under a
// jsonl root (e.g. claude-code's <uuid>/subagents, with the subagent
// transcript ALREADY inside) is emitted with the FIRST-level dir's rel
// (targetOf), never the full rel. If "<uuid>/subagents" were emitted, the
// daemon would scan it as a slug dir and create the phantom source
// hash("subagents")/… (double-counting subagents). The nested dir IS
// watched in the hot set (closes the POSIX nested-dir gap, R11/D2).
func TestEventoDirAnidadoReduceAlTarget(t *testing.T) {
	root := t.TempDir()
	slug := mkTree(t, root, "proyecto", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	uuidDir := filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	nested := filepath.Join(uuidDir, "subagents")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	// The subagent ALREADY exists inside the nested dir (real scenario:
	// subagents appear halfway through a session).
	if err := os.WriteFile(filepath.Join(nested, "agent-2c8e4d55.jsonl"), []byte("{\"type\":\"assistant\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)

	// FS event whose path is the NESTED dir (create/attrib on
	// <uuid>/subagents): exactly the bug's signal.
	w.onFSEvent(fsnotify.Event{Name: nested, Op: fsnotify.Create})
	ev := waitForEvent(t, w, func(e Event) bool { return e.Kind == OpCreate })
	if ev.Root != root {
		t.Errorf("event root = %q, want %q", ev.Root, root)
	}
	if ev.Rel != "proyecto" {
		t.Fatalf("event rel = %q, want the FIRST-level dir %q (no hash(\"subagents\") ghost)", ev.Rel, "proyecto")
	}
	// The nested dir remained watched (POSIX gap covered, R11/D2).
	if hot := w.HotSet(); !slices.Contains(hot, nested) {
		t.Fatalf("hot set = %v, want %q watched", hot, nested)
	}

	// A new FIRST-level dir (a real slug) is still emitted as the target.
	otro := filepath.Join(root, "proyecto-2")
	if err := os.MkdirAll(otro, 0o755); err != nil {
		t.Fatal(err)
	}
	w.onFSEvent(fsnotify.Event{Name: otro, Op: fsnotify.Create})
	ev = waitForEvent(t, w, func(e Event) bool { return e.Kind == OpCreate && e.Rel == "proyecto-2" })
	if ev.Root != root {
		t.Errorf("event root = %q, want %q", ev.Root, root)
	}
}

// TestReconciliacionDetectaActividadYPromueve: slow reconciliation covers
// cold dirs (R11: delayed detection) and promotes them to the hot set.
func TestReconciliacionDetectaActividadYPromueve(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")

	w, err := New(Config{HotWindow: time.Hour, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// Cold dir (not yet watched): reconciliation discovers and promotes it.
	evs := w.Reconcile(time.Now())
	if len(evs) != 1 || evs[0].Kind != OpReconcile {
		t.Fatalf("reconciliation events = %+v, want 1 OpReconcile", evs)
	}
	if len(w.HotSet()) != 1 {
		t.Fatalf("hot set = %v, want 1", w.HotSet())
	}
	// Second pass without new activity: zero new events (cheap).
	if evs := w.Reconcile(time.Now()); len(evs) != 0 {
		t.Fatalf("reconciliation without changes produced %+v, want 0", evs)
	}
	// New activity → event (and promotion is already active).
	f := filepath.Join(root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(f, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if evs := w.Reconcile(time.Now()); len(evs) != 1 {
		t.Fatalf("reconciliation with new activity = %+v, want 1", evs)
	}
}

// TestDemocionDelHotSet: a cold target (> hot_window without activity) leaves
// the hot set; the root is NEVER demoted (it discovers new sources, D9).
func TestDemocionDelHotSet(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")

	w, err := New(Config{HotWindow: 100 * time.Millisecond, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	w.Reconcile(time.Now())
	if len(w.HotSet()) != 1 {
		t.Fatalf("hot set = %v, want 1", w.HotSet())
	}
	time.Sleep(250 * time.Millisecond) // > hot_window: the target is cold
	w.Reconcile(time.Now())
	if got := w.HotSet(); len(got) != 0 {
		t.Fatalf("hot set after demotion = %v, want empty (R11)", got)
	}
	// Activity returns → re-promotion.
	f := filepath.Join(root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(f, []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.Reconcile(time.Now())
	if len(w.HotSet()) != 1 {
		t.Fatalf("hot set after re-promotion = %v, want 1", w.HotSet())
	}
}

// TestTargetsPorEstrategia: jsonl → subdirs (slug dirs); sqlite → the root
// itself (it contains the .db).
func TestTargetsPorEstrategia(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")

	js := Targets(jsonlRoot(root)[0])
	if len(js) != 1 || !strings.Contains(js[0], "slug-a") {
		t.Fatalf("targets jsonl = %v, want [slug-a]", js)
	}
	sq := Targets(sqliteRoot(root)[0])
	if len(sq) != 1 || sq[0] != root {
		t.Fatalf("targets sqlite = %v, want [root]", sq)
	}
}

// TestSqliteSidecarsComoLatido: the -wal mtime counts as activity
// (O7: the WAL is the best heartbeat; recent data may live ONLY in it).
func TestSqliteSidecarsComoLatido(t *testing.T) {
	root := t.TempDir()
	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, sqliteRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	db := filepath.Join(root, "opencode.db")
	if err := os.WriteFile(db, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wal := db + "-wal"
	if err := os.WriteFile(wal, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	evs := w.Reconcile(time.Now())
	if len(evs) != 1 {
		t.Fatalf("reconciliation with .db/-wal = %+v, want 1", evs)
	}
	// Without sidecars there would be no error: the activity comes from the
	// root itself (st mtime).
}

// TestNOFILEPorPlataforma: POSIX reports soft/hard and raises soft→hard (R3);
// Windows reports N/A. The mandatory macOS runner verification (§9.3,
// 1000-session fixture) remains pending mac CI.
func TestNOFILEPorPlataforma(t *testing.T) {
	root := t.TempDir()
	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	st := w.NOFILE()
	switch runtime.GOOS {
	case "windows":
		if !st.N_A {
			t.Fatalf("Windows must report N/A (RDCW does not open one descriptor per file): %+v", st)
		}
	default:
		if st.Hard == 0 {
			t.Fatalf("POSIX must report the hard limit (§2.5): %+v", st)
		}
		if st.Err != nil {
			t.Logf("RLIMIT_NOFILE could not be raised on this runner (R3 explicit degradation): %v", st.Err)
		}
	}
}

// TestProberNoFalla: process sampling returns per-harness corroboration
// (GUARANTEED level, A2) without error, even if no processes are alive.
func TestProberNoFalla(t *testing.T) {
	res, err := ProbeProcesses(context.Background(), []string{"claude-code", "opencode", "hermes", "antigravity"})
	if err != nil {
		t.Fatalf("process sampling: %v", err)
	}
	for _, h := range []string{"claude-code", "opencode", "hermes", "antigravity"} {
		hp, ok := res[h]
		if !ok {
			t.Fatalf("harness %s missing from the sampling", h)
		}
		if hp.Harness != h {
			t.Errorf("harness = %q, want %q", hp.Harness, h)
		}
		if hp.Procs < 0 || hp.WithCWD < 0 || hp.WithCWD > hp.Procs {
			t.Errorf("incoherent sampling: %+v", hp)
		}
		if hp.Procs > 0 && hp.WithCWD == 0 {
			// A2/R12: without a readable cwd the per-session association is
			// unavailable — per-harness corroboration is still guaranteed.
			t.Logf("harness %s with %d processes and cwd unavailable (A2: best-effort, doctor reports it)", h, hp.Procs)
		}
	}
}

// tocarArbol updates the mtimes of all .jsonl files in the tree ("now"
// activity for the hot-set assertions, §2.5).
func tocarArbol(t *testing.T, root string) {
	t.Helper()
	now := time.Now()
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			return os.Chtimes(p, now, now)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestWatcher1000SesionesRlimitHotSet (§9.3, C3/R3/§2.5, step 6): 1000-session
// fixture (50 slugs × 20 sessions) against the descriptor limit.
// Design assertions (§9.3):
//
//	(a) startup raises RLIMIT_NOFILE soft→hard (POSIX) OR explicitly degrades
//	    to the hot set with a warning — recorded, NEVER silent;
//	(b) ZERO silent EMFILE failures: ALL targets are watched
//	    (a failed fsw.Add leaves the target out of the hot set → the count
//	    detects it);
//	(c) the hot set promotes/demotes according to activity (reconciliation).
//
// Mandatory verification on the macOS runner (kqueue opens one descriptor per
// file; default soft limit 256): ALWAYS runs on all 3 CI platforms.
func TestWatcher1000SesionesRlimitHotSet(t *testing.T) {
	if testing.Short() {
		t.Skip("1000-session fixture skipped in -short")
	}
	const slugs, sesiones = 50, 20
	root := t.TempDir()
	for s := 0; s < slugs; s++ {
		slug := fmt.Sprintf("-Users-dev-proyecto-%02d", s)
		dir := filepath.Join(root, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < sesiones; j++ {
			uuid := fmt.Sprintf("%08x-0000-4000-8000-%012x", s*sesiones+j+1, s*sesiones+j+1)
			if err := os.WriteFile(filepath.Join(dir, uuid+".jsonl"), []byte("{\"type\":\"user\"}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// (a) RLIMIT at startup: the watcher raises it soft→hard or degrades with
	// a RECORDED warning (the caller sees the exact state; doctor reports it).
	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatalf("watcher with 1000 sessions: %v (R3: %s)", err, runtime.GOOS)
	}
	defer w.Close()
	st := w.NOFILE()
	t.Logf("RLIMIT_NOFILE (%s): soft=%d hard=%d raised=%v err=%v N/A=%v", runtime.GOOS, st.Soft, st.Hard, st.Raised, st.Err, st.N_A)
	switch runtime.GOOS {
	case "windows":
		if !st.N_A {
			t.Fatalf("Windows must report N/A (RDCW does not open one descriptor per file): %+v", st)
		}
	default:
		if st.Hard == 0 {
			t.Fatalf("RLIMIT_NOFILE without a recorded hard limit (§2.5): %+v", st)
		}
		if st.Hard < 1000 && st.Err == nil {
			// Hard < fixture sources and WITHOUT explicit degradation = the
			// case the design forbids (an expected silent EMFILE, R3).
			t.Fatalf("hard limit %d < 1000 sources without explicit degradation to the hot set (R3): %+v", st.Hard, st)
		}
	}

	// (b) initial reconciliation: the 50 slug dirs enter the hot set. A
	// silent EMFILE (failed fsw.Add in promote) would leave targets outside.
	evs := w.Reconcile(time.Now())
	if len(evs) != slugs {
		t.Fatalf("reconciliation = %d events, want %d (one per slug dir)", len(evs), slugs)
	}
	hot := w.HotSet()
	if len(hot) != slugs {
		// R3: silent descriptor failure — the test FAILS with the data.
		t.Fatalf("hot set = %d/%d dirs (%d missing): silent EMFILE or unreported fsw.Add failure (R3/§2.5) — this CANNOT pass as green", len(hot), slugs, slugs-len(hot))
	}

	// FS events over the large tree: append to a source → OpWrite.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	f := filepath.Join(hot[0], fmt.Sprintf("%08x-0000-4000-8000-%012x.jsonl", 1, 1))
	if st, err := os.Stat(f); err != nil || st.IsDir() {
		t.Fatalf("test source missing: %s (%v)", f, err)
	}
	fh, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString("{\"type\":\"assistant\"}\n"); err != nil {
		fh.Close()
		t.Fatal(err)
	}
	fh.Close()
	waitForEvent(t, w, func(e Event) bool {
		return (e.Kind == OpWrite || e.Kind == OpCreate) && strings.Contains(e.Rel, "-Users-dev-proyecto-00")
	})

	// (c) hot-set promotion/demotion: short window → reconciliation demotes
	// cold targets; activity re-promotes them (R11). promote records the
	// ACTIVITY mtime: with a short window, touch the WHOLE tree first
	// (otherwise, the same pass demotes items with old activity — the design's
	// correct behavior, §2.5). The window (1 s) must cover the duration
	// of the Chtimes walk over 1000 files (~200 ms).
	w2, err := New(Config{HotWindow: time.Second, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatalf("watcher 2: %v", err)
	}
	defer w2.Close()
	tocarArbol(t, root)
	w2.Reconcile(time.Now())
	if got := len(w2.HotSet()); got != slugs {
		t.Fatalf("initial hot set = %d, want %d", got, slugs)
	}
	time.Sleep(1500 * time.Millisecond) // > hot_window: cold
	w2.Reconcile(time.Now())
	if got := len(w2.HotSet()); got != 0 {
		t.Fatalf("hot set after demotion = %d, want 0 (§2.5 c)", got)
	}
	if err := os.Chtimes(f, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if evs := w2.Reconcile(time.Now()); len(evs) == 0 {
		t.Fatal("no event after new activity (broken promotion, R11)")
	}
	if got := len(w2.HotSet()); got != 1 {
		t.Fatalf("hot set after re-promotion = %d, want 1 (§2.5 c)", got)
	}
}
