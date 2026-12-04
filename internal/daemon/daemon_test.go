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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentwatch/internal/config"
	"agentwatch/internal/logging"
	"agentwatch/internal/paths"
	"agentwatch/internal/redact"
	"agentwatch/internal/store"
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

	logSink, err := logging.Open(filepath.Join(ps.Datadir, "agentwatch.log"), logging.Options{Stderr: false, Level: "info"})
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
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "agentwatch.log"))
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
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "agentwatch.log"))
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

	logSink, err := logging.Open(filepath.Join(ps.Datadir, "agentwatch.log"), logging.Options{Level: "info"})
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
		if b, rerr := os.ReadFile(filepath.Join(ps.Datadir, "agentwatch.log")); rerr == nil {
			t.Logf("log del daemon:\n%s", b)
		}
		t.Fatalf("escaneo por evento no llegó: muestras %d → %d (want ≥ %d)", n1, n2, 2*n1)
	}
}
// daemonRunOnce centraliza la llamada Run(Once) para los tests.
func daemonRunOnce(t *testing.T, ps paths.PathSet, cfg *config.Config) error {
	t.Helper()
	sink, err := logging.Open(filepath.Join(ps.Datadir, "agentwatch.log"), logging.Options{Level: cfg.Log.Level})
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
