package cli

// Tests de `agentwatch status` (paso 5, §7): lectura readonly concurrente
// (D5), evaluación EN LECTURA C1 (stale vs daemon_not_running, con las dos
// distinciones), raíces con hijos anidados vs --all (X2/D6), ventana activa
// (A3), resumen, --json, camino caliente < 1 s (medición básica; el formal es
// el paso 6), camino frío con fixture real de opencode (A4/§13) y permisos de
// error (buffer inexistente, BD de versión futura).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentwatch/internal/config"
	"agentwatch/internal/harness/model"
	"agentwatch/internal/paths"
	"agentwatch/internal/store"
)

// tmpPathSet resuelve un PathSet sintético (los tests no tocan el datadir real).
func tmpPathSet(t *testing.T) paths.PathSet {
	t.Helper()
	dir := t.TempDir()
	return paths.PathSet{
		Datadir:    dir,
		ConfigDir:  filepath.Join(dir, "config"),
		Buffer:     filepath.Join(dir, "buffer.db"),
		HashKey:    filepath.Join(dir, "hash.key"),
		DaemonLock: filepath.Join(dir, "daemon.lock"),
		ManifestsD: filepath.Join(dir, "config", "manifests.d"),
	}
}

// writeBuffer construye un buffer de prueba con agents/samples/rollup.
func writeBuffer(t *testing.T, ps paths.PathSet, agents []store.AgentRow, samples []model.Sample) *store.Store {
	t.Helper()
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatalf("store writer: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.PersistCycle(context.Background(), agents, samples, nil, nil, nil, nil); err != nil {
		t.Fatalf("persist: %v", err)
	}
	return st
}

func agentRow(id, harness, parent string, lastSeen int64) store.AgentRow {
	return store.AgentRow{AgentID: id, Harness: harness, ProjectHash: "h" + strings.TrimPrefix(id, "a:root:"), ParentAgentID: parent, FirstSeen: lastSeen, LastSeen: lastSeen}
}

func sampleOf(id string, ts int64, estado model.Estado, reason string, tokens int64, attrs map[string]any) model.Sample {
	s := model.Sample{AgentID: id, Ts: ts, Estado: estado, Confidence: model.ConfidenceMeasured, Reason: reason}
	if tokens > 0 {
		tok := tokens
		s.Tokens = &tok
	}
	s.Attrs = attrs
	if s.Attrs == nil {
		s.Attrs = map[string]any{}
	}
	return s
}

// runStatusCaptured corre runStatus capturando stdout (el render). La lectura
// del pipe es CONCURRENTE: una salida grande llena el buffer del pipe y un
// write bloquearía si nadie leyera hasta el retorno (deadlock del test).
func runStatusCaptured(t *testing.T, ps paths.PathSet, cfg config.Config, opts StatusOptions) (int, *StatusView, string, string) {
	t.Helper()
	var errw bytes.Buffer
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- b
	}()
	exit, view, _ := runStatus(context.Background(), ps, cfg, opts, &errw)
	w.Close()
	os.Stdout = oldStdout
	out := string(<-read)
	r.Close()
	return exit, view, out, errw.String()
}

func defaultCfg() config.Config { return config.Defaults() }

// ---------------------------------------------------------------- C1 en lectura

func TestEvalEstadoInRead(t *testing.T) {
	now := int64(1_700_000_000_000)
	staleAfter := 15 * time.Minute
	fresh := now - 60_000 // hace 1 minuto (epoch ms)
	vieja := now - int64(2*time.Hour.Milliseconds())
	cases := []struct {
		name          string
		persisted     string
		persistedWhy  string
		sampleTS      int64
		daemonRunning bool
		wantEstado    string
		wantReason    string
	}{
		{"daemon vivo + muestra fresca → persistido", "OK", "actividad", fresh, true, "OK", "actividad"},
		{"lock vivo pero muestra vieja → stale", "OK", "actividad", vieja, true, "UNKNOWN", "stale"},
		{"PID muerto/lock huérfano → daemon_not_running (aunque la muestra sea fresca)", "OK", "actividad", fresh, false, "UNKNOWN", "daemon_not_running"},
		{"sin muestra → stale", "OK", "actividad", 0, true, "UNKNOWN", "stale"},
		{"UNKNOWN persistido fresco viaja (A1 honesto no se descarta)", "UNKNOWN", "schema_unverified", fresh, true, "UNKNOWN", "schema_unverified"},
		// Motivo específico preservado como secundario (unificación de
		// caminos): el motivo global de lectura no borra la causa persistida.
		{"daemon muerto + UNKNOWN persistido → compuesto", "UNKNOWN", "schema_drift", fresh, false, "UNKNOWN", "daemon_not_running + schema_drift"},
		{"stale + UNKNOWN persistido → compuesto", "UNKNOWN", "schema_unverified", vieja, true, "UNKNOWN", "stale + schema_unverified"},
		{"daemon muerto + motivo de OK persistido (no UNKNOWN) no se compone", "OK", "actividad", fresh, false, "UNKNOWN", "daemon_not_running"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotEstado, gotReason := evalEstadoInRead(c.persisted, c.persistedWhy, c.sampleTS, now, staleAfter, c.daemonRunning)
			if gotEstado != c.wantEstado || gotReason != c.wantReason {
				t.Fatalf("evalEstadoInRead = (%q, %q), want (%q, %q)", gotEstado, gotReason, c.wantEstado, c.wantReason)
			}
		})
	}
}

// TestStatusCaminoCalienteEstadosC1: las tres distinciones del C1 en el
// camino caliente con buffer y lock (helper por OS en lockhold_*.go):
// lock vivo + muestra fresca → OK preservado; lock vivo + muestra vieja →
// UNKNOWN stale; sin lock → UNKNOWN daemon_not_running (aunque fresca).
func TestStatusCaminoCalienteEstadosC1(t *testing.T) {
	now := time.Now()

	// CASO 1: lock VIVO + muestra fresca → estado persistido se conserva.
	ps1 := tmpPathSet(t)
	fresh := now.Add(-time.Minute).UnixMilli()
	writeBuffer(t, ps1,
		[]store.AgentRow{agentRow("a:root:s1", "opencode", "", fresh)},
		[]model.Sample{sampleOf("a:root:s1", fresh, model.EstadoOK, "actividad", 100, nil)})
	release := holdLockFile(t, ps1.DaemonLock)
	exit, view, _, _ := runStatusCaptured(t, ps1, defaultCfg(), StatusOptions{})
	release()
	if exit != 0 || len(view.Agents) != 1 || view.Agents[0].Estado != "OK" || view.Agents[0].Reason != "actividad" {
		t.Fatalf("lock vivo + muestra fresca: exit=%d agents=%+v (want OK/actividad preservados, C1)", exit, view.Agents)
	}

	// CASO 2: lock VIVO + muestra vieja → UNKNOWN stale (distinción stale).
	ps2 := tmpPathSet(t)
	vieja := now.Add(-2 * time.Hour).UnixMilli()
	writeBuffer(t, ps2,
		[]store.AgentRow{agentRow("a:root:s2", "opencode", "", vieja)},
		[]model.Sample{sampleOf("a:root:s2", vieja, model.EstadoOK, "actividad", 50, nil)})
	release2 := holdLockFile(t, ps2.DaemonLock)
	exit2, view2, _, _ := runStatusCaptured(t, ps2, defaultCfg(), StatusOptions{})
	release2()
	if exit2 != 3 {
		t.Fatalf("muestra vieja con lock vivo: exit=%d, want 3 (UNKNOWN persistente, §7)", exit2)
	}
	if view2.Agents[0].Estado != "UNKNOWN" || view2.Agents[0].Reason != "stale" {
		t.Fatalf("lock vivo + muestra vieja = (%s,%s), want (UNKNOWN, stale) — distinción stale (C1)", view2.Agents[0].Estado, view2.Agents[0].Reason)
	}
	// La historia en samples NO se reescribe (C1): la fila persistida sigue OK.
	ro, err := store.Open(ps2.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatalf("buffer no abrible tras la lectura: %v", err)
	}
	views, err := ro.LoadAgentViews(context.Background())
	ro.Close()
	if err != nil {
		t.Fatal(err)
	}
	if views[0].SampleEstado != "OK" {
		t.Fatalf("la historia en samples fue reescrita (C1): %s", views[0].SampleEstado)
	}

	// CASO 3: SIN lock (PID muerto/lock huérfano) → daemon_not_running aunque
	// la muestra sea fresca.
	ps3 := tmpPathSet(t)
	writeBuffer(t, ps3,
		[]store.AgentRow{agentRow("a:root:s3", "opencode", "", fresh)},
		[]model.Sample{sampleOf("a:root:s3", fresh, model.EstadoOK, "actividad", 7, nil)})
	exit3, view3, _, _ := runStatusCaptured(t, ps3, defaultCfg(), StatusOptions{})
	if exit3 != 3 || view3.Agents[0].Estado != "UNKNOWN" || view3.Agents[0].Reason != "daemon_not_running" {
		t.Fatalf("sin lock: exit=%d (%s,%s), want (UNKNOWN, daemon_not_running) — distinción daemon muerto (C1)", exit3, view3.Agents[0].Estado, view3.Agents[0].Reason)
	}
}

// TestStatusHijaUnknownExit3: una hija UNKNOWN (anidada bajo una raíz OK,
// dentro de la ventana y con daemon vivo) también dispara exit 3 (§7: UNKNOWN
// persistente) — anyUnknown recorre el árbol completo (X2/D6).
func TestStatusHijaUnknownExit3(t *testing.T) {
	now := time.Now()
	ms := now.UnixMilli()
	ps := tmpPathSet(t)
	root, child := "a:root:r1", "a:root:c1"
	writeBuffer(t, ps,
		[]store.AgentRow{
			agentRow(root, "opencode", "", ms),
			agentRow(child, "opencode", root, ms),
		},
		[]model.Sample{
			sampleOf(root, ms, model.EstadoOK, "actividad", 100, nil),
			sampleOf(child, ms, model.EstadoUnknown, "schema_drift", 20, nil),
		})
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	exit, view, _, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if exit != 3 {
		t.Fatalf("exit=%d, want 3 (hija UNKNOWN anidada es UNKNOWN persistente, §7)", exit)
	}
	if view.Summary.Agents != 1 || view.Summary.ByEstado["UNKNOWN"] != 1 {
		t.Fatalf("summary=%+v (want 1 raíz, UNKNOWN:1 contado de la hija, X2)", view.Summary)
	}
	var r *AgentStatus
	for _, a := range view.Agents {
		if a.AgentID == root {
			r = a
		}
	}
	if r == nil || r.Estado != "OK" || len(r.Children) != 1 || r.Children[0].Estado != "UNKNOWN" || r.Children[0].Reason != "schema_drift" {
		t.Fatalf("raíz=%+v (want OK con hija UNKNOWN/schema_drift anidada, D6)", r)
	}
	// El motivo específico preserva como secundario si el daemon muriera —
	// aquí el daemon vive, así que el UNKNOWN persistido viaja entero (A1).
	if !view.anyUnknown() {
		t.Fatal("anyUnknown no detectó la hija UNKNOWN del árbol (recorrido de Children)")
	}
}

// ---------------------------------------------------------------- D5: readonly concurrente

// TestStatusLecturaReadonlyConcurrente: la CLI lee mientras un escritor
// persiste ciclos (WAL, D5): sin SQLITE_BUSY ni bloqueo perceptible; el
// buffer NO se toca desde la lectura (la historia se conserva).
func TestStatusLecturaReadonlyConcurrente(t *testing.T) {
	ps := tmpPathSet(t)
	writer := writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:w1", "opencode", "", time.Now().UnixMilli())},
		[]model.Sample{sampleOf("a:root:w1", time.Now().UnixMilli(), model.EstadoOK, "actividad", 10, nil)})
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			i++
			s := sampleOf("a:root:w1", time.Now().UnixMilli(), model.EstadoOK, "actividad", int64(10+i), nil)
			if err := writer.PersistCycle(context.Background(), nil, []model.Sample{s}, nil, nil, nil, nil); err != nil {
				t.Errorf("escritor concurrente: %v", err)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	for i := 0; i < 5; i++ {
		exit, view, _, errw := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
		if exit != 0 || len(view.Agents) != 1 {
			t.Fatalf("lectura concurrente %d: exit=%d err=%q", i, exit, errw)
		}
	}
	close(stop)
	wg.Wait()
}

// ---------------------------------------------------------------- X2/A3

// TestStatusRaicesConHijosAnidados: "agentes" = SESIONES RAÍZ activas; las
// hijas (parent_agent_id poblado) se muestran ANIDADAS y NO inflan el conteo
// (X2/D6); --all muestra también lo fuera de ventana (incl. huérfanos).
func TestStatusRaicesConHijosAnidados(t *testing.T) {
	now := time.Now()
	ms := now.UnixMilli()
	ps := tmpPathSet(t)
	root := "a:root:r1"
	child := "a:root:child1"
	writeBuffer(t, ps,
		[]store.AgentRow{
			agentRow(root, "opencode", "", ms),
			agentRow(child, "opencode", root, ms),                                      // hija de r1 (D6)
			agentRow("a:root:orphan", "opencode", "a:root:gone", ms),                   // padre colgante → raíz
			agentRow("a:root:old", "opencode", "", now.Add(-72*time.Hour).UnixMilli()), // fuera de ventana
		},
		[]model.Sample{
			sampleOf(root, ms, model.EstadoOK, "actividad", 100, nil),
			sampleOf(child, ms, model.EstadoOK, "actividad", 20, nil),
			sampleOf("a:root:orphan", ms, model.EstadoOK, "actividad", 5, nil),
			sampleOf("a:root:old", now.Add(-72*time.Hour).UnixMilli(), model.EstadoOK, "actividad", 7, nil),
		})
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	// Default: la raíz activa + huérfano como raíz; old fuera de ventana.
	exit, view, table, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if exit != 0 {
		t.Fatalf("exit=%d (want 0 con lock vivo y muestras frescas)", exit)
	}
	if view.Summary.Agents != 2 {
		t.Fatalf("Summary.Agents=%d, want 2 (X2: raíces, sin inflar con la hija)", view.Summary.Agents)
	}
	var r1 *AgentStatus
	for _, a := range view.Agents {
		if a.AgentID == root {
			r1 = a
		}
		if a.AgentID == "a:root:old" {
			t.Fatal("el agente fuera de ventana no debe aparecer sin --all (A3)")
		}
	}
	if r1 == nil {
		t.Fatalf("la raíz r1 no está en la vista: %+v", view.Agents)
	}
	if len(r1.Children) != 1 || r1.Children[0].AgentID != child {
		t.Fatalf("hija no anidada bajo el padre (D6/X2): %+v", r1)
	}
	if !strings.Contains(table, "└─") {
		t.Fatalf("la tabla no anida visualmente la hija:\n%s", table)
	}
	for _, r := range view.Agents {
		if r.AgentID == "a:root:old" {
			t.Fatal("el agente fuera de ventana no debe aparecer sin --all (A3)")
		}
	}

	// --all: el viejo aparece (raíz, UNKNOWN stale por muestra vieja — C1)
	// y la hija sigue anidada.
	exit, view, _, _ = runStatusCaptured(t, ps, defaultCfg(), StatusOptions{All: true})
	if exit != 3 {
		t.Fatalf("exit --all=%d, want 3 (el viejo es UNKNOWN stale, C1/§7)", exit)
	}
	if view.Summary.Agents != 3 {
		t.Fatalf("Summary.Agents con --all=%d, want 3 (2 activas + old)", view.Summary.Agents)
	}
	var oldRow *AgentStatus
	for _, a := range view.Agents {
		if a.AgentID == "a:root:old" {
			oldRow = a
		}
	}
	if oldRow == nil {
		t.Fatal("--all no mostró el agente fuera de ventana (A3/X2)")
	}
	if oldRow.Estado != "UNKNOWN" || oldRow.Reason != "stale" {
		t.Fatalf("old con --all = (%s,%s), want (UNKNOWN, stale) — la evaluación en lectura aplica igual (C1)", oldRow.Estado, oldRow.Reason)
	}
}

// TestStatusVentanaActivaA3: el override --window acorta/estira la ventana
// (A3); default = 24 h.
func TestStatusVentanaActivaA3(t *testing.T) {
	now := time.Now()
	ps := tmpPathSet(t)
	oldMS := now.Add(-2 * time.Hour).UnixMilli()
	writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:old2h", "opencode", "", oldMS)},
		[]model.Sample{sampleOf("a:root:old2h", oldMS, model.EstadoOK, "actividad", 3, nil)})
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	// Ventana de 1 h: fuera.
	_, view, _, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{Window: time.Hour})
	if len(view.Agents) != 0 || view.Summary.Agents != 0 {
		t.Fatalf("agente de hace 2h visible con ventana 1h (A3): %+v", view.Agents)
	}
	// Ventana de 3 h: dentro.
	_, view, _, _ = runStatusCaptured(t, ps, defaultCfg(), StatusOptions{Window: 3 * time.Hour})
	if len(view.Agents) != 1 {
		t.Fatalf("agente de hace 2h NO visible con ventana 3h (A3): %+v", view.Agents)
	}
}

// ---------------------------------------------------------------- resumen / json

// TestStatusResumenYJSON: tokens/costo de la ventana salen del rollup (C5);
// el --json tiene la estructura del contrato.
func TestStatusResumenYJSON(t *testing.T) {
	now := time.Now()
	ms := now.UnixMilli()
	ps := tmpPathSet(t)
	st := writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:sj", "opencode", "", ms)},
		[]model.Sample{sampleOf("a:root:sj", ms, model.EstadoOK, "actividad", 100, map[string]any{"cost_usd": 0.25})})
	// Rollup de la ventana: tokens in/out + cost (deltas).
	bucket := ms - ms%3_600_000
	if err := st.PersistCycle(context.Background(), nil, nil, nil,
		[]store.RollupDelta{{BucketStart: bucket, AgentID: "a:root:sj", TokensIn: 70, TokensOut: 30, CostUSD: ptrFloat(0.25), MaxEstado: model.EstadoOK, Samples: 1}},
		nil, nil); err != nil {
		t.Fatalf("rollup: %v", err)
	}
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	exit, view, _, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if exit != 0 {
		t.Fatalf("exit=%d", exit)
	}
	if view.Summary.Tokens != 100 {
		t.Fatalf("Summary.Tokens=%d, want 100 (in+out del rollup de la ventana)", view.Summary.Tokens)
	}
	if !view.Summary.HasCost || view.Summary.Cost < 0.249 || view.Summary.Cost > 0.251 {
		t.Fatalf("Summary.Cost=%f HasCost=%v, want 0.25/true", view.Summary.Cost, view.Summary.HasCost)
	}
	if view.Summary.ByEstado["OK"] != 1 {
		t.Fatalf("ByEstado=%v, want OK:1", view.Summary.ByEstado)
	}

	// --json: estructura parseable con los campos del contrato.
	exit, _, js, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true})
	var parsed StatusView
	if err := json.Unmarshal([]byte(js), &parsed); err != nil {
		t.Fatalf("--json no parseable: %v\n%s", err, js)
	}
	if exit != 0 || parsed.Daemon.Running != true || len(parsed.Agents) != 1 {
		t.Fatalf("json daemon=%+v agents=%d", parsed.Daemon, len(parsed.Agents))
	}
	if parsed.Agents[0].Reason == "" {
		t.Fatal("agente sin motivo (§1.5: el estado sin motivo no es una muestra válida)")
	}
	if parsed.Summary.ByEstado == nil || parsed.Summary.ByEstado["OK"] != 1 {
		t.Fatalf("json ByEstado=%v", parsed.Summary.ByEstado)
	}
}

func ptrFloat(v float64) *float64 { return &v }

// ---------------------------------------------------------------- < 1 s (medición básica)

// TestStatusCaminoCalienteSubSegundo: con buffer lleno (200 agentes × 5
// muestras) la lectura es < 1 s (§13 camino caliente; medición básica — el
// test formal del presupuesto es el paso 6, resbudget).
func TestStatusCaminoCalienteSubSegundo(t *testing.T) {
	if testing.Short() {
		t.Skip("medición de rendimiento omitida en -short")
	}
	now := time.Now()
	ms := now.UnixMilli()
	ps := tmpPathSet(t)
	var agents []store.AgentRow
	var samples []model.Sample
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("a:root:perf%03d", i)
		agents = append(agents, agentRow(id, "opencode", "", ms))
		for j := 0; j < 5; j++ {
			samples = append(samples, sampleOf(id, ms-int64(j)*1000, model.EstadoOK, "actividad", int64(100+i), nil))
		}
	}
	writeBuffer(t, ps, agents, samples)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	start := time.Now()
	exit, view, _, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	elapsed := time.Since(start)
	if exit != 0 || len(view.Agents) != 200 {
		t.Fatalf("exit=%d agents=%d", exit, len(view.Agents))
	}
	if elapsed > time.Second {
		t.Fatalf("camino caliente tardó %s (> 1 s, criterio §13)", elapsed)
	}
	t.Logf("camino caliente con 200 agentes × 5 muestras: %s", elapsed)
}

// ---------------------------------------------------------------- permisos de error

// TestStatusBufferInexistente: sin buffer y sin datos de harnesses → mensaje
// claro (nunca stacktrace) + exit 3 (no instalado).
func TestStatusBufferInexistente(t *testing.T) {
	ps := tmpPathSet(t)
	// HOME sintético VACÍO: ningún harness con datos (D3).
	home := filepath.Join(ps.Datadir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	setTestHome(t, home)
	exit, _, out, errw := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if exit != 3 {
		t.Fatalf("exit=%d, want 3 (no instalado, §7)", exit)
	}
	if !strings.Contains(out+errw, "no hay buffer") || !strings.Contains(out+errw, "agentwatch watch") {
		t.Fatalf("sin el mensaje claro de permisos: out=%q err=%q", out, errw)
	}
	if fileExists(ps.Buffer) {
		t.Fatal("el camino frío NO debe crear el buffer (prohibido escribir desde status)")
	}
}

// TestStatusBufferVersionFutura: buffer de una versión futura → el mensaje
// claro del store (§5), jamás un stacktrace.
func TestStatusBufferVersionFutura(t *testing.T) {
	ps := tmpPathSet(t)
	writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:v", "opencode", "", time.Now().UnixMilli())},
		[]model.Sample{sampleOf("a:root:v", time.Now().UnixMilli(), model.EstadoOK, "actividad", 1, nil)})
	// Corromper la versión ANTES de leer (simula BD de versión futura).
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta("schema_version", "9.9.9"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	_, _, rerr := runStatus(context.Background(), ps, defaultCfg(), StatusOptions{}, io.Discard)
	if rerr == nil {
		t.Fatal("status sobre buffer de versión futura NO falló")
	}
	if !strings.Contains(rerr.Error(), "schema_version desajustado") {
		t.Fatalf("sin el mensaje claro del store (§5): %v", rerr)
	}
}

// setTestHome redirige el home para la resolución de manifiestos (env
// sintética §9.3): HOME + USERPROFILE (paths.homeOf prueba HOME primero).
func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", "") // no dominar la resolución (D1)
}

// ---------------------------------------------------------------- camino frío (A4)

// TestStatusCaminoFrioFixtureOpenCode: sin buffer/daemon → barrido one-shot
// con aviso, UNKNOWN daemon_not_running + lo que el barrido encuentra; los
// hijos anidan bajo su padre (doble mundo/h2: parent_id D6) y NADA se
// escribe (ni buffer, ni cursors).
func TestStatusCaminoFrioFixtureOpenCode(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	// Instalar el fixture REAL-shape del host (doble mundo v1/v2, O3/R14).
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "doble-mundo")
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(src, "opencode.db"+suf))
		if err != nil {
			t.Fatalf("fixture doble-mundo no instalable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dst, "opencode.db"+suf), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Sin lock: el daemon NO corre → todo UNKNOWN daemon_not_running (C1).
	exit, view, out, errw := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if exit != 3 {
		t.Fatalf("exit=%d, want 3 (todo el camino frío es UNKNOWN, C1)", exit)
	}
	if !strings.Contains(errw, "camino frío") {
		t.Fatalf("sin el aviso explícito del camino frío (A4): %q", errw)
	}
	if view.Daemon.Running {
		t.Fatal("Daemon.Running=true sin lock (C1)")
	}
	if len(view.Agents) == 0 {
		t.Fatal("el barrido frío no encontró agentes (fixture real-shape instalado)")
	}
	for _, a := range view.Agents {
		if a.Estado != "UNKNOWN" || !strings.Contains(a.Reason, "daemon_not_running") {
			t.Fatalf("agente %s = (%s,%s), want UNKNOWN daemon_not_running (C1)", a.AgentID, a.Estado, a.Reason)
		}
	}
	// Hijos anidados bajo su padre (D6/X2) si el fixture trae parent_id.
	totalChildren := 0
	for _, r := range view.Agents {
		totalChildren += len(r.Children)
	}
	t.Logf("camino frío: %d raíces, %d hijos anidados", len(view.Agents), totalChildren)
	// La salida no infla el conteo con subagentes (X2).
	if view.Summary.Agents != len(view.Agents) {
		t.Fatalf("Summary.Agents=%d vs raíces=%d (X2)", view.Summary.Agents, len(view.Agents))
	}
	// NADA se escribe: ni buffer, ni cursors (estado en memoria).
	if fileExists(ps.Buffer) {
		t.Fatal("el camino frío creó buffer.db — PROHIBIDO (solo lectura desde status)")
	}
	if fileExists(filepath.Join(ps.Datadir, "parser_state.json")) {
		t.Fatal("el camino frío persistió estado de dedup — solo memoria (A4)")
	}
	if !strings.Contains(out, "UNKNOWN") {
		t.Fatalf("la tabla no muestra los UNKNOWN del contrato:\n%s", out)
	}
}

// TestStatusCaminoFrioSinNada: sin fixture tampoco → mensaje claro (ya
// cubierto en TestStatusBufferInexistente); aquí se verifica que un buffer
// ABSENT con datos parciales del fixture responde con lo que encuentra.
func TestStatusCaminoFrioSchemaUnverifiedClaudeCode(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	// claude-code documental: un transcript del fixture h2-subagents en
	// ~/.claude/projects/<slug>/ — schema_unverified honesto (ORD).
	proj := filepath.Join(home, ".claude", "projects", "doc-proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc", "h2-subagents", "c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a.jsonl"))
	if err != nil {
		t.Fatalf("fixture claude-code no instalable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a.jsonl"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, view, _, errw := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if !strings.Contains(errw, "camino frío") {
		t.Fatalf("sin aviso del camino frío: %q", errw)
	}
	found := false
	for _, a := range view.Agents {
		if a.Harness == "claude-code" {
			found = true
			if !strings.Contains(a.Reason, "schema_unverified") {
				t.Fatalf("claude-code sin schema_unverified en el motivo (ORD/A1): %s", a.Reason)
			}
		}
	}
	if !found {
		t.Fatalf("claude-code no apareció en el camino frío: %+v", view.Agents)
	}
	if fileExists(ps.Buffer) {
		t.Fatal("el camino frío creó buffer.db (prohibido)")
	}
}
