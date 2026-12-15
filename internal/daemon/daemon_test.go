package daemon

// Tests del paso 4 (§12): lock con PID (doble arranque → error claro, C2),
// one-shot completo sobre un fixture REAL de opencode (paso 3) con escritura
// de muestras/cursors/outbox/rollup, shutdown limpio y ausencia de los
// UNKNOWN de lectura (stale/daemon_not_running NO se emiten aquí — C1: son
// evaluación en lectura del paso 5).

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/aggregate"
	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/harness/manifest"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/harness/parse"
	"github.com/duvango/mirlum/internal/logging"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/redact"
	"github.com/duvango/mirlum/internal/store"
	"github.com/duvango/mirlum/internal/watcher"
)

// tmpPathSet resuelve un PathSet sintético (tests no tocan el datadir real).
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

// TestLockDobleArranque: un segundo `watch` del mismo usuario falla con
// error CLARO que cita el PID del poseedor y sugiere status (§1.4, C2).
func TestLockDobleArranque(t *testing.T) {
	ps := tmpPathSet(t)
	l1, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("primer lock: %v", err)
	}
	defer l1.release()
	// El archivo del lock lleva el PID dentro (C2/§1.4: status distingue
	// daemon_not_running de stale con él).
	contenido, err := os.ReadFile(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contenido), fmt.Sprint(os.Getpid())) {
		t.Fatalf("lock sin PID dentro: %q", contenido)
	}
	_, err = acquireLock(ps.DaemonLock)
	if err == nil {
		t.Fatal("doble arranque aceptado (C2: un solo daemon por usuario)")
	}
	if !strings.Contains(err.Error(), fmt.Sprint(os.Getpid())) {
		t.Fatalf("error de doble arranque sin el PID del poseedor: %v", err)
	}
	if !strings.Contains(err.Error(), "status") {
		t.Fatalf("error de doble arranque sin sugerencia de status: %v", err)
	}
}

// TestLockLiberacion: release → re-adquisición inmediata (y el kernel lo
// libera aunque el proceso muera: el release explícito solo lo anticipa, C2).
func TestLockLiberacion(t *testing.T) {
	ps := tmpPathSet(t)
	l1, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	if err := l1.release(); err != nil {
		t.Fatal(err)
	}
	l2, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("re-adquisición tras release: %v", err)
	}
	l2.release()
}

// installFixtureOpenCode instala el fixture REAL del host (paso 3, O2/O5)
// como data dir de opencode del usuario sintético.
func installFixtureOpenCode(t *testing.T, home string) string {
	t.Helper()
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "bd-viva")
	if err := copySnapshotForTest(src, dst, "opencode.db"); err != nil {
		t.Fatalf("fixture opencode no instalable: %v", err)
	}
	return dst
}

func copySnapshotForTest(srcDir, dstDir, dbName string) error {
	// parse.CopySQLiteSnapshot copia el trío .db/-wal/-shm (G1: jamás .db
	// sin -wal). El helper es unexported; el test replica el trío.
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(srcDir, dbName+suf))
		if err != nil {
			if os.IsNotExist(err) && suf != "" {
				continue
			}
			return err
		}
		if err := os.WriteFile(filepath.Join(dstDir, dbName+suf), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// TestRunOneShotPipelineCompleto: `watch --once` sobre el fixture REAL →
// buffer con agents/samples/cursors/sync_outbox/samples_rollup y meta
// (daemon_pid/hash_key_id). Es el pipeline residente COMPLETO del paso 4.
func TestRunOneShotPipelineCompleto(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)

	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false // one-shot: sin tickers

	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("watch --once: %v", err)
	}

	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatalf("buffer no legible: %v", err)
	}
	defer st.Close()

	// agents: sesiones del fixture con parent_agent_id (D6/X2).
	var nAgents int
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents`).Scan(&nAgents); err != nil {
		t.Fatal(err)
	}
	if nAgents == 0 {
		t.Fatal("ciclo one-shot sin agents (pipeline roto)")
	}
	var nSub, nParentPob int
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents WHERE agent_id LIKE 'opencode:%'`).Scan(&nSub); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents WHERE parent_agent_id IS NOT NULL`).Scan(&nParentPob); err != nil {
		t.Fatal(err)
	}
	if nSub != nAgents {
		t.Fatalf("agents = %d, opencode = %d (fixture único harness)", nAgents, nSub)
	}
	_ = nParentPob

	// samples: una por sesión, con estado y confidence del contrato.
	var nSamples, nBadConf int
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&nSamples); err != nil {
		t.Fatal(err)
	}
	if nSamples != nAgents {
		t.Fatalf("samples = %d, agents = %d (una muestra por sesión, §5)", nSamples, nAgents)
	}
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples WHERE confidence NOT IN ('measured','estimated')`).Scan(&nBadConf); err != nil {
		t.Fatal(err)
	}
	if nBadConf != 0 {
		t.Fatalf("confidence fuera del contrato: %d", nBadConf)
	}

	// cursors: fuente-segura SIN rutas en claro (C4; el slug/root va hasheado).
	rows, err := st.DB().Query(`SELECT fuente, cursor FROM cursors`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var nCursors int
	for rows.Next() {
		var fuente, cursor string
		if err := rows.Scan(&fuente, &cursor); err != nil {
			t.Fatal(err)
		}
		nCursors++
		if strings.Contains(fuente, "opencode.db") && !strings.Contains(fuente, "/opencode.db") {
			t.Fatalf("cursor %q con forma inesperada", fuente)
		}
		for _, leak := range []string{"\\", ".local", home} {
			if strings.Contains(fuente, leak) {
				t.Fatalf("C4: cursor con ruta en claro %q", fuente)
			}
		}
		var m map[string]int64
		if err := json.Unmarshal([]byte(cursor), &m); err != nil {
			t.Fatalf("cursor sqlite no es rowid-por-tabla JSON: %v", err)
		}
	}
	rows.Close()
	if nCursors != 1 {
		t.Fatalf("cursors = %d, want 1 (la fuente sqlite del fixture)", nCursors)
	}

	// sync_outbox: una fila por muestra, kind por estado (§5).
	var nOutbox int
	if err := st.DB().QueryRow(`SELECT count(*) FROM sync_outbox`).Scan(&nOutbox); err != nil {
		t.Fatal(err)
	}
	if nOutbox != nSamples {
		t.Fatalf("sync_outbox = %d, samples = %d", nOutbox, nSamples)
	}

	// samples_rollup: los acumulados del fixture entran como DELTAS del
	// periodo (baseline 0 para la primera muestra de cada agente, §6.1).
	var nRollup, rollTokens int64
	if err := st.DB().QueryRow(`SELECT count(*), COALESCE(sum(tokens_in + tokens_out), 0) FROM samples_rollup`).Scan(&nRollup, &rollTokens); err != nil {
		t.Fatal(err)
	}
	if nRollup == 0 || rollTokens <= 0 {
		t.Fatalf("rollup vacío o sin deltas (C5): filas=%d tokens=%d", nRollup, rollTokens)
	}

	// meta: daemon_pid de respaldo (C2) y hash_key_id SOLO huella (R8).
	v, err := st.GetMeta("daemon_pid")
	if err != nil || v == "" {
		t.Fatalf("meta.daemon_pid = %q, %v", v, err)
	}
	v, err = st.GetMeta("hash_key_id")
	if err != nil || len(v) != 32 {
		t.Fatalf("meta.hash_key_id = %q (want huella hex32, jamás la clave, R8): %v", v, err)
	}
}

// TestRunOnceIdempotente: un SEGUNDO ciclo no duplica rollup ni tokens: los
// acumulados del fixture son idénticos → delta 0 → el rollup no crece.
// (Las muestras SÍ se repiten por ciclo: el tick de estado de §6.1 produce
// una muestra por sesión en cada ciclo — la historia es intencional.)
func TestRunOnceIdempotente(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false

	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	var samples1, roll1, tokens1 int64
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&samples1); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT count(*), COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&roll1, &tokens1); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Segundo ciclo MISMO instante lógico: los acumulados no cambiaron →
	// deltas 0 → el rollup no crece ni se duplica.
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	var samples2, roll2, tokens2 int64
	if err := st2.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&samples2); err != nil {
		t.Fatal(err)
	}
	if err := st2.DB().QueryRow(`SELECT count(*), COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&roll2, &tokens2); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DAEMON_DEBUG") != "" {
		rows, _ := st2.DB().Query(`SELECT agent_id, bucket_start, tokens_in, tokens_out, samples FROM samples_rollup ORDER BY agent_id LIMIT 10`)
		defer rows.Close()
		for rows.Next() {
			var a string
			var b, ti, to, n int64
			rows.Scan(&a, &b, &ti, &to, &n)
			t.Logf("DEBUG rollup %s bucket=%d in=%d out=%d n=%d", a, b, ti, to, n)
		}
		t.Logf("DEBUG samples1=%d samples2=%d roll1=%d roll2=%d tokens1=%d tokens2=%d", samples1, samples2, roll1, roll2, tokens1, tokens2)
	}
	if samples2 != 2*samples1 {
		t.Fatalf("samples = %d tras segundo ciclo, want %d (una muestra por sesión por ciclo, §6.1)", samples2, 2*samples1)
	}
	if roll2 != roll1 || tokens2 != tokens1 {
		t.Fatalf("rollup creció sin consumo nuevo: filas %d→%d tokens %d→%d (los deltas del segundo ciclo deben ser 0)", roll1, roll2, tokens1, tokens2)
	}
}

// TestRunResidenteShutdownLimpio: señal/ctx → Run sale SIN error, libera el
// lock y cierra el sink (§7).
func TestRunResidenteShutdownLimpio(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	// Tick rápido para pasar por al menos un ciclo de reconciliación.
	cfg.Watcher.ReconcileInterval = config.Duration(150 * time.Millisecond)

	logSink, err := logging.Open(filepath.Join(ps.Datadir, "mirlum.log"), logging.Options{Stderr: false, Level: "info"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Config: &cfg, Paths: &ps, Log: logSink})
	}()
	time.Sleep(700 * time.Millisecond) // arranque + primer ciclo + ≥1 tick
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run residente devolvió error en shutdown limpio: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run no retornó tras cancel (shutdown limpio roto, §7)")
	}
	// Lock liberado → re-adquisición inmediata posible (C2).
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("lock no liberado tras shutdown: %v", err)
	}
	l.release()
	// El log del daemon existe y es legible (sink real, D8).
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "mirlum.log"))
	if err != nil || !strings.Contains(string(b), "daemon:") {
		t.Fatalf("log del daemon ausente/vacío: %v", err)
	}
}

// TestSinStaleNiDaemonNotRunning: el daemon NUNCA persiste los UNKNOWN de
// lectura (C1: stale/daemon_not_running se evalúan en status/doctor, paso 5).
func TestSinStaleNiDaemonNotRunning(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples WHERE estado = 'UNKNOWN' AND (attrs LIKE '%daemon_not_running%' OR attrs LIKE '%"stale"%')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("UNKNOWN de lectura persistido en %d muestras (C1: evaluación en lectura)", n)
	}
}

// TestCanarioDaemonLogSinRutas: el log del daemon no lleva rutas en claro de
// los proyectos (D1/§6.2: errores solo offset/hash; las rutas van por
// redact/hash). Barrido del sink real del pipeline completo.
func TestCanarioDaemonLogSinRutas(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Log.Level = "debug"
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "mirlum.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{home, "\\.local\\share", "ses_fx01", "glm-5"} {
		if leak == "glm-5" {
			continue // el nombre de modelo ES allowlist (§6.2)
		}
		if strings.Contains(string(b), leak) {
			t.Fatalf("D1: ruta/cwd en claro en el log del daemon: %q", leak)
		}
	}
}

// TestConsumoEventosDisparaEscaneo: el ritmo es EVENTO-dirigido (§1.1
// principio 2) — actividad del FS en la fuente → muestra nueva en el buffer
// SIN esperar al tick de reconciliación.
func TestConsumoEventosDisparaEscaneo(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false // SOLO eventos: el tick no corre

	logSink, err := logging.Open(filepath.Join(ps.Datadir, "mirlum.log"), logging.Options{Level: "info"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Config: &cfg, Paths: &ps, Log: logSink})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}()

	// El primer ciclo deja N muestras; tocar el -wal del fixture (latido O7)
	// genera un evento → escaneo inmediato → +N muestras sin tick.
	var n1 int
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, oerr := store.Open(ps.Buffer, store.ModeReadOnly)
		if oerr == nil {
			oerr = st.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n1)
			st.Close()
			if oerr == nil && n1 > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("primer ciclo no produjo buffer legible con muestras (último err %v)", oerr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n1 == 0 {
		t.Fatal("primer ciclo no produjo muestras")
	}

	dbPath := filepath.Join(home, ".local", "share", "opencode", "opencode.db-wal")
	fh, err := os.OpenFile(dbPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.Write([]byte{0}); err != nil {
		fh.Close()
		t.Fatal(err)
	}
	fh.Close()

	// Espera al escaneo por evento (sin reconciliación: si no llega, falla).
	var n2 int
	deadline = time.Now().Add(10 * time.Second)
	for {
		st2, oerr := store.Open(ps.Buffer, store.ModeReadOnly)
		if oerr == nil {
			oerr = st2.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n2)
			st2.Close()
			if oerr == nil && n2 >= 2*n1 {
				break
			}
		}
		if time.Now().After(deadline) {
			break // fallará abajo con el detalle
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n2 < 2*n1 {
		if b, rerr := os.ReadFile(filepath.Join(ps.Datadir, "mirlum.log")); rerr == nil {
			t.Logf("log del daemon:\n%s", b)
		}
		t.Fatalf("escaneo por evento no llegó: muestras %d → %d (want ≥ %d)", n1, n2, 2*n1)
	}
}

// daemonRunOnce centraliza la llamada Run(Once) para los tests.
func daemonRunOnce(t *testing.T, ps paths.PathSet, cfg *config.Config) error {
	t.Helper()
	sink, err := logging.Open(filepath.Join(ps.Datadir, "mirlum.log"), logging.Options{Level: cfg.Log.Level})
	if err != nil {
		return err
	}
	// El sink del test es reemplazado por Run (Log pasarlo aquí hace que el
	// cierre de Run no cierre el archivo del test).
	err = Run(context.Background(), Options{Once: true, Config: cfg, Paths: &ps})
	if cerr := sink.Close(); cerr != nil {
		return cerr
	}
	return err
}

// La clave de hash local se crea en el primer arranque (§6.2) — verificado
// indirectamente arriba vía hash_key_id; aquí se fija explícito.
func TestHashKeySeCreaEnPrimerArranque(t *testing.T) {
	home := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	// Sin fixture: ningún harness con datos; el daemon arranca igualmente y
	// crea hash.key (§6.2: primer arranque del daemon).
	cfg := config.Defaults()
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("arranque sin harnesses no debe fallar: %v", err)
	}
	key, err := redact.Load(ps.HashKey)
	if err != nil {
		t.Fatalf("hash.key no creado en el primer arranque (§6.2): %v", err)
	}
	if len(key.Fingerprint()) != 32 {
		t.Fatalf("huella inesperada: %q", key.Fingerprint())
	}
}

// --- Regresiones del reviewer (paso 4.1) ---

// mkMuestraAcum construye una muestra con ACUMULADO de sesión (como emiten
// los parsers: R14 session_v2_columns / H1 sumUsage): Tokens es el TOTAL de
// la sesión, no el consumo de la ventana.
func mkMuestraAcum(agentID string, ts, in, out int64) model.Sample {
	tok := in + out
	return model.Sample{
		AgentID: agentID, Ts: ts, Tokens: &tok,
		Estado: model.EstadoOK, Confidence: model.ConfidenceMeasured,
		Reason: "actividad_reciente",
		Attrs: map[string]any{
			"tokens_input":  float64(in),
			"tokens_output": float64(out),
		},
	}
}

// TestPresupuestoPorVentanaNoPorAcumulado (regresión §1.5): BudgetEval
// evalúa el DELTA de la muestra contra la base previa — NO el acumulado de
// sesión. Una sesión con acumulado alto (histórico largo) pero SIN consumo
// nuevo en la ventana NO produce WARNING/CRITICAL de presupuesto; el umbral
// SÍ se dispara con consumo real por ventana.
func TestPresupuestoPorVentanaNoPorAcumulado(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	d := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, WarningTokens: 100, CriticalTokens: 1000}

	// Sesión grande: 150k tokens ACUMULADOS consolidados como baseline del
	// ciclo anterior (el rollup de la ventana NO la contiene: es histórico).
	const agente = "claude-code:s1.jsonl:s1"
	grande := mkMuestraAcum(agente, time.Now().UnixMilli(), 100_000, 50_000)
	d.baselines[agente] = aggregate.CumulativeOf(grande)

	// Nueva muestra con el MISMO acumulado: delta 0 → consumo por ventana 0.
	muestras := []model.Sample{grande}
	deltas, _ := d.deltasDe(context.Background(), muestras)
	if muestras[0].Estado != model.EstadoOK {
		t.Fatalf("acumulado alto sin consumo nuevo elevó el estado a %s/%s (el presupuesto debe ser por VENTANA, §1.5)", muestras[0].Estado, muestras[0].Reason)
	}
	if len(deltas) != 0 {
		t.Fatalf("delta 0 produjo %d filas de rollup, want 0", len(deltas))
	}

	// Consumo REAL por ventana (delta ≥ umbral) SÍ dispara: primera muestra
	// de otro agente (baseline 0) con 500 tokens nuevos → WARNING.
	nueva := mkMuestraAcum("claude-code:s2.jsonl:s2", time.Now().UnixMilli(), 300, 200)
	muestras2 := []model.Sample{nueva}
	deltas2, _ := d.deltasDe(context.Background(), muestras2)
	if muestras2[0].Estado != model.EstadoWarning || muestras2[0].Reason != "budget_warning" {
		t.Fatalf("consumo por ventana 500 ≥ warning(100) no elevó: %s/%s", muestras2[0].Estado, muestras2[0].Reason)
	}
	if len(deltas2) != 1 || deltas2[0].MaxEstado != model.EstadoWarning {
		t.Fatalf("rollup sin la elevación de presupuesto: %+v", deltas2)
	}
}

// TestPresupuestoUmbraConfigNuevas (RF-0.10): umbrales desactivados por
// defecto (0) no emiten estado de presupuesto; con tokens_warn/
// tokens_critical/cost_warn_usd/cost_critical_usd configurados se eleva a
// WARNING (budget_warning) o CRITICAL (budget_exhausted) por sesión sobre la
// ventana. Reutiliza el patrón de deltasDe de
// TestPresupuestoPorVentanaNoPorAcumulado sin duplicarlo: chequea el elemento
// del slice pasado a deltasDe (que es quien se muta con la elevación).
func TestPresupuestoUmbraConfigNuevas(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Default (0): sin presupuesto aunque haya consumo real.
	d := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d.budget = aggregate.Budget{WindowMS: 24 * 3_600_000} // todos los umbrales 0
	muestras := []model.Sample{mkMuestraAcum("claude-code:s1.jsonl:s1", time.Now().UnixMilli(), 300, 200)}
	_, _ = d.deltasDe(context.Background(), muestras)
	if muestras[0].Estado != model.EstadoOK || muestras[0].Reason != "actividad_reciente" {
		t.Fatalf("default 0 elevó presupuesto: %s/%s", muestras[0].Estado, muestras[0].Reason)
	}

	// 2. Warning por tokens (tokens_warn = 100, consumo 500).
	d2 := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d2.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, WarningTokens: 100}
	muestras2 := []model.Sample{mkMuestraAcum("claude-code:s2.jsonl:s2", time.Now().UnixMilli(), 300, 200)}
	_, _ = d2.deltasDe(context.Background(), muestras2)
	if muestras2[0].Estado != model.EstadoWarning || muestras2[0].Reason != "budget_warning" {
		t.Fatalf("tokens_warn=100 con 500 no elevó WARNING: %s/%s", muestras2[0].Estado, muestras2[0].Reason)
	}

	// 3. CRITICAL por tokens (tokens_critical = 100, consumo 500).
	d3 := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d3.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, CriticalTokens: 100}
	muestras3 := []model.Sample{mkMuestraAcum("claude-code:s3.jsonl:s3", time.Now().UnixMilli(), 300, 200)}
	_, _ = d3.deltasDe(context.Background(), muestras3)
	if muestras3[0].Estado != model.EstadoCritical || muestras3[0].Reason != "budget_exhausted" {
		t.Fatalf("tokens_critical=100 con 500 no elevó CRITICAL: %s/%s", muestras3[0].Estado, muestras3[0].Reason)
	}

	// 4. WARNING por costo (cost_warn_usd = 1.0, costo 5.0).
	d4 := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d4.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, WarningCost: 1.0}
	tok4 := int64(500)
	m4 := model.Sample{
		AgentID:    "claude-code:s4.jsonl:s4",
		Ts:         time.Now().UnixMilli(),
		Estado:     model.EstadoOK,
		Confidence: model.ConfidenceMeasured,
		Reason:     "actividad_reciente",
		Tokens:     &tok4,
		Attrs: map[string]any{
			"tokens_input":  float64(300),
			"tokens_output": float64(200),
			"cost_usd":      5.0,
		},
	}
	muestras4 := []model.Sample{m4}
	_, _ = d4.deltasDe(context.Background(), muestras4)
	if muestras4[0].Estado != model.EstadoWarning || muestras4[0].Reason != "budget_warning" {
		t.Fatalf("cost_warn_usd=1.0 con costo 5 no elevó WARNING: %s/%s", muestras4[0].Estado, muestras4[0].Reason)
	}

	// 5. CRITICAL por costo (cost_critical_usd = 1.0, costo 5.0).
	d5 := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d5.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, CriticalCost: 1.0}
	tok5 := int64(500)
	m5 := model.Sample{
		AgentID:    "claude-code:s5.jsonl:s5",
		Ts:         time.Now().UnixMilli(),
		Estado:     model.EstadoOK,
		Confidence: model.ConfidenceMeasured,
		Reason:     "actividad_reciente",
		Tokens:     &tok5,
		Attrs: map[string]any{
			"tokens_input":  float64(300),
			"tokens_output": float64(200),
			"cost_usd":      5.0,
		},
	}
	muestras5 := []model.Sample{m5}
	_, _ = d5.deltasDe(context.Background(), muestras5)
	if muestras5[0].Estado != model.EstadoCritical || muestras5[0].Reason != "budget_exhausted" {
		t.Fatalf("cost_critical_usd=1.0 con costo 5 no elevó CRITICAL: %s/%s", muestras5[0].Estado, muestras5[0].Reason)
	}
}

// TestJobDeEventoFiltraRelsAnidados (regresión R1, defensa en profundidad en
// consumeEvents): para jsonl SOLO se escanea el target de PRIMER nivel — un
// rel anidado (≥2 segmentos, p. ej. <uuid>/subagents) no produce escaneo, así
// jamás puede existir la fuente fantasma hash("subagents")/…
func TestJobDeEventoFiltraRelsAnidados(t *testing.T) {
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("manifiesto claude-code ausente")
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := parse.NewJSONLScan(*m, parse.Thresholds{})
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d", "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	hp := &harnessPipeline{man: m, redactor: redactor, jsonl: scan, roots: []string{root}, installed: true}
	d := &Daemon{pipelines: []*harnessPipeline{hp}}

	// Rel anidado (<uuid>/subagents) → SIN escaneo (el parser explora DENTRO
	// del dir de slug, H2: escanearlo como slug crearía la fuente fantasma).
	if j, ok := d.jobDeEvento(watcher.Event{Root: root, Rel: "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d/subagents"}); ok {
		t.Fatalf("rel anidado produjo un escaneo (fantasma hash(\"subagents\")): %+v", j)
	}
	// Rel de primer nivel → escaneo del dir de slug.
	j, ok := d.jobDeEvento(watcher.Event{Root: root, Rel: "proyecto"})
	if !ok {
		t.Fatal("rel de primer nivel no produjo escaneo")
	}
	if j.target != slug {
		t.Fatalf("target = %q, want %q", j.target, slug)
	}
	// Rel vacío (el root mismo) → escaneo del root.
	if j, ok := d.jobDeEvento(watcher.Event{Root: root, Rel: ""}); !ok || j.target != root {
		t.Fatalf("rel vacío: ok=%v target=%q, want root %q", ok, j.target, root)
	}
}

// copiarArbol copia el árbol src → dst (archivos y dirs del fixture).
func copiarArbol(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

// bufferLector abre el buffer readonly y aplica la consulta.
func bufferConteo(t *testing.T, ps paths.PathSet, query string, args ...any) (int, error) {
	t.Helper()
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// TestEventoDirAnidadoSinFuenteFantasma (regresión R1 end-to-end): un evento
// del FS cuyo path es un dir ANIDADO (<uuid>/subagents de claude-code, con el
// subagente YA dentro) NO genera la fuente fantasma hash("subagents")/… y el
// transcript del subagente se cuenta UNA vez bajo la fuente real
// <hash(slug)>/<uuid>/subagents/agent-<id>.jsonl (una sola fila en
// agents/cursors; una sola fuente en samples).
func TestEventoDirAnidadoSinFuenteFantasma(t *testing.T) {
	home := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)

	// Fixture h2-subagents como dir de slug "p1" bajo ~/.claude/projects
	// (root del manifiesto claude-code): 2 sesiones + 2 subagentes.
	src := filepath.Join("..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc", "h2-subagents")
	projects := filepath.Join(home, ".claude", "projects")
	slugDir := filepath.Join(projects, "p1")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copiarArbol(src, slugDir); err != nil {
		t.Fatal(err)
	}

	ps := tmpPathSet(t)
	cfg := config.Defaults()
	// Reconciliación corta: en POSIX el create de un dir anidado puede no
	// reportarse por eventos (hueco del punto 6) — la reconciliación lenta
	// es la vía de detección (R11) y hace el test multiplataforma.
	cfg.Watcher.ReconcileInterval = config.Duration(300 * time.Millisecond)
	// Sin presupuesto: el test aísla el fantasma, no el §1.5.
	cfg.Thresholds.TokensWarn = 0
	cfg.Thresholds.TokensCritical = 0

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Config: &cfg, Paths: &ps})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}()

	// El primer ciclo deja las 4 fuentes del fixture.
	deadline := time.Now().Add(15 * time.Second)
	for {
		n, err := bufferConteo(t, ps, `SELECT count(*) FROM cursors`)
		if err == nil && n >= 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("primer ciclo sin las 4 fuentes del fixture (último err %v)", err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Sesión NUEVA anidada bajo el slug: <uuid2>/ con transcript y
	// <uuid2>/subagents/ con un subagente. El CREATE del dir anidado y un
	// evento posterior sobre el MISMO path (Chtimes, con los archivos YA
	// dentro) son exactamente la señal del bug: evento cuyo path es un dir →
	// el watcher viejo emitía el rel COMPLETO y el daemon escaneaba
	// <uuid2>/subagents como dir de slug → fuente fantasma
	// hash("subagents")/agent-2c8e4d55.jsonl + doble conteo.
	uuid2 := "b2c3d4e5-f6a7-4b2c-9d3e-4f5a6b7c8d9e"
	ses2 := filepath.Join(slugDir, uuid2)
	sub2 := filepath.Join(ses2, "subagents")
	if err := os.MkdirAll(sub2, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, par := range [][2]string{
		{"d4e5f6a7-b8c9-4d4e-8f5a-6b7c8d9e0a1b.jsonl", "../" + uuid2 + ".jsonl"}, // el transcript de raíz vive en el NIVEL del slug (p1)
		{filepath.Join("c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a", "subagents", "agent-2c8e4d55.jsonl"), filepath.Join("subagents", "agent-2c8e4d55.jsonl")},
	} {
		b, err := os.ReadFile(filepath.Join(src, par[0]))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(ses2, filepath.FromSlash(par[1]))
		if err := os.WriteFile(filepath.Clean(dst), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := os.Chtimes(sub2, now, now); err != nil {
		t.Fatal(err)
	}

	// Espera a que las fuentes nuevas estén contadas (create del dir + files
	// + reconcile: todos coalescidos por target, P4).
	key, err := redact.Load(ps.HashKey)
	if err != nil {
		t.Fatal(err)
	}
	properSub := key.HMACProject("p1") + "/" + uuid2 + "/subagents/agent-2c8e4d55.jsonl"
	properSes := key.HMACProject("p1") + "/" + uuid2 + ".jsonl"
	deadline = time.Now().Add(15 * time.Second)
	for {
		n, err := bufferConteo(t, ps, `SELECT count(*) FROM cursors WHERE fuente IN (?, ?)`, properSes, properSub)
		if err == nil && n == 2 {
			break
		}
		if time.Now().After(deadline) {
			if st2, oerr := store.Open(ps.Buffer, store.ModeReadOnly); oerr == nil {
				rows, _ := st2.DB().Query(`SELECT fuente FROM cursors ORDER BY fuente`)
				for rows.Next() {
					var f string
					rows.Scan(&f)
					t.Logf("DEBUG cursor: %s", f)
				}
				rows.Close()
				rows, _ = st2.DB().Query(`SELECT agent_id, count(*) FROM samples GROUP BY agent_id ORDER BY agent_id`)
				for rows.Next() {
					var a string
					var n int
					rows.Scan(&a, &n)
					t.Logf("DEBUG sample: %s x%d", a, n)
				}
				rows.Close()
				st2.Close()
			}
			t.Fatalf("las fuentes nuevas no llegaron al buffer (err %v): ses=%q sub=%q", err, properSes, properSub)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond) // margen: cualquier fantasma ya habría aterrizado (flush del debounce ≤ 500 ms)

	// La fuente real del subagente existe EXACTAMENTE una vez.
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM cursors WHERE fuente = ?`, properSub); err != nil || n != 1 {
		t.Fatalf("cursors de la fuente real del subagente = %d (err %v), want 1", n, err)
	}
	// Un solo agent para esa fuente (sin doble conteo ni fantasma). Identidad
	// v1 (Encargo 7/I1): claude-code:subagente = '<uuid>/<agentId>' (sin
	// fuente-segura en el agent_id).
	agentReal := "claude-code:" + uuid2 + "/2c8e4d55"
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM agents WHERE agent_id = ?`, agentReal); err != nil || n != 1 {
		t.Fatalf("agents de la fuente real = %d (err %v), want 1", n, err)
	}
	// El fantasma hash("subagents")/… JAMÁS existe (cursors NI agents).
	fantasma := key.HMACProject("subagents") + "/"
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM cursors WHERE fuente LIKE ?`, fantasma+"%"); err != nil || n != 0 {
		t.Fatalf("FUENTE FANTASMA hash(\"subagents\") en cursors: %d filas (err %v)", n, err)
	}
	// Fantasma = agentId SIN padre (nativo desnudo) — jamás existe: el
	// id-nativo del subagente SIEMPRE lleva el uuid del padre (I3).
	agentFantasma := "claude-code:2c8e4d55"
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM agents WHERE agent_id = ?`, agentFantasma); err != nil || n != 0 {
		t.Fatalf("AGENTE FANTASMA %q: %d filas (err %v)", agentFantasma, n, err)
	}
	// Y el buffer sigue útil: la muestra del subagente está persistida.
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM samples WHERE agent_id = ?`, agentReal); err != nil || n < 1 {
		t.Fatalf("samples del subagente real = %d (err %v), want ≥ 1", n, err)
	}
}

// TestTormentaEventosUnEscaneoCoalescido (P4): una ráfaga de N eventos del
// -wal de opencode dentro de la ventana de debounce produce UN escaneo
// coalescido (presupuesto <2% CPU bajo tormenta, §9.4/R9) — sin coalescer,
// cada evento dispararía un escaneo completo (78 MB reales) y las muestras
// crecerían N ciclos.
func TestTormentaEventosUnEscaneoCoalescido(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false // SOLO eventos: sin ruido de tick
	// Ventana de debounce GRANDE en el test: los 10 toques de la tormenta
	// quedan garantizados dentro de UNA ventana (default 500 ms, P4 es
	// configurable; aquí se evita el flake de una ventana partida por
	// contención de CPU en la suite completa).
	cfg.Watcher.Debounce = config.Duration(2 * time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Config: &cfg, Paths: &ps})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}()

	// Línea base estable: el primer ciclo dejó sus muestras y no hay eventos
	// pendientes.
	estable := func() (int, bool) {
		n1, err := bufferConteo(t, ps, `SELECT count(*) FROM samples`)
		if err != nil || n1 == 0 {
			return 0, false
		}
		time.Sleep(700 * time.Millisecond) // > debounce: un flush pendiente ya habría aterrizado
		n2, err := bufferConteo(t, ps, `SELECT count(*) FROM samples`)
		if err != nil || n2 != n1 {
			return 0, false
		}
		return n1, true
	}
	var n1 int
	deadline := time.Now().Add(15 * time.Second)
	for {
		var ok bool
		n1, ok = estable()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("línea base de muestras nunca se estabilizó")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// TORMENTA: N toques al -wal (latido O7) dentro de la ventana de debounce.
	wal := filepath.Join(home, ".local", "share", "opencode", "opencode.db-wal")
	for i := 0; i < 10; i++ {
		fh, err := os.OpenFile(wal, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fh.Write([]byte{byte(i)}); err != nil {
			fh.Close()
			t.Fatal(err)
		}
		fh.Close()
	}

	// UN flush coalescido → exactamente un ciclo de muestras extra.
	deadline = time.Now().Add(10 * time.Second)
	var n2 int
	for {
		n2, _ = bufferConteo(t, ps, `SELECT count(*) FROM samples`)
		if n2 >= 2*n1 {
			break
		}
		if time.Now().After(deadline) {
			break // fallará abajo con el detalle
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond) // margen: escaneos tardíos habrían aterrizado
	if final, _ := bufferConteo(t, ps, `SELECT count(*) FROM samples`); final > n2 {
		n2 = final
	}
	if n2 != 2*n1 {
		t.Fatalf("tormenta de 10 eventos produjo %d muestras (base %d): want %d — la ráfaga NO se coalescó a 1 escaneo", n2, n1, 2*n1)
	}
}

// TestRekeyEstadoDedupSobrevivePasada (regresión del fix bb7de7d, H1/C4):
// cicloJSONLTarget rekeya el estado que el parser entrega bajo la clave rel
// a la clave FUENTE-SEGURA <hash(slug)>/<rel> — la MISMA con la que
// cursors guarda el offset — ANTES del Ingest. Sin el rekey (defecto
// detectado en la auditoría §9.4), Ingest persistía bajo la clave rel
// mientras State() buscaba con la clave fuente-segura: el estado jamás se
// reencontraba y los acumulados de sesión se perdían en cada ciclo.
//
// El defecto NO estaba cubierto: el pipeline one-shot del test completo usa
// el fixture opencode/SQLite (sin estado JSONL) y los tests de aggregate
// ingresan ya con claves fuente-segura. Aquí: dos pasadas de
// cicloJSONLTarget sobre el fixture JSONL de claude-code `h1-dedup` —
// tras Ingest el estado es recuperable con la clave de cursors (y NO existe
// bajo la rel cruda), y los acumulados sobreviven el round-trip
// persistir → recargar → segunda pasada (el mismo contenido no duplica:
// los totales coinciden con los de la primera pasada).
func TestRekeyEstadoDedupSobrevivePasada(t *testing.T) {
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("manifiesto claude-code ausente")
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := parse.NewJSONLScan(*m, parse.Thresholds{})
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatal(err)
	}

	// Fixture h1-dedup (el MISMO message.id en 3 líneas con usage que
	// evoluciona: el caso H1 crítico) como dir de slug "p1".
	src := filepath.Join("..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc", "h1-dedup")
	slugDir := filepath.Join(t.TempDir(), "p1")
	if err := copiarArbol(src, slugDir); err != nil {
		t.Fatal(err)
	}
	rels, err := jsonlRels(slugDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 1 {
		t.Fatalf("rels = %v, want 1 (h1-dedup: una sesión)", rels)
	}
	rel := rels[0]
	// La MISMA clave que cursors usa (C4): <hash(slug)>/<rel> — idéntica a
	// la que construye cicloJSONLTarget.
	fuente := fuenteSegura(key, filepath.ToSlash(filepath.Base(slugDir))) + "/" + rel

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	def := config.Defaults()
	dedup := aggregate.NewDedupStateStore(st, "",
		def.Aggregate.DedupStateCap, def.Aggregate.DedupStateTotalCap)
	d := &Daemon{
		store: st, key: key, dedup: dedup,
		baselines: map[string]aggregate.Cumulative{},
		host:      "test-host", // v1.6: agent_locations.host (Run lo fija desde meta)
		// budget a 0: el test aísla el rekey del estado de dedup, no el §1.5.
	}
	hp := &harnessPipeline{man: m, redactor: redactor, jsonl: scan, installed: true}
	ctx := context.Background()
	now := time.Now()

	totales := func(st *parse.JSONLSourceState) parse.JSONLUsage {
		var total parse.JSONLUsage
		for _, u := range st.Usage {
			total = total.Add(u)
		}
		return total
	}
	rollupTokens := func() int64 {
		t.Helper()
		var tok int64
		if err := st.DB().QueryRow(`SELECT COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&tok); err != nil {
			t.Fatal(err)
		}
		return tok
	}

	// PASADA 1: el estado aterriza bajo la clave fuente-segura.
	n1, err := d.cicloJSONLTarget(ctx, hp, slugDir, now)
	if err != nil {
		t.Fatalf("pasada 1: %v", err)
	}
	if n1 == 0 {
		t.Fatal("pasada 1 sin muestras (wiring roto)")
	}
	st1, _ := d.dedup.State(fuente)
	if st1 == nil {
		t.Fatalf("H1/C4: tras Ingest el estado NO es recuperable con la clave fuente-segura %q que cursors usa (Ingest lo persistió bajo la clave rel del parser)", fuente)
	}
	total1 := totales(st1)
	if total1.InputTokens == 0 && total1.OutputTokens == 0 {
		t.Fatalf("estado de la pasada 1 sin usage acumulado: %+v", st1)
	}
	// La clave rel CRUDA del parser no debe existir en el store (el rekey
	// es la única vía de entrada).
	if stRel, _ := d.dedup.State(rel); stRel != nil {
		t.Fatalf("H1/C4: existe entrada bajo la clave rel cruda %q (Ingest SIN rekey)", rel)
	}
	tok1 := rollupTokens()
	if tok1 <= 0 {
		t.Fatalf("rollup sin los acumulados de la pasada 1: %d", tok1)
	}

	// ROUND-TRIP: el estado ya está en las FILAS del buffer (escritura por
	// lote en cada Ingest); el reinicio del daemon simulado = nueva
	// instancia sobre el MISMO buffer (la carga por demanda re-lee las
	// filas al primer toque).
	dedup2 := aggregate.NewDedupStateStore(st, "",
		def.Aggregate.DedupStateCap, def.Aggregate.DedupStateTotalCap)
	stR, _ := dedup2.State(fuente)
	if stR == nil {
		t.Fatalf("el estado no sobrevivió al round-trip bajo la clave fuente-segura %q", fuente)
	}
	if got := totales(stR); got != total1 {
		t.Fatalf("totales tras round-trip = %+v, want %+v", got, total1)
	}
	d.dedup = dedup2

	// PASADA 2: mismo contenido (cursor al final, cero líneas nuevas) — el
	// dedup CONTINÚA: el estado restaurado alimenta la muestra con los
	// acumulados de sesión → delta 0 → los totales NO se suman de nuevo.
	n2, err := d.cicloJSONLTarget(ctx, hp, slugDir, now)
	if err != nil {
		t.Fatalf("pasada 2: %v", err)
	}
	if n2 != n1 {
		t.Fatalf("pasada 2 produjo %d muestras, want %d (una muestra por sesión por pasada, §6.1)", n2, n1)
	}
	st2, _ := d.dedup.State(fuente)
	if st2 == nil {
		t.Fatalf("H1/C4: el estado desapareció tras la segunda pasada (clave %q)", fuente)
	}
	if got := totales(st2); got != total1 {
		t.Fatalf("los acumulados de sesión NO sobrevivieron la segunda pasada: %+v ≠ %+v (el estado no se reencontró por la clave fuente-segura y se re-derivó vacío)", got, total1)
	}
	if got := rollupTokens(); got != tok1 {
		t.Fatalf("rollup creció en la segunda pasada: tokens %d→%d (el mismo contenido no debe sumarse de nuevo, H1)", tok1, got)
	}
}
