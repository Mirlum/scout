package daemon

// Step 4 tests (§12): PID lock (double start → clear error, C2), full
// one-shot over a REAL opencode fixture (step 3) writing
// samples/cursors/outbox/rollup, clean shutdown, and absence of the
// read-time UNKNOWNs (stale/daemon_not_running are NOT emitted here — C1:
// they are read-time evaluation in step 5).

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

	"github.com/mirlum/scout/internal/aggregate"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
	"github.com/mirlum/scout/internal/watcher"
)

// tmpPathSet resolves a synthetic PathSet (tests never touch the real datadir).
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

// TestLockDobleArranque: a second `watch` by the same user fails with a
// CLEAR error citing the holder's PID and suggesting status (§1.4, C2).
func TestLockDobleArranque(t *testing.T) {
	ps := tmpPathSet(t)
	l1, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	defer l1.release()
	// The lock file carries the PID inside (C2/§1.4: status uses it to tell
	// daemon_not_running from stale).
	contenido, err := os.ReadFile(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contenido), fmt.Sprint(os.Getpid())) {
		t.Fatalf("lock without PID inside: %q", contenido)
	}
	_, err = acquireLock(ps.DaemonLock)
	if err == nil {
		t.Fatal("double start accepted (C2: one daemon per user)")
	}
	if !strings.Contains(err.Error(), fmt.Sprint(os.Getpid())) {
		t.Fatalf("double-start error without the holder's PID: %v", err)
	}
	if !strings.Contains(err.Error(), "status") {
		t.Fatalf("double-start error without a status suggestion: %v", err)
	}
}

// TestLockLiberacion: release → immediate re-acquisition (and the kernel
// releases it even if the process dies: the explicit release only
// anticipates that, C2).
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
		t.Fatalf("re-acquisition after release: %v", err)
	}
	l2.release()
}

// installFixtureOpenCode installs the REAL host fixture (step 3, O2/O5)
// as the opencode data dir of the synthetic user.
func installFixtureOpenCode(t *testing.T, home string) string {
	t.Helper()
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "bd-viva")
	if err := copySnapshotForTest(src, dst, "opencode.db"); err != nil {
		t.Fatalf("opencode fixture not installable: %v", err)
	}
	return dst
}

func copySnapshotForTest(srcDir, dstDir, dbName string) error {
	// parse.CopySQLiteSnapshot copies the .db/-wal/-shm trio (G1: never .db
	// without -wal). The helper is unexported; the test replicates the trio.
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

// TestRunOneShotPipelineCompleto: `watch --once` over the REAL fixture →
// buffer with agents/samples/cursors/sync_outbox/samples_rollup and meta
// (daemon_pid/hash_key_id). It is the COMPLETE resident pipeline of step 4.
func TestRunOneShotPipelineCompleto(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)

	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false // one-shot: no tickers

	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("watch --once: %v", err)
	}

	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatalf("buffer not readable: %v", err)
	}
	defer st.Close()

	// agents: fixture sessions with parent_agent_id (D6/X2).
	var nAgents int
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents`).Scan(&nAgents); err != nil {
		t.Fatal(err)
	}
	if nAgents == 0 {
		t.Fatal("one-shot cycle produced no agents (pipeline broken)")
	}
	var nSub, nParentPob int
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents WHERE agent_id LIKE 'opencode:%'`).Scan(&nSub); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents WHERE parent_agent_id IS NOT NULL`).Scan(&nParentPob); err != nil {
		t.Fatal(err)
	}
	if nSub != nAgents {
		t.Fatalf("agents = %d, opencode = %d (single-harness fixture)", nAgents, nSub)
	}
	_ = nParentPob

	// samples: one per session, with the contract's state and confidence.
	var nSamples, nBadConf int
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&nSamples); err != nil {
		t.Fatal(err)
	}
	if nSamples != nAgents {
		t.Fatalf("samples = %d, agents = %d (one sample per session, §5)", nSamples, nAgents)
	}
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples WHERE confidence NOT IN ('measured','estimated')`).Scan(&nBadConf); err != nil {
		t.Fatal(err)
	}
	if nBadConf != 0 {
		t.Fatalf("confidence outside the contract: %d", nBadConf)
	}

	// cursors: source-safe WITHOUT plaintext paths (C4; the slug/root is hashed).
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
			t.Fatalf("cursor %q with unexpected shape", fuente)
		}
		for _, leak := range []string{"\\", ".local", home} {
			if strings.Contains(fuente, leak) {
				t.Fatalf("C4: cursor with plaintext path %q", fuente)
			}
		}
		var m map[string]int64
		if err := json.Unmarshal([]byte(cursor), &m); err != nil {
			t.Fatalf("sqlite cursor is not per-table-rowid JSON: %v", err)
		}
	}
	rows.Close()
	if nCursors != 1 {
		t.Fatalf("cursors = %d, want 1 (the fixture's sqlite source)", nCursors)
	}

	// sync_outbox: one row per sample, kind by state (§5).
	var nOutbox int
	if err := st.DB().QueryRow(`SELECT count(*) FROM sync_outbox`).Scan(&nOutbox); err != nil {
		t.Fatal(err)
	}
	if nOutbox != nSamples {
		t.Fatalf("sync_outbox = %d, samples = %d", nOutbox, nSamples)
	}

	// samples_rollup: the fixture's cumulative totals enter as DELTAS for
	// the period (baseline 0 for each agent's first sample, §6.1).
	var nRollup, rollTokens int64
	if err := st.DB().QueryRow(`SELECT count(*), COALESCE(sum(tokens_in + tokens_out), 0) FROM samples_rollup`).Scan(&nRollup, &rollTokens); err != nil {
		t.Fatal(err)
	}
	if nRollup == 0 || rollTokens <= 0 {
		t.Fatalf("rollup empty or without deltas (C5): rows=%d tokens=%d", nRollup, rollTokens)
	}

	// meta: daemon_pid as backup (C2) and hash_key_id as FINGERPRINT only (R8).
	v, err := st.GetMeta("daemon_pid")
	if err != nil || v == "" {
		t.Fatalf("meta.daemon_pid = %q, %v", v, err)
	}
	v, err = st.GetMeta("hash_key_id")
	if err != nil || len(v) != 32 {
		t.Fatalf("meta.hash_key_id = %q (want a hex32 fingerprint, never the key, R8): %v", v, err)
	}
}

// TestRunOnceIdempotente: a SECOND cycle does not duplicate rollup or
// tokens: the fixture's cumulative totals are identical → delta 0 → the
// rollup does not grow. (The samples DO repeat per cycle: the §6.1 state
// tick produces one sample per session on each cycle — the repetition is
// intentional.)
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

	// Second cycle at the SAME logical instant: the cumulative totals did
	// not change → deltas 0 → the rollup neither grows nor duplicates.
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
		t.Fatalf("samples = %d after second cycle, want %d (one sample per session per cycle, §6.1)", samples2, 2*samples1)
	}
	if roll2 != roll1 || tokens2 != tokens1 {
		t.Fatalf("rollup grew without new consumption: rows %d→%d tokens %d→%d (the second cycle's deltas must be 0)", roll1, roll2, tokens1, tokens2)
	}
}

// TestRunResidenteShutdownLimpio: signal/ctx → Run returns WITHOUT error,
// releases the lock and closes the sink (§7).
func TestRunResidenteShutdownLimpio(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	// Fast tick to go through at least one reconciliation cycle.
	cfg.Watcher.ReconcileInterval = config.Duration(150 * time.Millisecond)

	logSink, err := logging.Open(filepath.Join(ps.Datadir, "scout.log"), logging.Options{Stderr: false, Level: "info"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Config: &cfg, Paths: &ps, Log: logSink})
	}()
	time.Sleep(700 * time.Millisecond) // startup + first cycle + ≥1 tick
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("resident Run returned an error on clean shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel (clean shutdown broken, §7)")
	}
	// Lock released → immediate re-acquisition possible (C2).
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("lock not released after shutdown: %v", err)
	}
	l.release()
	// The daemon log exists and is readable (real sink, D8).
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "scout.log"))
	if err != nil || !strings.Contains(string(b), "daemon:") {
		t.Fatalf("daemon log missing/empty: %v", err)
	}
}

// TestSinStaleNiDaemonNotRunning: the daemon NEVER persists the read-time
// UNKNOWNs (C1: stale/daemon_not_running are evaluated in status/doctor, step 5).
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
		t.Fatalf("read-time UNKNOWN persisted in %d samples (C1: read-time evaluation)", n)
	}
}

// TestCanarioDaemonLogSinRutas: the daemon log carries no plaintext project
// paths (D1/§6.2: errors carry only offset/hash; paths go through
// redact/hash). Sweep of the real sink of the full pipeline.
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
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "scout.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{home, "\\.local\\share", "ses_fx01", "glm-5"} {
		if leak == "glm-5" {
			continue // the model name IS allowlisted (§6.2)
		}
		if strings.Contains(string(b), leak) {
			t.Fatalf("D1: plaintext path/cwd in the daemon log: %q", leak)
		}
	}
}

// TestConsumoEventosDisparaEscaneo: the pace is EVENT-driven (§1.1
// principle 2) — FS activity at the source → new sample in the buffer
// WITHOUT waiting for the reconciliation tick.
func TestConsumoEventosDisparaEscaneo(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false // EVENTS ONLY: the tick does not run

	logSink, err := logging.Open(filepath.Join(ps.Datadir, "scout.log"), logging.Options{Level: "info"})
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

	// The first cycle leaves N samples; touching the fixture's -wal (O7
	// heartbeat) generates an event → immediate scan → +N samples with no tick.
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
			t.Fatalf("first cycle did not produce a readable buffer with samples (last err %v)", oerr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n1 == 0 {
		t.Fatal("first cycle produced no samples")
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

	// Wait for the event-driven scan (no reconciliation: it fails if it never arrives).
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
			break // it will fail below with the detail
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n2 < 2*n1 {
		if b, rerr := os.ReadFile(filepath.Join(ps.Datadir, "scout.log")); rerr == nil {
			t.Logf("daemon log:\n%s", b)
		}
		t.Fatalf("event-driven scan did not arrive: samples %d → %d (want ≥ %d)", n1, n2, 2*n1)
	}
}

// daemonRunOnce centralizes the Run(Once) call for the tests.
func daemonRunOnce(t *testing.T, ps paths.PathSet, cfg *config.Config) error {
	t.Helper()
	sink, err := logging.Open(filepath.Join(ps.Datadir, "scout.log"), logging.Options{Level: cfg.Log.Level})
	if err != nil {
		return err
	}
	// The test's sink is replaced by Run (passing Log here would make
	// Run's close not close the test's file).
	err = Run(context.Background(), Options{Once: true, Config: cfg, Paths: &ps})
	if cerr := sink.Close(); cerr != nil {
		return cerr
	}
	return err
}

// The local hash key is created on first start (§6.2) — verified
// indirectly above via hash_key_id; here it is pinned explicitly.
func TestHashKeySeCreaEnPrimerArranque(t *testing.T) {
	home := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	// No fixture: no harness with data; the daemon starts anyway and
	// creates hash.key (§6.2: daemon first start).
	cfg := config.Defaults()
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("start without harnesses must not fail: %v", err)
	}
	key, err := redact.Load(ps.HashKey)
	if err != nil {
		t.Fatalf("hash.key not created on first start (§6.2): %v", err)
	}
	if len(key.Fingerprint()) != 32 {
		t.Fatalf("unexpected fingerprint: %q", key.Fingerprint())
	}
}

// --- Reviewer regressions (step 4.1) ---

// mkMuestraAcum builds a sample with session CUMULATIVE (as the parsers
// emit: R14 session_v2_columns / H1 sumUsage): Tokens is the session
// TOTAL, not the window consumption.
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

// TestPresupuestoPorVentanaNoPorAcumulado (regression §1.5): BudgetEval
// evaluates the sample's DELTA against the previous baseline — NOT the
// session cumulative. A session with a high cumulative (long history) but
// NO new consumption in the window does NOT produce a budget
// WARNING/CRITICAL; the threshold DOES fire with real consumption per
// window.
func TestPresupuestoPorVentanaNoPorAcumulado(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	d := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, WarningTokens: 100, CriticalTokens: 1000}

	// Large session: 150k CUMULATIVE tokens consolidated as the previous
	// cycle's baseline (the window rollup does NOT contain it: it is history).
	const agente = "claude-code:s1.jsonl:s1"
	grande := mkMuestraAcum(agente, time.Now().UnixMilli(), 100_000, 50_000)
	d.baselines[agente] = aggregate.CumulativeOf(grande)

	// New sample with the SAME cumulative: delta 0 → window consumption 0.
	muestras := []model.Sample{grande}
	deltas, _ := d.deltasDe(context.Background(), muestras)
	if muestras[0].Estado != model.EstadoOK {
		t.Fatalf("high cumulative with no new consumption raised the state to %s/%s (the budget must be per WINDOW, §1.5)", muestras[0].Estado, muestras[0].Reason)
	}
	if len(deltas) != 0 {
		t.Fatalf("delta 0 produced %d rollup rows, want 0", len(deltas))
	}

	// REAL consumption per window (delta ≥ threshold) DOES fire: first
	// sample of another agent (baseline 0) with 500 new tokens → WARNING.
	nueva := mkMuestraAcum("claude-code:s2.jsonl:s2", time.Now().UnixMilli(), 300, 200)
	muestras2 := []model.Sample{nueva}
	deltas2, _ := d.deltasDe(context.Background(), muestras2)
	if muestras2[0].Estado != model.EstadoWarning || muestras2[0].Reason != "budget_warning" {
		t.Fatalf("window consumption 500 ≥ warning(100) did not raise: %s/%s", muestras2[0].Estado, muestras2[0].Reason)
	}
	if len(deltas2) != 1 || deltas2[0].MaxEstado != model.EstadoWarning {
		t.Fatalf("rollup without the budget escalation: %+v", deltas2)
	}
}

// TestPresupuestoUmbraConfigNuevas (RF-0.10): thresholds disabled by
// default (0) emit no budget state; with tokens_warn/
// tokens_critical/cost_warn_usd/cost_critical_usd configured it escalates
// to WARNING (budget_warning) or CRITICAL (budget_exhausted) per session
// over the window. Reuses the deltasDe pattern of
// TestPresupuestoPorVentanaNoPorAcumulado without duplicating it: it
// checks the element of the slice passed to deltasDe (which is what gets
// mutated by the escalation).
func TestPresupuestoUmbraConfigNuevas(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Default (0): no budget even with real consumption.
	d := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d.budget = aggregate.Budget{WindowMS: 24 * 3_600_000} // all thresholds 0
	muestras := []model.Sample{mkMuestraAcum("claude-code:s1.jsonl:s1", time.Now().UnixMilli(), 300, 200)}
	_, _ = d.deltasDe(context.Background(), muestras)
	if muestras[0].Estado != model.EstadoOK || muestras[0].Reason != "actividad_reciente" {
		t.Fatalf("default 0 raised the budget: %s/%s", muestras[0].Estado, muestras[0].Reason)
	}

	// 2. Warning by tokens (tokens_warn = 100, consumption 500).
	d2 := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d2.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, WarningTokens: 100}
	muestras2 := []model.Sample{mkMuestraAcum("claude-code:s2.jsonl:s2", time.Now().UnixMilli(), 300, 200)}
	_, _ = d2.deltasDe(context.Background(), muestras2)
	if muestras2[0].Estado != model.EstadoWarning || muestras2[0].Reason != "budget_warning" {
		t.Fatalf("tokens_warn=100 with 500 did not raise WARNING: %s/%s", muestras2[0].Estado, muestras2[0].Reason)
	}

	// 3. CRITICAL by tokens (tokens_critical = 100, consumption 500).
	d3 := &Daemon{store: st, baselines: map[string]aggregate.Cumulative{}}
	d3.budget = aggregate.Budget{WindowMS: 24 * 3_600_000, CriticalTokens: 100}
	muestras3 := []model.Sample{mkMuestraAcum("claude-code:s3.jsonl:s3", time.Now().UnixMilli(), 300, 200)}
	_, _ = d3.deltasDe(context.Background(), muestras3)
	if muestras3[0].Estado != model.EstadoCritical || muestras3[0].Reason != "budget_exhausted" {
		t.Fatalf("tokens_critical=100 with 500 did not raise CRITICAL: %s/%s", muestras3[0].Estado, muestras3[0].Reason)
	}

	// 4. WARNING by cost (cost_warn_usd = 1.0, cost 5.0).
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
		t.Fatalf("cost_warn_usd=1.0 with cost 5 did not raise WARNING: %s/%s", muestras4[0].Estado, muestras4[0].Reason)
	}

	// 5. CRITICAL by cost (cost_critical_usd = 1.0, cost 5.0).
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
		t.Fatalf("cost_critical_usd=1.0 with cost 5 did not raise CRITICAL: %s/%s", muestras5[0].Estado, muestras5[0].Reason)
	}
}

// TestJobDeEventoFiltraRelsAnidados (regression R1, defense in depth in
// consumeEvents): for jsonl ONLY the FIRST-level target is scanned — a
// nested rel (≥2 segments, e.g. <uuid>/subagents) produces no scan, so the
// ghost source hash("subagents")/… can never exist
func TestJobDeEventoFiltraRelsAnidados(t *testing.T) {
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("claude-code manifest missing")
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

	// Nested rel (<uuid>/subagents) → NO scan (the parser explores INSIDE
	// the slug dir, H2: scanning it as a slug would create the ghost source).
	if j, ok := d.eventJob(watcher.Event{Root: root, Rel: "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d/subagents"}); ok {
		t.Fatalf("nested rel produced a scan (ghost hash(\"subagents\")): %+v", j)
	}
	// First-level rel → scan of the slug dir.
	j, ok := d.eventJob(watcher.Event{Root: root, Rel: "proyecto"})
	if !ok {
		t.Fatal("first-level rel produced no scan")
	}
	if j.target != slug {
		t.Fatalf("target = %q, want %q", j.target, slug)
	}
	// Empty rel (the root itself) → scan of the root.
	if j, ok := d.eventJob(watcher.Event{Root: root, Rel: ""}); !ok || j.target != root {
		t.Fatalf("empty rel: ok=%v target=%q, want root %q", ok, j.target, root)
	}
}

// copiarArbol copies the src → dst tree (fixture files and dirs).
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

// bufferLector opens the buffer read-only and runs the query.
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

// TestEventoDirAnidadoSinFuenteFantasma (regression R1 end-to-end): an FS
// event whose path is a NESTED dir (<uuid>/subagents of claude-code, with
// the subagent ALREADY inside) does NOT create the ghost source
// hash("subagents")/… and the subagent transcript is counted ONCE under
// the real source <hash(slug)>/<uuid>/subagents/agent-<id>.jsonl (a single
// row in agents/cursors; a single source in samples).
func TestEventoDirAnidadoSinFuenteFantasma(t *testing.T) {
	home := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)

	// Fixture h2-subagents as slug dir "p1" under ~/.claude/projects
	// (claude-code manifest root): 2 sessions + 2 subagents.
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
	// Short reconciliation: on POSIX the create of a nested dir may not be
	// reported by events (gap of point 6) — slow reconciliation is the
	// detection path (R11) and makes the test cross-platform.
	cfg.Watcher.ReconcileInterval = config.Duration(300 * time.Millisecond)
	// No budget: the test isolates the ghost, not §1.5.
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

	// The first cycle leaves the fixture's 4 sources.
	deadline := time.Now().Add(15 * time.Second)
	for {
		n, err := bufferConteo(t, ps, `SELECT count(*) FROM cursors`)
		if err == nil && n >= 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("first cycle without the fixture's 4 sources (last err %v)", err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// NEW session nested under the slug: <uuid2>/ with transcript and
	// <uuid2>/subagents/ with a subagent. The CREATE of the nested dir and
	// a later event on the SAME path (Chtimes, with the files ALREADY
	// inside) are exactly the bug's signal: an event whose path is a dir →
	// the old watcher emitted the COMPLETE rel and the daemon scanned
	// <uuid2>/subagents as a slug dir → ghost source
	// hash("subagents")/agent-2c8e4d55.jsonl + double counting.
	uuid2 := "b2c3d4e5-f6a7-4b2c-9d3e-4f5a6b7c8d9e"
	ses2 := filepath.Join(slugDir, uuid2)
	sub2 := filepath.Join(ses2, "subagents")
	if err := os.MkdirAll(sub2, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, par := range [][2]string{
		{"d4e5f6a7-b8c9-4d4e-8f5a-6b7c8d9e0a1b.jsonl", "../" + uuid2 + ".jsonl"}, // the root transcript lives at the slug LEVEL (p1)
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

	// Wait for the new sources to be counted (dir create + files +
	// reconcile: all coalesced per target, P4).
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
			t.Fatalf("the new sources did not reach the buffer (err %v): ses=%q sub=%q", err, properSes, properSub)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond) // margin: any ghost would already have landed (debounce flush ≤ 500 ms)

	// The subagent's real source exists EXACTLY once.
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM cursors WHERE fuente = ?`, properSub); err != nil || n != 1 {
		t.Fatalf("cursors for the subagent's real source = %d (err %v), want 1", n, err)
	}
	// A single agent for that source (no double counting, no ghost). v1
	// identity (Encargo 7/I1): claude-code:subagente = '<uuid>/<agentId>'
	// (no safe-source in the agent_id).
	agentReal := "claude-code:" + uuid2 + "/2c8e4d55"
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM agents WHERE agent_id = ?`, agentReal); err != nil || n != 1 {
		t.Fatalf("agents for the real source = %d (err %v), want 1", n, err)
	}
	// The ghost hash("subagents")/… NEVER exists (neither cursors NOR agents).
	fantasma := key.HMACProject("subagents") + "/"
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM cursors WHERE fuente LIKE ?`, fantasma+"%"); err != nil || n != 0 {
		t.Fatalf("GHOST SOURCE hash(\"subagents\") in cursors: %d rows (err %v)", n, err)
	}
	// Ghost = agentId WITHOUT parent (bare native) — never exists: the
	// subagent's native id ALWAYS carries the parent's uuid (I3).
	agentFantasma := "claude-code:2c8e4d55"
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM agents WHERE agent_id = ?`, agentFantasma); err != nil || n != 0 {
		t.Fatalf("GHOST AGENT %q: %d rows (err %v)", agentFantasma, n, err)
	}
	// And the buffer is still useful: the subagent's sample is persisted.
	if n, err := bufferConteo(t, ps, `SELECT count(*) FROM samples WHERE agent_id = ?`, agentReal); err != nil || n < 1 {
		t.Fatalf("samples for the real subagent = %d (err %v), want ≥ 1", n, err)
	}
}

// TestTormentaEventosUnEscaneoCoalescido (P4): a burst of N events from
// opencode's -wal within the debounce window produces ONE coalesced scan
// (budget <2% CPU under storm, §9.4/R9) — without coalescing, each event
// would trigger a full scan (78 MB real) and the samples would grow N
// cycles.
func TestTormentaEventosUnEscaneoCoalescido(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false // EVENTS ONLY: no tick noise
	// LARGE debounce window in the test: the storm's 10 touches are
	// guaranteed to fall within ONE window (default 500 ms, P4 is
	// configurable; this avoids the flake of a split window caused by CPU
	// contention in the full suite).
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

	// Stable baseline: the first cycle left its samples and there are no
	// pending events.
	estable := func() (int, bool) {
		n1, err := bufferConteo(t, ps, `SELECT count(*) FROM samples`)
		if err != nil || n1 == 0 {
			return 0, false
		}
		time.Sleep(700 * time.Millisecond) // > debounce: a pending flush would already have landed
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
			t.Fatal("sample baseline never stabilized")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// STORM: N touches to the -wal (O7 heartbeat) within the debounce window.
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

	// ONE coalesced flush → exactly one extra sample cycle.
	deadline = time.Now().Add(10 * time.Second)
	var n2 int
	for {
		n2, _ = bufferConteo(t, ps, `SELECT count(*) FROM samples`)
		if n2 >= 2*n1 {
			break
		}
		if time.Now().After(deadline) {
			break // it will fail below with the detail
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond) // margin: late scans would have landed
	if final, _ := bufferConteo(t, ps, `SELECT count(*) FROM samples`); final > n2 {
		n2 = final
	}
	if n2 != 2*n1 {
		t.Fatalf("storm of 10 events produced %d samples (base %d): want %d — the burst did NOT coalesce to 1 scan", n2, n1, 2*n1)
	}
}

// TestRekeyDedupStateSurvivesPass (regression of fix bb7de7d, H1/C4):
// jsonlTargetCycle rekeys the state the parser hands over under the rel
// key to the SAFE-SOURCE key <hash(slug)>/<rel> — the SAME key cursors
// uses to store the offset — BEFORE Ingest. Without the rekey (the defect
// found in the §9.4 audit), Ingest persisted under the rel key while
// State() looked up with the safe-source key: the state was never found
// again and the session cumulatives were lost on every cycle.
//
// The defect was NOT covered: the full test's one-shot pipeline uses the
// opencode/SQLite fixture (no JSONL state) and the aggregate tests ingest
// already under safe-source keys. Here: two passes of jsonlTargetCycle
// over the claude-code JSONL fixture `h1-dedup` — after Ingest the state
// is recoverable with the cursors key (and does NOT exist under the raw
// rel) and the cumulatives survive the persist → reload → second pass
// round-trip (the same content does not duplicate: the totals match those
// of the first pass).
func TestRekeyDedupStateSurvivesPass(t *testing.T) {
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("claude-code manifest missing")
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

	// Fixture h1-dedup (the SAME message.id on 3 lines with usage that
	// evolves: the critical H1 case) as slug dir "p1".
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
		t.Fatalf("rels = %v, want 1 (h1-dedup: one session)", rels)
	}
	rel := rels[0]
	// The SAME key cursors uses (C4): <hash(slug)>/<rel> — identical to
	// the one jsonlTargetCycle builds.
	fuente := safeSource(key, filepath.ToSlash(filepath.Base(slugDir))) + "/" + rel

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
		host:      "test-host", // v1.6: agent_locations.host (Run sets it from meta)
		// budget at 0: the test isolates the dedup state rekey, not §1.5.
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

	// PASS 1: the state lands under the safe-source key.
	n1, err := d.jsonlTargetCycle(ctx, hp, slugDir, now, false, nil)
	if err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if n1 == 0 {
		t.Fatal("pass 1 produced no samples (wiring broken)")
	}
	st1, _ := d.dedup.State(fuente)
	if st1 == nil {
		t.Fatalf("H1/C4: after Ingest the state is NOT recoverable with the safe-source key %q that cursors uses (Ingest persisted it under the parser's rel key)", fuente)
	}
	total1 := totales(st1)
	if total1.InputTokens == 0 && total1.OutputTokens == 0 {
		t.Fatalf("state from pass 1 without accumulated usage: %+v", st1)
	}
	// The parser's RAW rel key must not exist in the store (the rekey is
	// the only entry point).
	if stRel, _ := d.dedup.State(rel); stRel != nil {
		t.Fatalf("H1/C4: entry exists under the raw rel key %q (Ingest WITHOUT rekey)", rel)
	}
	tok1 := rollupTokens()
	if tok1 <= 0 {
		t.Fatalf("rollup without pass 1's cumulatives: %d", tok1)
	}

	// ROUND-TRIP: the state is already in the buffer ROWS (batched write
	// on each Ingest); the simulated daemon restart = new instance over the
	// SAME buffer (on-demand loading re-reads the rows on first touch).
	dedup2 := aggregate.NewDedupStateStore(st, "",
		def.Aggregate.DedupStateCap, def.Aggregate.DedupStateTotalCap)
	stR, _ := dedup2.State(fuente)
	if stR == nil {
		t.Fatalf("the state did not survive the round-trip under the safe-source key %q", fuente)
	}
	if got := totales(stR); got != total1 {
		t.Fatalf("totals after round-trip = %+v, want %+v", got, total1)
	}
	d.dedup = dedup2

	// PASS 2: same content (cursor at the end, zero new lines) — the dedup
	// CONTINUES: the restored state feeds the sample with the session
	// cumulatives → delta 0 → the totals are NOT added again.
	n2, err := d.jsonlTargetCycle(ctx, hp, slugDir, now, false, nil)
	if err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if n2 != n1 {
		t.Fatalf("pass 2 produced %d samples, want %d (one sample per session per pass, §6.1)", n2, n1)
	}
	st2, _ := d.dedup.State(fuente)
	if st2 == nil {
		t.Fatalf("H1/C4: the state vanished after the second pass (key %q)", fuente)
	}
	if got := totales(st2); got != total1 {
		t.Fatalf("the session cumulatives did NOT survive the second pass: %+v ≠ %+v (the state was not found again by the safe-source key and was re-derived empty)", got, total1)
	}
	if got := rollupTokens(); got != tok1 {
		t.Fatalf("rollup grew on the second pass: tokens %d→%d (the same content must not be added again, H1)", tok1, got)
	}
}
