package cli

// Tests del `mirlum status --live` (v1.6, punto 4 del encargo):
//
//   - delta en pipe (req 4/aceptación): dos ciclos idénticos → 0 líneas;
//     un cambio de estado → exactamente 1 línea; con --json, JSONL.
//   - test de REPOSO (aceptación): sin cambios, el lector no dispara nada —
//     el -wal no crece, no hay muestras nuevas ni archivos nuevos en el
//     datadir (el --live es lector puro; no toca el lock del daemon).
//   - WAL ACOTADO (aceptación): con el "daemon" escribiendo durante minutos
//     simulados (N ciclos) y la vista leyendo por ciclo, el -wal queda
//     acotado y los checkpoints PASSIVE del escritor no se bloquean (req 7:
//     abrir/leer/cerrar por ciclo).
//   - Ctrl+C deja la terminal UTILIZABLE (aceptación): las secuencias de
//     entrada/restauración de la pantalla alterna; el modo de consola de
//     Windows se prueba en live_test_windows.go.
//   - encadenamiento sin arrastre (aceptación): ciclo → espera → ciclo,
//     jamás lectores en paralelo.
//   - salud del daemon en cada ciclo (req 6): el daemon que cae entre
//     refrescos se anuncia en el ciclo siguiente; lectura fallida → los
//     últimos datos se REDIBUJAN con el aviso (y su edad) encima.
//   - --interval: default 2 s / mínimo 500 ms recalco con aviso.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/store"
)

// agenteDe prueba y su fila (helpers de status_test.go: tmpPathSet,
// writeBuffer, agentRow, sampleOf, relojFalso, holdLockFile).

var liveAgente = "a:root:one"

func liveAgents(ts int64) []store.AgentRow {
	return []store.AgentRow{agentRow(liveAgente, "claude-code", "", ts)}
}

// ---------------------------------------------------------------- intervalo

func TestLiveResolverInterval(t *testing.T) {
	var errb bytes.Buffer
	ck := func(raw string) (time.Duration, string) {
		errb.Reset()
		d, _ := resolverInterval(raw, &errb)
		return d, errb.String()
	}
	if d, aviso := ck(""); d != liveIntervalDefault || aviso != "" {
		t.Fatalf("default: %v aviso %q, want 2s sin aviso", d, aviso)
	}
	if d, aviso := ck("3s"); d != 3*time.Second || aviso != "" {
		t.Fatalf("3s: %v aviso %q, want 3s sin aviso", d, aviso)
	}
	if d, aviso := ck("500ms"); d != liveIntervalMin || aviso != "" {
		t.Fatalf("500ms: %v aviso %q, want 500ms sin aviso", d, aviso)
	}
	d, aviso := ck("100ms")
	if d != liveIntervalMin {
		t.Fatalf("100ms: %v, want recalco a 500ms", d)
	}
	if !strings.Contains(aviso, "500ms") || !strings.Contains(aviso, "aviso") {
		t.Fatalf("100ms sin aviso de recalco: %q", aviso)
	}
	if _, err := resolverInterval("no-es-duracion", &errb); err == nil {
		t.Fatal("duración inválida aceptada")
	}
	if _, err := resolverInterval("-2s", &errb); err == nil {
		t.Fatal("duración negativa aceptada")
	}
}

// ---------------------------------------------------------------- delta pipe

// Aceptación "una línea por cambio en pipe": dos estados idénticos
// consecutivos → cero líneas nuevas; un cambio de estado → exactamente 1.
func TestLivePipeDeltaUnaLineaPorCambio(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock) // el "daemon" vivo (C2)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}

	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var out, errb bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: &out, errw: &errb, now: ck.Now,
	}

	// Ciclo 1: baseline (no emite — establece la referencia).
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	// Ciclo 2 idéntico (dos estados iguales consecutivos): 0 líneas nuevas.
	ck.t = ck.t.Add(2 * time.Second)
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("ciclos idénticos emitieron %d bytes (want 0): %q", out.Len(), out.String())
	}
	if errb.Len() != 0 {
		t.Fatalf("avisos inesperados: %q", errb.String())
	}

	// El "daemon" persiste un cambio de estado: OK → WARNING.
	ts3 := ck.t.Add(-time.Minute).UnixMilli()
	if err := wr.PersistCycle(ctx, liveAgents(ts3),
		[]model.Sample{sampleOf(liveAgente, ts3, model.EstadoWarning, "sin procesos vivos", 100, nil)},
		nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	ck.t = ck.t.Add(2 * time.Second)
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	lines := nonEmptyLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("un cambio de estado emitió %d líneas (want 1): %q", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "pasó a WARNING") {
		t.Fatalf("la línea no reporta la transición: %q", lines[0])
	}

	// Ciclo 4 sin cambios: cero líneas nuevas (no por tick).
	n := out.Len()
	ck.t = ck.t.Add(2 * time.Second)
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	if out.Len() != n {
		t.Fatalf("ciclo sin cambios emitió líneas nuevas: %q", out.String()[n:])
	}
}

// La misma mecánica con --json: un objeto JSON por cambio (JSONL).
func TestLivePipeDeltaJSONL(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var out bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck, JSON: true},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: &out, errw: io.Discard, now: ck.Now,
	}
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("el baseline emitió líneas: %q", out.String())
	}
	ts := ck.t.Add(-time.Minute).UnixMilli()
	if err := wr.PersistCycle(ctx, liveAgents(ts),
		[]model.Sample{sampleOf(liveAgente, ts, model.EstadoCritical, "presupuesto agotado", 100, nil)},
		nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	ck.t = ck.t.Add(2 * time.Second)
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	lines := nonEmptyLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("want 1 línea JSON, hay %d: %q", len(lines), out.String())
	}
	var e eventoVivo
	if err := json.Unmarshal([]byte(lines[0]), &e); err != nil {
		t.Fatalf("la línea no es un objeto JSON: %v — %q", err, lines[0])
	}
	if e.De != string(model.EstadoOK) || e.A != string(model.EstadoCritical) || e.AgenteID != liveAgente {
		t.Fatalf("JSON del delta incompleto: %+v", e)
	}
	if e.Motivo != "presupuesto agotado" || e.Tipo != "estado" || e.AtMS == 0 {
		t.Fatalf("JSON del delta sin motivo/ts/tipo: %+v", e)
	}
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// ---------------------------------------------------------------- reposo

// Aceptación "test de reposo": con la vista abierta y SIN cambios, nadie
// hace trabajo adicional — el lector ro no dispara escaneos ni escribe: el
// -wal del buffer queda IGUAL, no hay muestras nuevas y no aparecen archivos
// nuevos en el datadir (el latido del buffer como métrica).
func TestLiveReposoSinTrabajoExtra(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	snapshot := func() (wal int64, raw int, files []string) {
		if st, err := os.Stat(ps.Buffer + "-wal"); err == nil {
			wal = st.Size()
		}
		raw, err := wr.CountRawSamples(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ents, err := os.ReadDir(ps.Datadir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			files = append(files, e.Name())
		}
		return wal, raw, files
	}

	var out bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: &out, errw: io.Discard, now: ck.Now,
	}
	espera := func(d time.Duration) error { ck.t = ck.t.Add(d); return nil }
	wal0, raw0, files0 := snapshot()
	exit, _, err := correrLive(ctx, lv, espera, 5)
	if err != nil || exit != 0 {
		t.Fatalf("correrLive: exit %d err %v", exit, err)
	}
	wal1, raw1, files1 := snapshot()

	if wal1 != wal0 {
		t.Fatalf("el -wal creció en reposo: %d → %d bytes (el lector ro no debe escribir)", wal0, wal1)
	}
	if raw1 != raw0 {
		t.Fatalf("el conteo de muestras cambió en reposo: %d → %d (la vista no dispara escaneos)", raw0, raw1)
	}
	if fmt.Sprint(files0) != fmt.Sprint(files1) {
		t.Fatalf("aparecieron archivos nuevos en el datadir: %v → %v", files0, files1)
	}
	if out.Len() != 0 {
		t.Fatalf("en reposo el modo delta emitió líneas: %q", out.String())
	}
}

// ---------------------------------------------------------------- WAL acotado

// Aceptación "WAL acotado": con la vista corriendo y el daemon escribiendo
// durante varios minutos SIMULADOS (80 ciclos de escritura con attrs ~7 KB,
// como las reales), el -wal permanece acotado: los lectores ro se cierran
// POR CICLO (req 7) y no bloquean el checkpoint 60 s del daemon.
func TestLiveWALAcotadoConEscritorActivo(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var out bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: &out, errw: io.Discard, now: ck.Now,
	}
	// Cada "minuto" simulado: el daemon escribe una muestra con actividad y
	// la vista corre su ciclo (abre/lee/cierra). Reloj de la vista avanza.
	minuto := func(i int) {
		ts := base.Add(time.Duration(i) * time.Minute).UnixMilli()
		attrs := map[string]any{"payload": strings.Repeat("x", 7000)}
		if err := wr.PersistCycle(ctx, liveAgents(ts),
			[]model.Sample{sampleOf(liveAgente, ts, model.EstadoOK, "actividad", int64(100+i), attrs)},
			nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		ck.t = ck.t.Add(time.Minute)
		if err := lv.ciclo(ctx); err != nil {
			t.Fatal(err)
		}
	}

	wal := func() int64 {
		st, err := os.Stat(ps.Buffer + "-wal")
		if err != nil {
			return 0
		}
		return st.Size()
	}
	for i := 1; i <= 40; i++ {
		minuto(i)
	}
	// El checkpoint 60 s del daemon (checkpoint PASSIVE del §5) con el
	// lector ro recurrente por el medio: NUNCA debe quedar bloqueado.
	if err := wr.CheckpointWAL(ctx); err != nil {
		t.Fatalf("el checkpoint del daemon quedó bloqueado por los lectores del --live: %v", err)
	}
	medio := wal()
	for i := 41; i <= 80; i++ {
		minuto(i)
	}
	final := wal()
	if lv.prev == nil {
		t.Fatal("la vista no produjo ninguna lectura")
	}
	if final > 4*1024*1024 {
		t.Fatalf("el -wal quedó sin acotar tras %d minutos: %d bytes (> 4 MB, tope de autocheckpoint)", 80, final)
	}
	if final > medio+1024*1024 {
		t.Fatalf("el -wal crece linealmente con N: tras el checkpoint %d, al final %d (escritura simulada total ≈ 560 KB)", medio, final)
	}
}

// ---------------------------------------------------------------- arrastre

// Aceptación "el ciclo de vista < --interval / sin muerte por arrastre": el
// bucle es ciclo → espera → ciclo (un ciclo nuevo jamás arranca antes de que
// el anterior termine) y cada espera recibe EXACTAMENTE el --interval —
// jamás se acumulan lectores en paralelo (un ciclo lento se ENCADENA).
func TestLiveCicloSecuencialSinArrastre(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var esperas []time.Duration
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: io.Discard, errw: io.Discard, now: ck.Now,
	}
	wait := func(d time.Duration) error {
		esperas = append(esperas, d)
		return errInterrumpido // termina el bucle tras el 1er ciclo
	}
	if _, _, err := correrLive(ctx, lv, wait, 0); err != nil {
		t.Fatal(err)
	}
	if len(esperas) != 1 {
		t.Fatalf("want 1 espera para 1 ciclo, hay %d", len(esperas))
	}
	if esperas[0] != lv.interval {
		t.Fatalf("la espera recibió %v, want el --interval %v", esperas[0], lv.interval)
	}

	// Bucle más largo: 4 ciclos → 3 esperas, TODAS con el intervalo; y el
	// reloj de la vista avanza dentro de cada ciclo (ciclos encadenados, no
	// solapados: cada ciclo arranca solo cuando el anterior terminó).
	esperas = nil
	wait = func(d time.Duration) error {
		esperas = append(esperas, d)
		if len(esperas) >= 3 {
			return errInterrumpido
		}
		return nil
	}
	exit, _, err := correrLive(ctx, lv, wait, 0)
	if err != nil || exit != 0 {
		t.Fatalf("salida por señal: exit %d err %v (want 0/nil)", exit, err)
	}
	if len(esperas) != 3 {
		t.Fatalf("want 3 esperas para 4 ciclos, hay %d", len(esperas))
	}
	for _, d := range esperas {
		if d != lv.interval {
			t.Fatalf("una espera recibió %v (want %v): el intervalo se desdibujó", d, lv.interval)
		}
	}
}

// ---------------------------------------------------------------- terminal

// Secuencias de la pantalla alterna (req 3): entrar, refrescar con
// cursor-home (JAMÁS limpieza de pantalla entera) y restaurar al salir.
func TestLiveTerminalSecuencias(t *testing.T) {
	var buf bytes.Buffer
	s := &liveScreen{out: &buf, tty: true}
	s.enter()
	s.home()
	// El frame del --live termina con clear-below (así lo escribe
	// renderFrame): solo desde el cursor hacia abajo, jamás la pantalla.
	s.escribir("frame de prueba\n" + seqClearBelow)
	s.restore()

	out := buf.String()
	if !strings.HasPrefix(out, seqAltEnter+seqCursorHide) {
		t.Fatalf("la entrada no activa pantalla alterna+cursor oculto: %q", out)
	}
	if !strings.Contains(out, seqCursorHome) {
		t.Fatalf("el refresco no mueve el cursor al inicio: %q", out)
	}
	if !strings.Contains(out, seqClearBelow) {
		t.Fatalf("el refresco no borra solo desde el cursor: %q", out)
	}
	if strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b[3J") {
		t.Error("se detectó limpieza de pantalla entera (prohibida, req 3)")
	}
	if !strings.HasSuffix(out, seqCursorShow+seqAltExit) {
		t.Fatalf("la salida no restaura cursor visible + buffer primario: %q", out)
	}
}

// Aceptación "Ctrl+C deja la terminal utilizable": la salida por señal
// (errInterrumpido) pasa por el MISMO camino de restauración — pantalla
// alterna activada al entrar y desactivada al final de TODAS las rutas.
// (El modo de consola de Windows: live_test_windows.go; POSIX: secuencias.)
func TestLiveCtrlCRestauraTerminal(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var buf bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: io.Discard, errw: io.Discard, now: ck.Now,
		screen: &liveScreen{out: &buf, tty: true},
	}
	esperas := 0
	wait := func(time.Duration) error {
		esperas++
		if esperas >= 3 {
			return errInterrumpido // el "Ctrl+C" del test
		}
		return nil
	}
	exit, _, err := correrLive(ctx, lv, wait, 0)
	if err != nil || exit != 0 {
		t.Fatalf("Ctrl+C → exit %d err %v, want salida limpia 0/nil", exit, err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, seqAltEnter+seqCursorHide) {
		t.Fatalf("no se entró a la pantalla alterna: %q", out)
	}
	if !strings.HasSuffix(out, seqCursorShow+seqAltExit) {
		t.Fatalf("tras Ctrl+C la terminal NO quedó restaurada: %q", out)
	}
	if esperas != 3 {
		t.Fatalf("want 3 esperas, hay %d", esperas)
	}
}

// ---------------------------------------------------------------- frame

// El frame (req 3/5/6): cabecera con la salud del daemon (TextoCabecera del
// punto 1), filas cambiadas resaltadas SOLO con color, registro de eventos
// (más reciente arriba) y edad de los datos.
func TestLiveFrameResaltaCambiosYEventos(t *testing.T) {
	ctx := context.Background()
	colorOn = true // mecánica única del punto 2 (así la testean también en color_test.go)
	t.Cleanup(func() { colorOn = false })

	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var buf bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: io.Discard, errw: io.Discard, now: ck.Now,
		screen: &liveScreen{out: &buf, tty: true},
	}
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	frame1 := buf.String()
	if !strings.Contains(frame1, "mirlum status --live") {
		t.Fatalf("sin título del --live: %q", frame1)
	}
	// El holder del fixture escribe su PID PROPIO (Encargo 6: la validación
	// de identidad del poseedor exige un PID vivo coherente con el lock).
	if !strings.Contains(frame1, "daemon: vivo (PID ") {
		t.Fatalf("la cabecera no lleva la salud del daemon (TextoCabecera): %q", frame1)
	}
	if strings.Contains(frame1, "eventos:") {
		t.Fatalf("registro de eventos con vista recién abierta: %q", frame1)
	}
	buf.Reset()

	// Cambio de estado → el frame resalta la fila (bold con color) y agrega
	// el evento más reciente arriba.
	ts := ck.t.Add(-time.Minute).UnixMilli()
	if err := wr.PersistCycle(ctx, liveAgents(ts),
		[]model.Sample{sampleOf(liveAgente, ts, model.EstadoWarning, "sin procesos vivos", 100, nil)},
		nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	ck.t = ck.t.Add(2 * time.Second)
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	frame2 := buf.String()
	if !strings.Contains(frame2, ansiBold) {
		t.Error("la fila cambiada no quedó resaltada (ansiBold) con color activo")
	}
	if !strings.Contains(frame2, "pasó a "+ansiYellow+"WARNING") {
		t.Fatalf("sin evento de la transición: %q", frame2)
	}
	if !strings.Contains(frame2, "datos de hace 0s") {
		t.Fatalf("sin edad de los datos en el pie: %q", frame2)
	}
	if strings.Contains(frame2, "\x1b[2J") {
		t.Error("el frame limpia la pantalla entera (prohibido)")
	}
}

// req 6: el daemon que cae ENTRE refrescos se anuncia en el ciclo siguiente
// (sondeo fresco por ciclo) y todos los estados pasan a daemon_not_running.
func TestLiveDaemonCaeEntreCiclos(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var buf bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: io.Discard, errw: io.Discard, now: ck.Now,
		screen: &liveScreen{out: &buf, tty: true},
	}
	release := holdLockFile(t, ps.DaemonLock)
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "daemon: vivo") {
		t.Fatalf("el daemon vivo no se anuncia: %q", buf.String())
	}
	buf.Reset()

	release() // el daemon "cae": lock liberado, PID del holder muerto
	ck.t = ck.t.Add(2 * time.Second)
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	frame := buf.String()
	if !strings.Contains(frame, "no corriendo") {
		t.Fatalf("la caída del daemon no aparece en el ciclo siguiente: %q", frame)
	}
	if !strings.Contains(frame, "el daemon pasó a") {
		t.Fatalf("la caída no entró al registro de eventos: %q", frame)
	}
	if !strings.Contains(frame, "daemon_not_running") {
		t.Fatalf("los estados no pasaron a daemon_not_running (C1): %q", frame)
	}
}

// req 6 (edad de los datos) — conducta FIJADA (decisión documentada en
// DESIGN.md): si la lectura falla el --live NO muere; el frame REDIBUJA los
// últimos datos (la tabla del último refresco exitoso) con el aviso — y su
// edad — ENCIMA de la tabla.
func TestLiveLecturaFallidaMantieneDatos(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var buf, errb bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: io.Discard, errw: &errb, now: ck.Now,
		screen: &liveScreen{out: &buf, tty: true},
	}
	if err := lv.ciclo(ctx); err != nil {
		t.Fatal(err)
	}
	buf.Reset() // el frame del ciclo siguiente se aserta SOLO (falla de lectura)
	ck.t = ck.t.Add(2 * time.Second)
	// Windows mantiene el buffer abierto mientras el escritor vive (como el
	// daemon real): se cierra para poder borrar el archivo.
	_ = wr.Close() // la limpieza de writeBuffer cierra de nuevo (idempotente)
	if err := os.Remove(ps.Buffer); err != nil {
		t.Fatal(err)
	}
	if err := lv.ciclo(ctx); err != nil {
		t.Fatalf("una lectura fallida no debe matar la vista: %v", err)
	}
	frame := buf.String()
	if !strings.Contains(frame, "lectura del buffer falló") {
		t.Fatalf("sin aviso de lectura fallida: %q", frame)
	}
	if !strings.Contains(frame, "de hace 2s") {
		t.Fatalf("sin edad de los datos vigentes: %q", frame)
	}
	if !strings.Contains(frame, "daemon: vivo") {
		t.Fatalf("la salud del daemon debe seguir reportándose: %q", frame)
	}
	// Conducta fijada: los datos del último refresco exitoso SIGUEN en
	// pantalla (resumen + fila del agente), con el aviso ENCIMA de la tabla.
	if !strings.Contains(frame, "1 agentes (raíz)") {
		t.Fatalf("el resumen de los últimos datos no se redibujó: %q", frame)
	}
	if !strings.Contains(frame, "claude-code") {
		t.Fatalf("la fila del agente de los últimos datos no se redibujó: %q", frame)
	}
	if i, j := strings.Index(frame, "aviso: lectura del buffer falló"), strings.Index(frame, "claude-code"); i < 0 || j < 0 || i > j {
		t.Fatalf("el aviso no va encima de la tabla redibujada (aviso@%d, tabla@%d): %q", i, j, frame)
	}
	if !strings.HasSuffix(strings.TrimSpace(frame), strings.TrimSpace(seqClearBelow)) {
		t.Fatalf("el frame no termina en clear-below: %q", frame)
	}
}

// req 6 + cabecera (primer ciclo fallido): si la PRIMERA lectura falla, la
// cabecera NO imprime el sondeo cero — "no corriendo (sin archivo de lock)" —
// sino el diagnóstico REAL del sondeo del mismo ciclo ("vivo").
func TestLivePrimerCicloFallidoCabeceraFresca(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &relojFalso{t: base}
	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgente, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var buf bytes.Buffer
	lv := &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: io.Discard, errw: io.Discard, now: ck.Now,
		screen: &liveScreen{out: &buf, tty: true},
	}
	// La PRIMERA lectura falla (buffer ausente) PERO el sondeo del lock del
	// MISMO ciclo es concluyente: "vivo (PID 999999)".
	_ = wr.Close() // la limpieza de writeBuffer cierra de nuevo (idempotente)
	if err := os.Remove(ps.Buffer); err != nil {
		t.Fatal(err)
	}
	if err := lv.ciclo(ctx); err != nil {
		t.Fatalf("una lectura fallida no debe matar la vista: %v", err)
	}
	frame := buf.String()
	if strings.Contains(frame, "sin archivo de lock") {
		t.Fatalf("la cabecera imprimió el sondeo cero en el primer ciclo fallido: %q", frame)
	}
	if !strings.Contains(frame, "daemon: vivo") {
		t.Fatalf("la cabecera no refleja el sondeo concluyente del ciclo: %q", frame)
	}
	if !strings.Contains(frame, "sin datos en pantalla aún") {
		t.Fatalf("sin aviso de que aún no hay datos: %q", frame)
	}
	if !strings.Contains(frame, "(sin datos aún · Ctrl+C para salir)") {
		t.Fatalf("pie incorrecto sin datos previos: %q", frame)
	}
}

// ---------------------------------------------------------------- arranque

// El --live es LECTOR puro: sin buffer NO dispara el barrido frío del
// one-shot — error claro pidiendo `mirlum watch` y NADA escrito.
func TestLiveSinBufferNoEscanear(t *testing.T) {
	ps := tmpPathSet(t) // sin buffer, sin nada
	_, _, err := runStatusLive(context.Background(), ps, defaultCfg(), StatusOptions{}, 2*time.Second, os.Stdout, io.Discard)
	if err == nil {
		t.Fatal("sin buffer el --live debe fallar con mensaje claro")
	}
	if !strings.Contains(err.Error(), "mirlum watch") {
		t.Fatalf("el error no sugiere arrancar el daemon: %v", err)
	}
	if _, serr := os.Stat(ps.Buffer); serr == nil {
		t.Fatal("el --live creó el buffer (jamás escribe, req 8)")
	}
}
