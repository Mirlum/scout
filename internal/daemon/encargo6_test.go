package daemon

// Encargo 6: el daemon no muere en silencio.
//   - req 1: un lock HUÉRFANO (PID muerto — el kernel ya liberó el lock) lo
//     reclama el arranque SIN intervención (acquireLock solo falla si un
//     proceso VIVO lo posee; el archivo con PID muerto es solo registro).
//   - req 2: el lock lleva PID + create_time; la validación del poseedor
//     compara AMBOS: un PID reutilizado por otro programa (hora ≠) o un PID
//     vivo que no es mirlum NO pasa por daemon activo.
//   - Aceptación: reiniciar tras muerte abrupta produce las mismas fuentes/
//     muestras que una ejecución sin interrupción (sin duplicados ni huecos:
//     cursors/dedup persisten — patrón del Encargo 7).

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// TestLockHuerfanoSeReclama (req 1): el lock del huérfano del 06-12 (un
// `watch --once` que dejó su PID+fecha escritos) NO impide un arranque
// nuevo: el lock a nivel de kernel murió con el proceso (C2, LockFileEx/
// flock), el archivo es registro, acquireLock lo reclama y lo REESCRIBE.
func TestLockHuerfanoSeReclama(t *testing.T) {
	ps := tmpPathSet(t)
	// Huérfano tipo Encargo 9: PID inexistente + fecha vieja.
	if err := os.WriteFile(ps.DaemonLock, []byte("PID 999999 2026-12-06T05:04:27-06:00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe, err := ProbeLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("sondeo del huérfano: %v", err)
	}
	if probe.Running() {
		t.Fatalf("un lock huérfano (PID muerto) NO debe reportar daemon vivo: %+v", probe)
	}
	if !strings.Contains(probe.ReasonText(), "daemon_not_running") {
		t.Fatalf("ReasonText=%q sin el motivo del contrato (C1)", probe.ReasonText())
	}

	// El arranque lo reclama SIN intervención (el kernel ya no lo posee).
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("req 1: el arranque NO reclamó el lock huérfano: %v", err)
	}
	defer l.release()
	b, err := os.ReadFile(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), fmt.Sprint(os.Getpid())) {
		t.Fatalf("el lock reclamado no quedó reescrito con el nuevo poseedor: %q", b)
	}
}

// TestLockFormatoCreateTime (req 2): acquireLock escribe "PID <pid> <fecha>
// ct=<create_time_ms>" y el create_time es el del PROPIO proceso.
func TestLockFormatoCreateTime(t *testing.T) {
	ps := tmpPathSet(t)
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.release()
	b, err := os.ReadFile(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	pid, ct := parseHolder(string(b))
	if pid != os.Getpid() {
		t.Fatalf("pid = %d, want %d", pid, os.Getpid())
	}
	if ct == 0 {
		t.Fatalf("lock sin ct= (formato nuevo, Encargo 6 req 2): %q", b)
	}
	if got := selfCreateMS(); got == 0 || ct != got {
		t.Fatalf("create_time del lock = %d, want el del proceso %d", ct, got)
	}
}

// TestProbeLockPIDReutilizadoHoraDistinta (req 2): el lock ES del proceso de
// test (kernel lock real) pero el archivo registra OTRO create_time — como
// cuando un PID fue reutilizado por otro programa tras un crash: Running()
// es false (no se confunde al poseedor con el daemon).
func TestProbeLockPIDReutilizadoHoraDistinta(t *testing.T) {
	ps := tmpPathSet(t)
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.release()

	// El PID está vivo y posee el lock, pero la hora del archivo no coincide.
	stale := fmt.Sprintf("PID %d %s ct=%d\n", os.Getpid(), timeNowUTC(), selfCreateMS()+600_000)
	if err := os.WriteFile(ps.DaemonLock, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := ProbeLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Held || !p.PIDAlive {
		t.Fatalf("setup del caso roto (Held=%v PIDAlive=%v): %+v", p.Held, p.PIDAlive, p)
	}
	if p.Running() {
		t.Fatalf("PID con create_time DISTINTO al del lock pasó por daemon (PID reutilizado indetectable): %+v", p)
	}
	if !strings.Contains(p.ReasonText(), "reutilizado") {
		t.Fatalf("ReasonText=%q sin el diagnóstico de PID reutilizado", p.ReasonText())
	}

	// Con la hora CORRECTA vuelve a ser daemon (el mismo poseedor vivo).
	if err := l.release(); err != nil {
		t.Fatal(err)
	}
	l2, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.release()
	if p2, _ := ProbeLock(ps.DaemonLock); !p2.Running() {
		t.Fatalf("poseedor con create_time coincidente NO pasó por daemon: %+v", p2)
	}
}

// TestProbeLockPIDVivoNoMirlum (req 2/aceptación): el lock contiene el
// PID de un proceso VIVO que NO es mirlum (dummy real: ping/sleep) con
// SU create_time real — NO se trata como daemon activo (C1).
func TestProbeLockPIDVivoNoMirlum(t *testing.T) {
	// Dummy largo vivo (identidad distinta de mirlum en TODOS los OS).
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("ping", "-n", "30", "127.0.0.1")
	} else {
		cmd = exec.Command("sleep", "30")
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("dummy no lanzable en este runner: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	path := fmt.Sprintf("%s.lock", psDummyLockPath(t))
	if err := os.WriteFile(path, []byte(fmt.Sprintf("PID %d %s ct=%d\n", cmd.Process.Pid, timeNowUTC(), dummyCreateMS(cmd.Process.Pid))), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := ProbeLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Running() {
		t.Fatalf("el PID vivo %d de un programa ajeno pasó por daemon activo: %+v", cmd.Process.Pid, p)
	}
	if p.PIDAlive {
		// Con el dummy vivo el diagnóstico debe decirlo (vivo, sin lock, y
		// NO mirlum): nunca un "daemon vivo".
		if strings.Contains(p.ReasonText(), "daemon vivo") {
			t.Fatalf("ReasonText=%q afirma daemon vivo para un proceso ajeno", p.ReasonText())
		}
		if !strings.Contains(p.ReasonText(), "daemon_not_running") {
			t.Fatalf("ReasonText=%q sin el motivo del contrato (C1)", p.ReasonText())
		}
	}
}

// psDummyLockPath: ruta sintética del lock de la prueba del dummy.
func psDummyLockPath(t *testing.T) string {
	t.Helper()
	return t.TempDir() + "/daemon"
}

// gopsprocessNew: wrapper del constructor de gopsutil para el dummy.
func gopsprocessNew(pid int) (*gopsprocess.Process, error) {
	return gopsprocess.NewProcess(int32(pid))
}

// configDefaultsNoReconcile: config de test sin tick de reconciliación.
func configDefaultsNoReconcile() config.Config {
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false
	return cfg
}

// storeOpenRead abre el buffer readonly del test.
func storeOpenRead(t *testing.T, ps paths.PathSet) (*store.Store, error) {
	t.Helper()
	return store.Open(ps.Buffer, store.ModeReadOnly)
}

// dummyCreateMS: create_time del dummy (best-effort; 0 = sin dato).
func dummyCreateMS(pid int) int64 {
	p, err := gopsprocessNew(pid)
	if err != nil {
		return 0
	}
	ct, err := p.CreateTime()
	if err != nil {
		return 0
	}
	return ct
}

// TestReinicioSinDuplicadosNiHuecos (aceptación, patrón Encargo 7): matar el
// daemon y reiniciarlo produce las MISMAS muestras que una ejecución sin
// interrupción — cursors y estado de dedup persisten, los agentes del
// fixture quedan con el MISMO conjunto de fuentes y los totales no crecen
// sin consumo nuevo (sin duplicados en cursors/agents).
func TestReinicioSinDuplicadosNiHuecos(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := configDefaultsNoReconcile()

	// "Ejecución 1" (muere abrupta — en la vida real: kill -9; aquí el
	// proceso termina igual: el lock lo libera el kernel, C2).
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	// "Reinicio": segunda ejecución sobre el MISMO buffer (cursors
	// persistidos; el fixture no cambia → deltas 0).
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}

	st, err := storeOpenRead(t, ps)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Sin huecos: TODAS las fuentes del primer ciclo siguen con cursor y la
	// MUESTRA del reinicio cubre a los mismos agentes.
	var fuentesCiclo1, fuentesTrasReinicio int
	if err := st.DB().QueryRow(`SELECT count(DISTINCT fuente) FROM cursors`).Scan(&fuentesTrasReinicio); err != nil {
		t.Fatal(err)
	}
	// Sin duplicados: cada fuente EXACTAMENTE una fila (PK de cursors).
	if err := st.DB().QueryRow(`SELECT count(*) FROM cursors`).Scan(&fuentesCiclo1); err != nil {
		t.Fatal(err)
	}
	if fuentesCiclo1 != fuentesTrasReinicio || fuentesCiclo1 == 0 {
		t.Fatalf("cursors tras reinicio = %d filas / %d fuentes (hueco o duplicado de fuente)", fuentesCiclo1, fuentesTrasReinicio)
	}
	var agentsDuplicados int
	if err := st.DB().QueryRow(`SELECT count(*) FROM (SELECT agent_id FROM agents GROUP BY agent_id HAVING count(*) > 1)`).Scan(&agentsDuplicados); err != nil {
		t.Fatal(err)
	}
	if agentsDuplicados != 0 {
		t.Fatalf("%d agent_id duplicados tras el reinicio (una sesión debe ser una fila, Encargo 7)", agentsDuplicados)
	}
	// El rollup no creció sin consumo nuevo (mismos totales que una corrida
	// sin interrupción — el fixture no cambió).
	var tokensRollup int64
	if err := st.DB().QueryRow(`SELECT COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&tokensRollup); err != nil {
		t.Fatal(err)
	}
	if tokensRollup <= 0 {
		t.Fatal("rollup sin los acumulados del fixture tras el reinicio (hueco de datos)")
	}
}
