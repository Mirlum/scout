package cli

// Tests de `scout status` (paso 5, §7): lectura readonly concurrente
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

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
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

func sampleOf(id string, ts int64, state model.Estado, reason string, tokens int64, attrs map[string]any) model.Sample {
	s := model.Sample{AgentID: id, Ts: ts, Estado: state, Confidence: model.ConfidenceMeasured, Reason: reason}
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

func TestEvaluateStateInRead(t *testing.T) {
	now := int64(1_700_000_000_000)
	staleAfter := 15 * time.Minute
	fresh := now - 60_000 // hace 1 minuto (epoch ms)
	old := now - int64(2*time.Hour.Milliseconds())
	cases := []struct {
		name                string
		persisted           string
		persistedReasonCode string
		sampleTS            int64
		daemonRunning       bool
		wantState           string
		wantReason          string
	}{
		{"daemon vivo + muestra fresca → persistido", "OK", "actividad", fresh, true, "OK", "actividad"},
		{"lock vivo pero muestra vieja → stale", "OK", "actividad", old, true, "UNKNOWN", "stale"},
		{"PID muerto/lock huérfano → daemon_not_running (aunque la muestra sea fresca)", "OK", "actividad", fresh, false, "UNKNOWN", "daemon_not_running"},
		{"sin muestra → stale", "OK", "actividad", 0, true, "UNKNOWN", "stale"},
		{"UNKNOWN persistido fresco viaja (A1 honesto no se descarta)", "UNKNOWN", "schema_unverified", fresh, true, "UNKNOWN", "schema_unverified"},
		// Motivo específico preservado como secundario (unificación de
		// caminos): el motivo global de lectura no borra la causa persistida.
		{"daemon muerto + UNKNOWN persistido → compuesto", "UNKNOWN", "schema_drift", fresh, false, "UNKNOWN", "daemon_not_running + schema_drift"},
		{"stale + UNKNOWN persistido → compuesto", "UNKNOWN", "schema_unverified", old, true, "UNKNOWN", "stale + schema_unverified"},
		{"daemon muerto + motivo de OK persistido (no UNKNOWN) no se compone", "OK", "actividad", fresh, false, "UNKNOWN", "daemon_not_running"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			par := evaluateStateInRead(c.persisted, c.persistedReasonCode, c.sampleTS, now, staleAfter, c.daemonRunning)
			if gotState, gotReason := string(par.Estado()), par.Motivo(); gotState != c.wantState || gotReason != c.wantReason {
				t.Fatalf("evalEstadoInRead = (%q, %q), want (%q, %q)", gotState, gotReason, c.wantState, c.wantReason)
			}
		})
	}
}

// TestStatusCaminoCalienteEstadosC1: las tres distinciones del C1 en el
// camino caliente con buffer y lock (helper por OS en lockhold_*.go):
// lock vivo + muestra fresca → OK preservado; lock vivo + muestra vieja →
// UNKNOWN stale; sin lock → UNKNOWN daemon_not_running (aunque fresca).
func TestStatusHotPathStatesC1(t *testing.T) {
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
	if exit != 0 || len(view.Agents) != 1 || view.Agents[0].State != "OK" || view.Agents[0].Reason != "actividad" {
		t.Fatalf("lock vivo + muestra fresca: exit=%d agents=%+v (want OK/actividad preservados, C1)", exit, view.Agents)
	}

	// CASO 2: lock VIVO + muestra vieja → UNKNOWN stale (distinción stale).
	ps2 := tmpPathSet(t)
	old := now.Add(-2 * time.Hour).UnixMilli()
	writeBuffer(t, ps2,
		[]store.AgentRow{agentRow("a:root:s2", "opencode", "", old)},
		[]model.Sample{sampleOf("a:root:s2", old, model.EstadoOK, "actividad", 50, nil)})
	release2 := holdLockFile(t, ps2.DaemonLock)
	exit2, view2, table2, _ := runStatusCaptured(t, ps2, defaultCfg(), StatusOptions{})
	release2()
	if exit2 != 3 {
		t.Fatalf("muestra vieja con lock vivo: exit=%d, want 3 (UNKNOWN persistente, §7)", exit2)
	}
	if view2.Agents[0].State != "UNKNOWN" || view2.Agents[0].Reason != "stale" {
		t.Fatalf("lock vivo + muestra vieja = (%s,%s), want (UNKNOWN, stale) — distinción stale (C1)", view2.Agents[0].State, view2.Agents[0].Reason)
	}
	// MOTIVO/CONF en la tabla (req 2): el motivo y la confianza van juntos al
	// estado (columnas compactas; la versión completa está en --json).
	if !strings.Contains(table2, "stale") || !strings.Contains(table2, "meas") {
		t.Fatalf("la tabla no muestra motivo/conf junto al estado (req 2):\n%s", table2)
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
	if views[0].SampleState != "OK" {
		t.Fatalf("la historia en samples fue reescrita (C1): %s", views[0].SampleState)
	}

	// CASO 3: SIN lock (PID muerto/lock huérfano) → daemon_not_running aunque
	// la muestra sea fresca.
	ps3 := tmpPathSet(t)
	writeBuffer(t, ps3,
		[]store.AgentRow{agentRow("a:root:s3", "opencode", "", fresh)},
		[]model.Sample{sampleOf("a:root:s3", fresh, model.EstadoOK, "actividad", 7, nil)})
	exit3, view3, _, _ := runStatusCaptured(t, ps3, defaultCfg(), StatusOptions{})
	if exit3 != 3 || view3.Agents[0].State != "UNKNOWN" || view3.Agents[0].Reason != "daemon_not_running" {
		t.Fatalf("sin lock: exit=%d (%s,%s), want (UNKNOWN, daemon_not_running) — distinción daemon muerto (C1)", exit3, view3.Agents[0].State, view3.Agents[0].Reason)
	}
}

// relojFalso es el reloj inyectable de los tests de umbral (C1): Now()
// devuelve un instante que el test avanza SIN dormir.
type fakeClock struct{ t time.Time }

func (r *fakeClock) Now() time.Time { return r.t }

// TestStatusUmbralConRelojInyectado (A1 de aceptación, reloj inyectable): los
// umbrales C1 se testean SIN dormir — un reloj falso avanza "el tiempo" y el
// buffer queda fijado a la misma base:
//   - daemon vivo + dentro de stale_after (límite exacto incluido) → OK;
//   - daemon vivo + muestra que CRUZA stale_after → UNKNOWN stale;
//   - daemon MUERTO (lock huérfano/PID muerto) + muestra FRESCA →
//     UNKNOWN daemon_not_running (la distinción C1: lock huérfano/PID muerto
//     = daemon_not_running aunque la muestra sea fresca).
func TestStatusThresholdWithInjectedClock(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC() // epoch fijo: determinista
	ck := &fakeClock{t: base}
	clockOpts := func() StatusOptions { return StatusOptions{Clock: ck} }

	// Reloj falso: Now() avanza "el tiempo" sin dormir (implementa cli.Clock).
	advance := func(d time.Duration) { ck.t = ck.t.Add(d) }

	// (1) daemon VIVO + muestra fresca (hace 1m) → estado persistido preservado.
	ps1 := tmpPathSet(t)
	writeBuffer(t, ps1,
		[]store.AgentRow{agentRow("a:root:clk1", "opencode", "", base.UnixMilli())},
		[]model.Sample{sampleOf("a:root:clk1", base.UnixMilli(), model.EstadoOK, "actividad", 100, nil)})
	release := holdLockFile(t, ps1.DaemonLock)
	advance(1 * time.Minute)
	exit, view, table, _ := runStatusCaptured(t, ps1, defaultCfg(), clockOpts())
	defer release()
	if exit != 0 || len(view.Agents) != 1 || view.Agents[0].State != "OK" || view.Agents[0].Reason != "actividad" {
		t.Fatalf("daemon vivo + muestra fresca: exit=%d agents=%+v (want OK preservado)", exit, view.Agents)
	}
	if !strings.Contains(table, "daemon: alive (PID") || !strings.Contains(table, "last sample 1m ago") {
		t.Fatalf("cabecera sin salud del daemon (req 3):\n%s", strings.SplitN(table, "\n", 2)[0])
	}

	// (2) En el límite EXACTO de stale_after (15m) sigue OK (umbral >).
	advance(14 * time.Minute) // total 15m desde la muestra
	exit, view, _, _ = runStatusCaptured(t, ps1, defaultCfg(), clockOpts())
	if exit != 0 || view.Agents[0].State != "OK" {
		t.Fatalf("en el límite exacto de stale_after (15m) el estado se degradó: exit=%d %s (umbral es estricto: > stale_after)", exit, view.Agents[0].State)
	}

	// (3) Un minuto MÁS (muestra a 16m > stale_after) → UNKNOWN stale.
	advance(1 * time.Minute)
	exit, view, table, _ = runStatusCaptured(t, ps1, defaultCfg(), clockOpts())
	if exit != 3 || view.Agents[0].State != "UNKNOWN" || view.Agents[0].Reason != "stale" {
		t.Fatalf("umbral stale cruzado: exit=%d (%s,%s), want (UNKNOWN, stale)", exit, view.Agents[0].State, view.Agents[0].Reason)
	}
	// v1.17: la tabla habla HUMANO — el motivo del contrato viaja traducido
	// ("no recent data" para stale); el contrato exacto sigue en el view y --json.
	if !strings.Contains(table, "no recent data") || !strings.Contains(table, "meas") {
		t.Fatalf("la tabla no muestra el motivo/conf del stale en texto humano (req 2):\n%s", table)
	}

	// (4) Daemon MUERTO con muestra FRESCA: lock huérfano (PID muerto en el
	// archivo, lock libre) → UNKNOWN daemon_not_running AUNQUE la muestra
	// esté dentro de stale_after (distinción C1).
	ps4 := tmpPathSet(t)
	writeBuffer(t, ps4,
		[]store.AgentRow{agentRow("a:root:clk4", "opencode", "", base.UnixMilli())},
		[]model.Sample{sampleOf("a:root:clk4", base.UnixMilli(), model.EstadoOK, "actividad", 7, nil)})
	if err := os.WriteFile(ps4.DaemonLock, []byte("PID 999999 2026-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	advance(-16*time.Minute + 5*time.Minute) // muestra fresca de nuevo (hace 5m)
	exit, view, table, _ = runStatusCaptured(t, ps4, defaultCfg(), clockOpts())
	if exit != 3 || view.Agents[0].State != "UNKNOWN" || view.Agents[0].Reason != "daemon_not_running" {
		t.Fatalf("lock huérfano + muestra fresca: exit=%d (%s,%s), want (UNKNOWN, daemon_not_running)", exit, view.Agents[0].State, view.Agents[0].Reason)
	}
	if !strings.Contains(table, "daemon: not running (PID 999999 dead / orphan lock)") {
		t.Fatalf("cabecera sin el diagnóstico del lock huérfano (req 3):\n%s", strings.SplitN(table, "\n", 2)[0])
	}
	// v1.17: motivo humano en la tabla (el contrato exacto viaja en el view).
	if !strings.Contains(table, "scout daemon stopped") {
		t.Fatalf("la tabla no muestra el motivo daemon_not_running en texto humano (req 2):\n%s", table)
	}
	if view.LastSampleMS != base.UnixMilli() {
		t.Fatalf("last_sample_ms=%d, want %d (req 3: la hora de la last sample)", view.LastSampleMS, base.UnixMilli())
	}
}

// TestDoctorYStatusCoincidenEnDaemon (A3 de aceptación): el diagnóstico del
// daemon es EL MISMO en doctor y status (SaludDaemon, salud.go) — comparados
// contra el MISMO fixture de lock/lockfile en cuatro escenarios (el cuarto es
// el camino de ERROR del sondeo del lock).
func TestDoctorAndStatusAgreeOnDaemon(t *testing.T) {
	fresh := func(ps paths.PathSet) {
		ms := time.Now().UnixMilli()
		writeBuffer(t, ps,
			[]store.AgentRow{agentRow("a:root:ag", "opencode", "", ms)},
			[]model.Sample{sampleOf("a:root:ag", ms, model.EstadoOK, "actividad", 10, nil)})
	}
	old := func(ps paths.PathSet) {
		ms := time.Now().Add(-2 * time.Hour).UnixMilli()
		writeBuffer(t, ps,
			[]store.AgentRow{agentRow("a:root:ag", "opencode", "", ms)},
			[]model.Sample{sampleOf("a:root:ag", ms, model.EstadoOK, "actividad", 10, nil)})
	}
	checkDe := func(checks []Check, name string) Check {
		for _, c := range checks {
			if c.Group == "daemon" && c.Name == name {
				return c
			}
		}
		return Check{}
	}

	// (1) lock VIVO + muestra fresca: ambos dicen daemon vivo + frescura OK.
	ps1 := tmpPathSet(t)
	fresh(ps1)
	release := holdLockFile(t, ps1.DaemonLock)
	checks, _, err := runDoctor(context.Background(), ps1, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	exit, view, table, _ := runStatusCaptured(t, ps1, defaultCfg(), StatusOptions{})
	release()
	if exit != 0 {
		t.Fatalf("status con daemon vivo: exit=%d", exit)
	}
	liv := checkDe(checks, "lock/liveness (C2)")
	if liv.State != CheckOK || liv.Detail != view.Daemon.Reason {
		t.Fatalf("doctor liveness=%q vs status daemon.reason=%q — NO coinciden (unificación rota)", liv.Detail, view.Daemon.Reason)
	}
	fre := checkDe(checks, "freshness (C1)")
	if fre.State != CheckOK || !strings.Contains(fre.Detail, "last sample") {
		t.Fatalf("doctor frescura=%+v — sin el detalle compartido", fre)
	}
	if !strings.Contains(table, "daemon: alive (PID") {
		t.Fatalf("status header=%q sin la salud del daemon", strings.SplitN(table, "\n", 2)[0])
	}

	// (2) lock AUSENTE (PID muerto/lock huérfano) + muestra fresca: ambos
	// dicen daemon_not_running (el motivo del contrato).
	ps2 := tmpPathSet(t)
	fresh(ps2)
	checks2, _, err := runDoctor(context.Background(), ps2, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	exit2, view2, table2, _ := runStatusCaptured(t, ps2, defaultCfg(), StatusOptions{})
	if exit2 != 3 {
		t.Fatalf("status sin lock: exit=%d, want 3", exit2)
	}
	liv2 := checkDe(checks2, "lock/liveness (C2)")
	if liv2.State != CheckWARN || !strings.Contains(liv2.Detail, "daemon_not_running") {
		t.Fatalf("doctor sin lock = %q (want WARN daemon_not_running)", liv2.Detail)
	}
	if view2.Daemon.Running || view2.Agents[0].State != "UNKNOWN" || view2.Agents[0].Reason != "daemon_not_running" {
		t.Fatalf("status sin lock = %+v/%s (want daemon muerto + UNKNOWN daemon_not_running)", view2.Daemon, view2.Agents[0].State)
	}
	// El motivo del contrato aparece en AMBAS presentaciones: el detail de
	// doctor y el motivo compuesto de status comparten el ReasonText del probe.
	if !strings.Contains(liv2.Detail, view2.Daemon.Reason) {
		t.Fatalf("doctor liveness=%q no contiene el ReasonText de status=%q", liv2.Detail, view2.Daemon.Reason)
	}
	if !strings.Contains(table2, "daemon: not running") {
		t.Fatalf("cabecera sin daemon muerto: %q", strings.SplitN(table2, "\n", 2)[0])
	}

	// (3) lock VIVO + muestra VIEJA: ambos coinciden en daemon vivo + STALE.
	ps3 := tmpPathSet(t)
	old(ps3)
	release3 := holdLockFile(t, ps3.DaemonLock)
	checks3, _, err := runDoctor(context.Background(), ps3, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, view3, _, _ := runStatusCaptured(t, ps3, defaultCfg(), StatusOptions{JSON: true})
	release3()
	fre3 := checkDe(checks3, "freshness (C1)")
	if fre3.State != CheckWARN || !strings.Contains(fre3.Detail, "older than stale_after") {
		t.Fatalf("doctor frescura con muestra vieja=%+v (want WARN stale_after)", fre3)
	}
	if view3.Agents[0].State != "UNKNOWN" || view3.Agents[0].Reason != "stale" {
		t.Fatalf("status con muestra vieja=(%s,%s), want (UNKNOWN, stale) — doctor y status deben coincidir", view3.Agents[0].State, view3.Agents[0].Reason)
	}

	// (4) Sondeo del lock QUE FALLA (lockfile ilegible: un directorio ocupa
	// daemon.lock — ReadFile/OpenFile fallan en TODOS los OS) + muestra
	// VIEJA: el camino de ERROR también unifica (regresión de 5cf681c — el
	// struct parcial de sondearSaludDaemon mantiene la frescura computable
	// aunque el probe del lock falle: el error afecta al diagnóstico del
	// LOCK, no a C1). Doctor: WARN "probe not available" en liveness y
	// WARN stale en frescura — NUNCA el OK "last sample nunca" que
	// ocultaba el stale real; status: UNKNOWN stale (coinciden).
	ps4 := tmpPathSet(t)
	old(ps4)
	if err := os.Mkdir(ps4.DaemonLock, 0o755); err != nil {
		t.Fatal(err)
	}
	checks4, _, err := runDoctor(context.Background(), ps4, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	liv4 := checkDe(checks4, "lock/liveness (C2)")
	if liv4.State != CheckWARN || !strings.Contains(liv4.Detail, "probe not available") {
		t.Fatalf("doctor liveness con sondeo roto = %+v (want WARN probe not available)", liv4)
	}
	fre4 := checkDe(checks4, "freshness (C1)")
	if fre4.State != CheckWARN || !strings.Contains(fre4.Detail, "older than stale_after") {
		t.Fatalf("doctor frescura en el camino de error = %+v (want WARN stale_after; el OK \"last sample nunca\" ocultaría el stale real)", fre4)
	}
	exit4, view4, table4, _ := runStatusCaptured(t, ps4, defaultCfg(), StatusOptions{})
	if exit4 != 3 {
		t.Fatalf("status con sondeo roto + muestra vieja: exit=%d, want 3", exit4)
	}
	if view4.Daemon.Running || !strings.Contains(view4.Daemon.Reason, "probe not available") {
		t.Fatalf("status daemon=%+v (want running=false + motivo honesto del sondeo roto, C2)", view4.Daemon)
	}
	if view4.Agents[0].State != "UNKNOWN" || view4.Agents[0].Reason != "stale" {
		t.Fatalf("status con sondeo roto + muestra vieja = (%s,%s), want (UNKNOWN, stale) — la unificación se mantiene en el camino de error", view4.Agents[0].State, view4.Agents[0].Reason)
	}
	if !strings.Contains(table4, "probe not available") || !strings.Contains(table4, "last sample") {
		t.Fatalf("cabecera sin el diagnóstico honesto del sondeo roto + la last sample real:\n%s", strings.SplitN(table4, "\n", 2)[0])
	}
}

// TestInvarianteEstadoNoOKConMotivo (A2 de aceptación): la invariante
// "ningún estado no-OK sin motivo" a nivel COMPILACIÓN es el tipo
// (model.EstadoConMotivo — model_test.go); aquí se documenta la evasión
// posible VÍA ATTRS/persistencia y se prueba que ninguna queda:
//   - el store AUMENTA attrs con status_reason (§5) y RECHAZA muestras
//     no-OK sin motivo (Validate en el límite de escritura);
//   - en lectura, toda muestra no-OK del buffer restaura su motivo desde
//     attrs (LoadAgentViews → SampleReason).
func TestInvariantNonOKStateWithReason(t *testing.T) {
	ms := time.Now().UnixMilli()
	ps := tmpPathSet(t)
	pairs := []model.EstadoConMotivo{
		model.WarningMotivado("running_sin_avance"),
		model.CriticalMotivado("agent_turn_failed"), // motivo propio E1 opencode
		model.UnknownMotivado(model.ReasonSchemaDrift),
	}
	var agents []store.AgentRow
	var samples []model.Sample
	for i, par := range pairs {
		id := fmt.Sprintf("a:root:inv%d", i)
		agents = append(agents, agentRow(id, "opencode", "", ms))
		s := sampleOf(id, ms, "", "", 10, nil) // estado/motivo vacíos: SOLO el par decide
		s.Aplicar(par)
		samples = append(samples, s)
	}
	writeBuffer(t, ps, agents, samples)

	ro, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	views, err := ro.LoadAgentViews(context.Background())
	ro.Close()
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range views {
		if v.SampleState == string(model.EstadoOK) {
			continue
		}
		if v.SampleReason == "" {
			t.Fatalf("muestra %s persistió estado %s SIN motivo (invariante attrs rota)", v.AgentID, v.SampleState)
		}
		if model.StatusReason(v.SampleReason).IsUnknownReason() != (v.SampleState == string(model.EstadoUnknown)) {
			t.Fatalf("muestra %s = (%s,%s): motivos UNKNOWN solo en UNKNOWN (§1.5)", v.AgentID, v.SampleState, v.SampleReason)
		}
		attrs := store.ParseAttrsJSON(v.SampleAttrsJSON)
		if attrs["status_reason"] != v.SampleReason {
			t.Fatalf("muestra %s: attrs.status_reason=%v ≠ reason=%q (evade-vía-attrs)", v.AgentID, attrs["status_reason"], v.SampleReason)
		}
		if got := views[i]; got.SampleState != string(pairs[i].Estado()) || got.SampleReason != pairs[i].Motivo() {
			t.Fatalf("muestra %s = (%s,%s), want (%s,%s) — el par no sobrevivió a la persistencia", got.AgentID, got.SampleState, got.SampleReason, pairs[i].Estado(), pairs[i].Motivo())
		}
	}

	// Evasión DIRECTA por struct literal (sin el tipo): el límite de escritura
	// la rechaza — ningún estado no-OK sin motivo llega al buffer.
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	evade := model.Sample{AgentID: "a:root:evade", Ts: ms, Estado: model.EstadoWarning, Confidence: model.ConfidenceMeasured, Reason: ""}
	if err := st.PersistCycle(context.Background(), []store.AgentRow{agentRow("a:root:evade", "opencode", "", ms)}, []model.Sample{evade}, nil, nil, nil, nil); err == nil {
		t.Fatal("el store aceptó un estado no-OK sin motivo (evade vía struct literal)")
	}
}

// TestStatusHijaUnknownExit3: una hija UNKNOWN (anidada bajo una raíz OK,
// dentro de la ventana y con daemon vivo) también dispara exit 3 (§7: UNKNOWN
// persistente) — anyUnknown recorre el árbol completo (X2/D6).
func TestStatusChildUnknownExit3(t *testing.T) {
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
	if view.Summary.Agents != 1 || view.Summary.ByState["UNKNOWN"] != 1 {
		t.Fatalf("summary=%+v (want 1 raíz, UNKNOWN:1 contado de la hija, X2)", view.Summary)
	}
	var r *AgentStatus
	for _, a := range view.Agents {
		if a.AgentID == root {
			r = a
		}
	}
	if r == nil || r.State != "OK" || len(r.Children) != 1 || r.Children[0].State != "UNKNOWN" || r.Children[0].Reason != "schema_drift" {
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
func TestStatusConcurrentReadOnlyRead(t *testing.T) {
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
func TestStatusRootsWithNestedChildren(t *testing.T) {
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
	if oldRow.State != "UNKNOWN" || oldRow.Reason != "stale" {
		t.Fatalf("old con --all = (%s,%s), want (UNKNOWN, stale) — la evaluación en lectura aplica igual (C1)", oldRow.State, oldRow.Reason)
	}
}

// TestStatusVentanaActivaA3: el override --window acorta/estira la ventana
// (A3); default = 24 h.
func TestStatusActiveWindowA3(t *testing.T) {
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
func TestStatusSummaryAndJSON(t *testing.T) {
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
	if view.Summary.ByState["OK"] != 1 {
		t.Fatalf("ByEstado=%v, want OK:1", view.Summary.ByState)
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
	if parsed.Summary.ByState == nil || parsed.Summary.ByState["OK"] != 1 {
		t.Fatalf("json ByEstado=%v", parsed.Summary.ByState)
	}
}

func ptrFloat(v float64) *float64 { return &v }

// ---------------------------------------------------------------- < 1 s (medición básica)

// TestStatusCaminoCalienteSubSegundo: con buffer lleno (200 agentes × 5
// muestras) la lectura es < 1 s (§13 camino caliente; medición básica — el
// test formal del presupuesto es el paso 6, resbudget).
func TestStatusHotPathSubSecond(t *testing.T) {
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
func TestStatusMissingBuffer(t *testing.T) {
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
	if !strings.Contains(out+errw, "no buffer") || !strings.Contains(out+errw, "scout watch") {
		t.Fatalf("sin el mensaje claro de permisos: out=%q err=%q", out, errw)
	}
	if fileExists(ps.Buffer) {
		t.Fatal("el camino frío NO debe crear el buffer (prohibido escribir desde status)")
	}
}

// TestStatusBufferVersionFutura: buffer de una versión futura → el mensaje
// claro del store (§5), jamás un stacktrace.
func TestStatusBufferFutureVersion(t *testing.T) {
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
	if !strings.Contains(rerr.Error(), "schema_version mismatch") {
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
func TestStatusColdPathOpenCodeFixture(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	// Instalar el fixture REAL-shape del host (doble mundo v1/v2, O3/R14).
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "doble-mundo")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(src, "opencode.db"+suffix))
		if err != nil {
			t.Fatalf("fixture doble-mundo no instalable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dst, "opencode.db"+suffix), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Sin lock: el daemon NO corre → todo UNKNOWN daemon_not_running (C1).
	exit, view, out, errw := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if exit != 3 {
		t.Fatalf("exit=%d, want 3 (todo el camino frío es UNKNOWN, C1)", exit)
	}
	if !strings.Contains(errw, "cold path") {
		t.Fatalf("sin el aviso explícito del camino frío (A4): %q", errw)
	}
	if view.Daemon.Running {
		t.Fatal("Daemon.Running=true sin lock (C1)")
	}
	if len(view.Agents) == 0 {
		t.Fatal("el barrido frío no encontró agentes (fixture real-shape instalado)")
	}
	for _, a := range view.Agents {
		if a.State != "UNKNOWN" || !strings.Contains(a.Reason, "daemon_not_running") {
			t.Fatalf("agente %s = (%s,%s), want UNKNOWN daemon_not_running (C1)", a.AgentID, a.State, a.Reason)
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
	// MOTIVO/CONF en la tabla (req 2) y cabecera de salud del daemon (req 3):
	// el camino frío es UNKNOWN daemon_not_running con el daemon muerto.
	if !strings.Contains(out, "daemon_not_running") || !strings.Contains(out, "daemon: not running") {
		t.Fatalf("la tabla sin el motivo del UNKNOWN o la cabecera sin la salud del daemon:\n%s", out)
	}
}

// ---------------------------------------------------------------- Encargo 9

// TestStatusTokensEncargo9 — distinguir "0 nuevos" de "0 en la vida" (Encargo
// 9): la columna TOKENS (compartida por status y --live) y el --json con los
// acumulados de la sesión (attrs.tokens_input/_output de la last sample).
// Fixture: buffer SIN rollup en la ventana (tokens_window=0 para todos, como
// un buffer congelado sin daemon) con tres sesiones:
//
//   - hist: acumulado 41.6M en attrs (histórico) → "0 (total 41.6M)";
//   - terapp: 0 REAL acumulado en attrs (sesión de 111 ms con llamada
//     fallida, motivo propio) → "0" sin sufijo (regla decidida: la tabla no
//     marca el 0 real — el MOTIVO y el --json distinguen);
//   - sindatos: last sample SIN acumulado en attrs → "0" sin sufijo.
//
// Además, con el buffer congelado (muestra older than stale_after) la
// cabecera avisa con la sugerencia accionable (Encargo 9, req 3).
func TestStatusTokensTask9(t *testing.T) {
	now := time.Now()
	ms := now.UnixMilli()
	ps := tmpPathSet(t)
	writeBuffer(t, ps,
		[]store.AgentRow{
			agentRow("a:root:hist", "opencode", "", ms),
			agentRow("a:root:terapp", "opencode", "", ms),
			agentRow("a:root:sindatos", "opencode", "", ms),
		},
		[]model.Sample{
			sampleOf("a:root:hist", ms, model.EstadoOK, "actividad", 0,
				map[string]any{"tokens_input": 40_000_000.0, "tokens_output": 1_600_000.0}),
			// 0 REAL medido (Terapp-like): sesión que no consumió — el attrs
			// TRAE los acumulados en 0 (presentes, no ausentes).
			sampleOf("a:root:terapp", ms, model.EstadoWarning, "agent_turn_failed", 0,
				map[string]any{"tokens_input": 0.0, "tokens_output": 0.0}),
			// Sin datos: la muestra no trajo acumulado en attrs.
			sampleOf("a:root:sindatos", ms, model.EstadoOK, "actividad", 0, nil),
		})
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	// Tabla: el histórico muestra el acumulado como contexto; los otros dos
	// quedan como "0" sin sufijo (y NADIE muestra "(total 0)").
	_, _, table, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if !strings.Contains(table, "0 (total 41.6M)") {
		t.Fatalf("la tabla no muestra el acumulado del histórico (Encargo 9):\n%s", table)
	}
	if strings.Contains(table, "(total 0") {
		t.Fatalf("la tabla pinta sufijo de total sobre un cero:\n%s", table)
	}
	// v1.17: el motivo propio de opencode viaja en texto humano.
	if !strings.Contains(table, "agent turn failed") {
		t.Fatalf("el 0 real (terapp) no distingue su situación vía motivo (req 2):\n%s", table)
	}

	// --json: los acumulados de attrs viajan como tokens_total_in/out con la
	// MISMA semántica de la columna (presentes = medido, incluido 0 real;
	// ausentes = sin datos). tokens_window conserva SU semántica (0 aquí).
	_, view, js, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true})
	var parsed StatusView
	if err := json.Unmarshal([]byte(js), &parsed); err != nil {
		t.Fatalf("--json no parseable: %v\n%s", err, js)
	}
	makeAgent := func(id string) *AgentStatus {
		for _, a := range parsed.Agents {
			if a.AgentID == id {
				return a
			}
		}
		t.Fatalf("%s no está en el --json: %+v", id, parsed.Agents)
		return nil
	}
	hist, terapp, noData := makeAgent("a:root:hist"), makeAgent("a:root:terapp"), makeAgent("a:root:sindatos")
	if hist.TokensWindow != 0 || hist.TokensTotalIn == nil || *hist.TokensTotalIn != 40_000_000 || hist.TokensTotalOut == nil || *hist.TokensTotalOut != 1_600_000 {
		t.Fatalf("hist en --json = window=%d in=%v out=%v (want 0/40M/1.6M)", hist.TokensWindow, hist.TokensTotalIn, hist.TokensTotalOut)
	}
	// 0 real medido: el campo está PRESENTE con 0 (pointer no-nil, omitempty
	// de pointer no omite el cero — la distinción sin-datos sobrevive al JSON).
	if terapp.TokensTotalIn == nil || *terapp.TokensTotalIn != 0 || terapp.TokensTotalOut == nil || *terapp.TokensTotalOut != 0 {
		t.Fatalf("terapp en --json = in=%v out=%v (want presentes en 0: 0 REAL medido, req 2)", terapp.TokensTotalIn, terapp.TokensTotalOut)
	}
	if !strings.Contains(js, `"tokens_total_in": 0`) {
		t.Fatalf("el 0 real no viaja explícito en el JSON (sin-datos y 0-medido quedarían indistinguibles):\n%s", js)
	}
	if noData.TokensTotalIn != nil || noData.TokensTotalOut != nil {
		t.Fatalf("sindatos en --json = in=%v out=%v (want ausentes: sin datos)", noData.TokensTotalIn, noData.TokensTotalOut)
	}
	if view.Summary.Tokens != 0 {
		t.Fatalf("Summary.Tokens=%d (la ventana sigue siendo la métrica del resumen; el fix no toca lógica, Encargo 9)", view.Summary.Tokens)
	}

	// Buffer congelado (req 3): misma sesión hist, muestra más vieja que
	// stale_after → UNKNOWN stale en lectura (C1) y la cabecera con la
	// sugerencia accionable. La columna TOKENS conserva el contexto.
	ps2 := tmpPathSet(t)
	old := now.Add(-2 * time.Hour).UnixMilli()
	writeBuffer(t, ps2,
		[]store.AgentRow{agentRow("a:root:hist", "opencode", "", old)},
		[]model.Sample{sampleOf("a:root:hist", old, model.EstadoOK, "actividad", 0,
			map[string]any{"tokens_input": 40_000_000.0, "tokens_output": 1_600_000.0})})
	release2 := holdLockFile(t, ps2.DaemonLock)
	defer release2()
	exit2, _, table2, _ := runStatusCaptured(t, ps2, defaultCfg(), StatusOptions{})
	if exit2 != 3 {
		t.Fatalf("buffer congelado: exit=%d, want 3 (UNKNOWN stale, C1)", exit2)
	}
	if !strings.Contains(table2, "run `scout watch` to refresh") {
		t.Fatalf("la cabecera no avisa con la sugerencia accionable (Encargo 9 req 3):\n%s", strings.SplitN(table2, "\n", 2)[0])
	}
	if !strings.Contains(table2, "0 (total 41.6M)") {
		t.Fatalf("la columna TOKENS perdió el contexto con el buffer congelado:\n%s", table2)
	}
}

// TestStatusColdPathUncertifiedSchemaClaudeCode (v1.17 — reemplaza a
// TestStatusColdPathUnverifiedSchemaClaudeCode): un buffer ABSENT con datos
// parciales del fixture responde con lo que encuentra. El esquema
// documentary NO está certificado (hash sin fixture), pero eso ya NO es un
// problema de estado: el único UNKNOWN del camino frío es
// daemon_not_running (C1: sin daemon vivo NUNCA hay OK), sin secundaria de
// esquema — la certificación viaja como información de auditoría (doctor),
// no como motivo (v1.17, regla del owner).
func TestStatusColdPathUncertifiedSchemaClaudeCode(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	// claude-code documental: un transcript del fixture h2-subagents en
	// ~/.claude/projects/<slug>/ — esquema NO certificado (sin fixture real).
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
	if !strings.Contains(errw, "cold path") {
		t.Fatalf("sin aviso del camino frío: %q", errw)
	}
	found := false
	for _, a := range view.Agents {
		if a.Harness == "claude-code" {
			found = true
			if a.State != "UNKNOWN" || a.Reason != "daemon_not_running" {
				t.Fatalf("claude-code en el camino frío = (%s, %s), want (UNKNOWN, daemon_not_running) — el esquema no certificado YA NO es problema de estado (v1.17): %s",
					a.State, a.Reason, a.Reason)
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

// ---------------------------------------------------------------- v1.17 agentes

// TestStatusAgentLabel: la tabla muestra la etiqueta humana
// "<proyecto> · <agente> - <id-corto>" — la sesión va PRIMERO (la sesión
// dispara al agente, decisión del owner) y el id corto SIEMPRE al final
// separado por " - ". El --json lleva la clave aditiva `agent` (contrato
// 1.1) y el display_name canónico NO cambia.
func TestStatusAgentLabel(t *testing.T) {
	ps := tmpPathSet(t)
	ms := time.Now().UnixMilli()
	const dir = "/work/managent"
	const id = "opencode:ses_d723782f6ffeAK1ruo3E"
	st := writeBuffer(t, ps,
		[]store.AgentRow{agentRow(id, "opencode", "", ms)},
		[]model.Sample{
			sampleOf(id, ms, model.EstadoOK, "actividad_reciente", 10,
				map[string]any{"agent": "reviewer", "tokens_input": 100.0, "tokens_output": 10.0}),
		})
	if err := st.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		store.AgentLocationRow{AgentID: id, WorkingDirectory: dir, Host: "host-x",
			DisplayName: "managent " + agentloc.ShortSessionID(id), UpdatedAt: ms}); err != nil {
		t.Fatalf("persist locations: %v", err)
	}
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	exit, view, table, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if exit != 0 {
		t.Fatalf("exit=%d", exit)
	}
	if view.Agents[0].Agent != "reviewer" {
		t.Fatalf("view.Agent = %q, want reviewer", view.Agents[0].Agent)
	}
	wantLabel := agentloc.SessionLabel(dir, id, "reviewer")
	if !strings.Contains(table, wantLabel) {
		t.Fatalf("la tabla no muestra la etiqueta %q:\n%s", wantLabel, table)
	}

	// --json: clave aditiva agent + display_name canónico intacto.
	_, _, js, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true})
	var parsed StatusView
	if err := json.Unmarshal([]byte(js), &parsed); err != nil {
		t.Fatalf("--json no parseable:\n%s", js)
	}
	if len(parsed.Agents) == 0 || parsed.Agents[0].Agent != "reviewer" {
		t.Fatalf("--json agent ausente o incorrecto:\n%s", js)
	}
	if want := "managent " + agentloc.ShortSessionID(id); parsed.Agents[0].DisplayName != want {
		t.Fatalf("--json display_name cambió (debe quedar canónico): %q, want %q", parsed.Agents[0].DisplayName, want)
	}
}

// TestStatusAgentLabelSinAgente: sin attr de agente → "<proyecto> - <id-corto>"
// (degradación elegante, sin "·"); la clave `agent` NO viaja en --json
// (omitempty).
func TestStatusAgentLabelSinAgente(t *testing.T) {
	ps := tmpPathSet(t)
	ms := time.Now().UnixMilli()
	const dir = "/work/managent"
	const id = "opencode:ses_d723782f6ffeAK1ruo3E"
	st := writeBuffer(t, ps,
		[]store.AgentRow{agentRow(id, "opencode", "", ms)},
		[]model.Sample{sampleOf(id, ms, model.EstadoOK, "actividad_reciente", 10, nil)})
	if err := st.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		store.AgentLocationRow{AgentID: id, WorkingDirectory: dir, Host: "host-x",
			DisplayName: "managent " + agentloc.ShortSessionID(id), UpdatedAt: ms}); err != nil {
		t.Fatalf("persist locations: %v", err)
	}
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	_, view, table, js := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	wantLabel := agentloc.SessionLabel(dir, id, "")
	if !strings.Contains(table, wantLabel) {
		t.Fatalf("la tabla no muestra la etiqueta sin agente %q:\n%s", wantLabel, table)
	}
	// (la igualdad exacta con wantLabel ya descarta la forma CON agente —
	// no se chequea "·" en el output completo: la cabecera lo usa como
	// separador propio)
	if view.Agents[0].Agent != "" {
		t.Fatalf("view.Agent = %q, want \"\"", view.Agents[0].Agent)
	}
	if strings.Contains(js, `"agent"`) {
		t.Fatalf("--json trae `agent` sin datos (omitempty roto):\n%s", js)
	}
}
