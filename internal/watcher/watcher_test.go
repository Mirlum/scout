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

// mkTree crea root/<slug>/<uuid>.jsonl (layout claude-code, D9: el watcher
// vigila root y dirs de slug, nunca archivos individuales).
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

// waitForEvent consume Events() hasta encontrar uno que matchee (o timeout).
func waitForEvent(t *testing.T, w *Watcher, match func(Event) bool) Event {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-w.Events():
			if !ok {
				t.Fatal("canal de eventos cerrado inesperadamente")
			}
			if match(ev) {
				return ev
			}
		case <-deadline:
			t.Fatal("timeout esperando evento (detección por eventos del FS falló)")
		}
	}
}

// TestDeteccionPorEventos: creación y crecimiento detectados por eventos del
// FS del OS (RDCW Windows — recursivo nativo; inotify/kqueue tras la
// promoción del dir de slug al hot set). Corre en las 3 plataformas (§9.3).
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

	// La reconciliación promueve el dir de slug existente al hot set (en
	// Windows el root RDCW ya es recursivo; en POSIX el dir de slug debe
	// estar vigilado para ver crecer el transcript).
	w.Reconcile(time.Now())
	if got := w.HotSet(); len(got) != 1 {
		t.Fatalf("hot set = %v, want el dir de slug promovido", got)
	}

	// Crecimiento del transcript (append) → evento por eventos del FS.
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
		t.Errorf("evento root = %q, want %q", ev.Root, root)
	}
	if !strings.Contains(ev.Rel, "a1b2c3d4") && ev.Rel != "" {
		// D9: el watcher reporta el objetivo (dir de slug), nunca el archivo
		// individual; en el root recursivo de Windows el objetivo es el slug.
		t.Logf("evento rel = %q (el objetivo puede ser el dir de slug o el root)", ev.Rel)
	}

	// Fuente nueva (dir de slug nuevo bajo el root) → OpCreate con promoción
	// inmediata del hot set (R11).
	mkTree(t, root, "-Users-dev-CLIENTES-2", "b2c3d4e5-f6a7-4b2c-9d3e-4f5a6b7c8d9e")
	waitForEvent(t, w, func(e Event) bool { return e.Kind == OpCreate && strings.Contains(e.Rel, "CLIENTES-2") })
	if got := w.HotSet(); len(got) != 2 {
		t.Fatalf("hot set tras fuente nueva = %v, want 2 (promoción inmediata, R11)", got)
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

// TestEventoDirAnidadoReduceAlTarget (regresión R1): un dir ANIDADO bajo un
// root de jsonl (p. ej. <uuid>/subagents de claude-code, con el transcript del
// subagente YA dentro) se emite con el rel del dir de PRIMER nivel (targetOf),
// jamás el rel completo. Si se emitiera "<uuid>/subagents", el daemon lo
// escanearía como dir de slug y crearía la fuente fantasma
// hash("subagents")/… (doble conteo de subagentes). El dir anidado SÍ queda
// vigilado en el hot set (cierra el hueco POSIX de dirs anidados, R11/D2).
func TestEventoDirAnidadoReduceAlTarget(t *testing.T) {
	root := t.TempDir()
	slug := mkTree(t, root, "proyecto", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	uuidDir := filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	nested := filepath.Join(uuidDir, "subagents")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	// El subagente YA existe dentro del dir anidado (escenario real: los
	// subagentes aparecen a mitad de sesión).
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

	// Evento del FS cuyo path es el DIR anidado (create/attrib sobre
	// <uuid>/subagents): exactamente la señal del bug.
	w.onFSEvent(fsnotify.Event{Name: nested, Op: fsnotify.Create})
	ev := waitForEvent(t, w, func(e Event) bool { return e.Kind == OpCreate })
	if ev.Root != root {
		t.Errorf("evento root = %q, want %q", ev.Root, root)
	}
	if ev.Rel != "proyecto" {
		t.Fatalf("evento rel = %q, want el dir de PRIMER nivel %q (sin fantasma hash(\"subagents\"))", ev.Rel, "proyecto")
	}
	// El dir anidado quedó vigilado (hueco POSIX cubierto, R11/D2).
	if hot := w.HotSet(); !slices.Contains(hot, nested) {
		t.Fatalf("hot set = %v, want %q vigilado", hot, nested)
	}

	// Un dir de PRIMER nivel nuevo (slug real) sigue emitiéndose como target.
	otro := filepath.Join(root, "proyecto-2")
	if err := os.MkdirAll(otro, 0o755); err != nil {
		t.Fatal(err)
	}
	w.onFSEvent(fsnotify.Event{Name: otro, Op: fsnotify.Create})
	ev = waitForEvent(t, w, func(e Event) bool { return e.Kind == OpCreate && e.Rel == "proyecto-2" })
	if ev.Root != root {
		t.Errorf("evento root = %q, want %q", ev.Root, root)
	}
}

// TestReconciliacionDetectaActividadYPromueve: la reconciliación lenta cubre
// los dirs fríos (R11: detección diferida) y promueve al hot set.
func TestReconciliacionDetectaActividadYPromueve(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")

	w, err := New(Config{HotWindow: time.Hour, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// Dir frío (sin vigilancia aún): la reconciliación lo descubre y promueve.
	evs := w.Reconcile(time.Now())
	if len(evs) != 1 || evs[0].Kind != OpReconcile {
		t.Fatalf("eventos de reconciliación = %+v, want 1 OpReconcile", evs)
	}
	if len(w.HotSet()) != 1 {
		t.Fatalf("hot set = %v, want 1", w.HotSet())
	}
	// Segunda pasada sin actividad nueva: cero eventos nuevos (barato).
	if evs := w.Reconcile(time.Now()); len(evs) != 0 {
		t.Fatalf("reconciliación sin cambios produjo %+v, want 0", evs)
	}
	// Actividad nueva → evento (y promoción ya activa).
	f := filepath.Join(root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(f, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if evs := w.Reconcile(time.Now()); len(evs) != 1 {
		t.Fatalf("reconciliación con actividad nueva = %+v, want 1", evs)
	}
}

// TestDemocionDelHotSet: un objetivo frío (> hot_window sin actividad) sale
// del hot set; el root JAMÁS se demueve (descubre fuentes nuevas, D9).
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
	time.Sleep(250 * time.Millisecond) // > hot_window: el objetivo está frío
	w.Reconcile(time.Now())
	if got := w.HotSet(); len(got) != 0 {
		t.Fatalf("hot set tras democión = %v, want vacío (R11)", got)
	}
	// La actividad vuelve → re-promoción.
	f := filepath.Join(root, "slug-a", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(f, []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.Reconcile(time.Now())
	if len(w.HotSet()) != 1 {
		t.Fatalf("hot set tras re-promoción = %v, want 1", w.HotSet())
	}
}

// TestTargetsPorEstrategia: jsonl → subdirs (dirs de slug); sqlite → el root
// mismo (contiene el .db).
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

// TestSqliteSidecarsComoLatido: el mtime del -wal cuenta como actividad
// (O7: el WAL es el mejor latido; datos recientes pueden vivir SOLO en él).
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
		t.Fatalf("reconciliación con .db/-wal = %+v, want 1", evs)
	}
	// Sin sidecars no habría error: la actividad es del root mismo (st mtime).
}

// TestNOFILEPorPlataforma: POSIX reporta soft/hard y sube soft→hard (R3);
// Windows reporta N/A. La verificación obligatoria del runner macOS (§9.3,
// fixture de 1000 sesiones) queda marcada como pendiente de CI mac.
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
			t.Fatalf("Windows debe reportar N/A (RDCW no abre descriptor por archivo): %+v", st)
		}
	default:
		if st.Hard == 0 {
			t.Fatalf("POSIX debe reportar el hard limit (§2.5): %+v", st)
		}
		if st.Err != nil {
			t.Logf("RLIMIT_NOFILE no se pudo subir en este runner (R3 degradación explícita): %v", st.Err)
		}
	}
}

// TestProberNoFalla: el muestreo de procesos devuelve corroboración por
// harness (nivel GARANTIZADO, A2) sin error, aunque no haya procesos vivos.
func TestProberNoFalla(t *testing.T) {
	res, err := ProbeProcesses(context.Background(), []string{"claude-code", "opencode", "hermes"})
	if err != nil {
		t.Fatalf("muestreo de procesos: %v", err)
	}
	for _, h := range []string{"claude-code", "opencode", "hermes"} {
		hp, ok := res[h]
		if !ok {
			t.Fatalf("harness %s ausente del muestreo", h)
		}
		if hp.Harness != h {
			t.Errorf("harness = %q, want %q", hp.Harness, h)
		}
		if hp.Procs < 0 || hp.WithCWD < 0 || hp.WithCWD > hp.Procs {
			t.Errorf("muestreo incoherente: %+v", hp)
		}
		if hp.Procs > 0 && hp.WithCWD == 0 {
			// A2/R12: sin cwd legible la asociación por sesión no está
			// disponible — la corroboración por harness sigue garantizada.
			t.Logf("harness %s con %d procesos y cwd no disponible (A2: best-effort, doctor lo reporta)", h, hp.Procs)
		}
	}
}

// tocarArbol actualiza los mtimes de todos los .jsonl del árbol (actividad
// "ahora" para las aserciones de hot set, §2.5).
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

// TestWatcher1000SesionesRlimitHotSet (§9.3, C3/R3/§2.5, paso 6): fixture de
// 1000 sesiones (50 slugs × 20 sesiones) contra el límite de descriptores.
// Aserciones del diseño (§9.3):
//
//	(a) el arranque sube RLIMIT_NOFILE soft→hard (POSIX) O degrada
//	    explícitamente al hot set con warning — registrado, jamás silencio;
//	(b) CERO fallos EMFILE silenciosos: TODOS los objetivos quedan vigilados
//	    (un fsw.Add fallido saca al objetivo del hot set → el conteo lo
//	    detecta);
//	(c) el hot set promueve/demueve según actividad (reconciliación).
//
// Verificación OBLIGATORIA en el runner de macOS (kqueue abre descriptor por
// archivo; soft default 256): corre SIEMPRE en las 3 plataformas de CI.
func TestWatcher1000SesionesRlimitHotSet(t *testing.T) {
	if testing.Short() {
		t.Skip("fixture de 1000 sesiones omitido en -short")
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

	// (a) RLIMIT al arrancar: el watcher lo sube soft→hard o degrada con
	// warning REGISTRADO (el caller ve el estado exacto; doctor lo reporta).
	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatalf("watcher con 1000 sesiones: %v (R3: %s)", err, runtime.GOOS)
	}
	defer w.Close()
	st := w.NOFILE()
	t.Logf("RLIMIT_NOFILE (%s): soft=%d hard=%d raised=%v err=%v N/A=%v", runtime.GOOS, st.Soft, st.Hard, st.Raised, st.Err, st.N_A)
	switch runtime.GOOS {
	case "windows":
		if !st.N_A {
			t.Fatalf("Windows debe reportar N/A (RDCW no abre descriptor por archivo): %+v", st)
		}
	default:
		if st.Hard == 0 {
			t.Fatalf("RLIMIT_NOFILE sin hard limit registrado (§2.5): %+v", st)
		}
		if st.Hard < 1000 && st.Err == nil {
			// Hard < fuentes del fixture y SIN degradación explícita = el caso
			// que el diseño prohíbe (EMFILE silencioso esperable, R3).
			t.Fatalf("hard limit %d < 1000 fuentes sin degradación explícita al hot set (R3): %+v", st.Hard, st)
		}
	}

	// (b) reconciliación inicial: los 50 dirs de slug entran al hot set. Un
	// EMFILE silencioso (fsw.Add fallido en promote) dejaría objetivos fuera.
	evs := w.Reconcile(time.Now())
	if len(evs) != slugs {
		t.Fatalf("reconciliación = %d eventos, want %d (un por dir de slug)", len(evs), slugs)
	}
	hot := w.HotSet()
	if len(hot) != slugs {
		// R3: fallo silencioso de descriptores — el test FALLA con el dato.
		t.Fatalf("hot set = %d/%d dirs (falta %d): EMFILE silencioso o fallo de fsw.Add no reportado (R3/§2.5) — NO puede darse por verde", len(hot), slugs, slugs-len(hot))
	}

	// Eventos del FS sobre el árbol grande: append a una fuente → OpWrite.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	f := filepath.Join(hot[0], fmt.Sprintf("%08x-0000-4000-8000-%012x.jsonl", 1, 1))
	if st, err := os.Stat(f); err != nil || st.IsDir() {
		t.Fatalf("fuente de prueba ausente: %s (%v)", f, err)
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

	// (c) promoción/democión del hot set: ventana corta → la reconciliación
	// demueve los fríos; la actividad re-promueve (R11). El promote registra
	// el mtime de ACTIVIDAD: con ventana corta, tocar TODO el árbol primero
	// (si no, la misma pasada demueve lo de actividad vieja — comportamiento
	// correcto del diseño, §2.5). La ventana (1 s) debe cubrir la duración
	// del walk de Chtimes sobre 1000 archivos (~200 ms).
	w2, err := New(Config{HotWindow: time.Second, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatalf("watcher 2: %v", err)
	}
	defer w2.Close()
	tocarArbol(t, root)
	w2.Reconcile(time.Now())
	if got := len(w2.HotSet()); got != slugs {
		t.Fatalf("hot set inicial = %d, want %d", got, slugs)
	}
	time.Sleep(1500 * time.Millisecond) // > hot_window: fríos
	w2.Reconcile(time.Now())
	if got := len(w2.HotSet()); got != 0 {
		t.Fatalf("hot set tras democión = %d, want 0 (§2.5 c)", got)
	}
	if err := os.Chtimes(f, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if evs := w2.Reconcile(time.Now()); len(evs) == 0 {
		t.Fatal("reconciliación sin evento tras actividad nueva (promoción rota, R11)")
	}
	if got := len(w2.HotSet()); got != 1 {
		t.Fatalf("hot set tras re-promoción = %d, want 1 (§2.5 c)", got)
	}
}
