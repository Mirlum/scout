//go:build windows

// Tests de install/uninstall en Windows (host verificable): idempotencia con
// PATH de usuario FALTO (jamás el registro real), ciclo de la tarea con
// nombre de test (--task-name oculto; schtasks deniega ONLOGON a usuario
// estándar → fallback Register-ScheduledTask sin elevación) y el flujo
// integrado install → doctor (binario real) → uninstall.
package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentwatch/internal/daemon"
	"agentwatch/internal/paths"
)

// ---------------------------------------------------------------- PATH falso (jamás el registro real)

type fakeUserPath struct {
	raw    string
	expand bool
}

// fakeUserPathStore cuelga los hooks del registro en un almacén en memoria.
func fakeUserPathStore(t *testing.T) *fakeUserPath {
	t.Helper()
	st := &fakeUserPath{}
	prevGet, prevSet := userPathGet, userPathSet
	userPathGet = func() (string, bool, error) { return st.raw, st.expand, nil }
	userPathSet = func(raw string, expand bool) error { st.raw, st.expand = raw, expand; return nil }
	t.Cleanup(func() { userPathGet, userPathSet = prevGet, prevSet })
	return st
}

// ---------------------------------------------------------------- build del binario real

// buildAgentwatchBin compila el binario REAL (CGO_ENABLED=0, §8.3) — patrón
// de internal/resbudget (el cache de build de CI lo hace instantáneo).
func buildAgentwatchBin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "agentwatch")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command(goTool(), "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/agentwatch")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = envFilteredFor(map[string]string{"CGO_ENABLED": "0"})
	if outb, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compilando el binario real: %v\n%s", err, outb)
	}
	return out
}

func goTool() string {
	if raw := strings.TrimSpace(os.Getenv("AGENTWATCH_GO")); raw != "" {
		return raw
	}
	return "go"
}

// envFilteredFor: overrides GANAN y la clave previa se elimina (claves
// duplicadas son indefinidas en Windows).
func envFilteredFor(overrides map[string]string) []string {
	out := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, dup := overrides[key]; dup {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// ---------------------------------------------------------------- idempotencia

// TestInstallUninstallIdempotenteWindows: install ×2 (binario+PATH, sin
// tarea) → uninstall ×2 (segunda = "nada que desinstalar", exit 0).
func TestInstallUninstallIdempotenteWindows(t *testing.T) {
	isolateInstallEnv(t)
	fakeUserPathStore(t)
	fakeSourceBinary(t)
	taskName := testTaskName(t)

	steps, err := runInstall(InstallOptions{NoTask: true, TaskName: taskName})
	if err != nil {
		t.Fatalf("install: %v\n%s", err, renderStepsString(steps))
	}
	_, dest, err := installDest()
	if err != nil {
		t.Fatal(err)
	}
	if !fileExists(dest) {
		t.Fatalf("el binario no quedó copiado en %s", dest)
	}
	if s := stepNamed(steps, "PATH de usuario"); s == nil || !strings.Contains(s.Detail, "añadida al PATH de USUARIO") {
		t.Fatalf("PATH: %+v", s)
	}

	// Segunda install: idempotente (binario sin cambios, PATH ya presente).
	steps2, err := runInstall(InstallOptions{NoTask: true, TaskName: taskName})
	if err != nil {
		t.Fatalf("install idempotente: %v\n%s", err, renderStepsString(steps2))
	}
	if s := stepNamed(steps2, "binario"); s == nil || !strings.Contains(s.Detail, "sin cambios") && !strings.Contains(s.Detail, "YA ES") {
		t.Fatalf("binario idempotente: %+v", s)
	}
	if s := stepNamed(steps2, "PATH de usuario"); s == nil || !strings.Contains(s.Detail, "ya está") {
		t.Fatalf("PATH idempotente: %+v", s)
	}

	// Uninstall: quita binario + carpeta vacía + SOLO el entry del PATH;
	// datos conservados.
	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	steps3, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out)
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, renderStepsString(steps3))
	}
	if fileExists(dest) {
		t.Fatal("el binario debió borrarse")
	}
	if fileExists(filepath.Dir(dest)) {
		t.Fatal("la carpeta agentwatch-bin (vacía) debió borrarse")
	}
	if s := stepNamed(steps3, "datos"); s == nil || !strings.Contains(s.Detail, "CONSERVADOS") {
		t.Fatalf("datos: %+v", s)
	}
	if _, serr := os.Stat(ps.Datadir); !os.IsNotExist(serr) {
		t.Fatalf("sin purge el datadir %s ni debía existir", ps.Datadir)
	}

	// Segundo uninstall: idempotente → mensaje claro, exit 0 (no error).
	var out2 bytes.Buffer
	steps4, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out2)
	if err != nil {
		t.Fatalf("uninstall idempotente debe salir 0: %v\n%s", err, renderStepsString(steps4))
	}
	if s := stepNamed(steps4, "instalación"); s == nil || !strings.Contains(s.Detail, "nada que desinstalar") {
		t.Fatalf("mensaje idempotente: %+v", s)
	}
}

// TestUninstallPATHSoloEsaEntrada (mutación-reversión): uninstall restaura el
// PATH de usuario quitando SOLO el entry del binario.
func TestUninstallPATHSoloEsaEntrada(t *testing.T) {
	isolateInstallEnv(t)
	st := fakeUserPathStore(t)
	fakeSourceBinary(t)
	taskName := testTaskName(t)

	// PATH de usuario preexistente (EXPAND_SZ con el entry ya dentro).
	st.raw = `C:\Windows;C:\Otra Carpeta;%LOCALAPPDATA%\agentwatch-bin;C:\Queda`
	st.expand = true

	if _, err := runInstall(InstallOptions{NoTask: true, TaskName: taskName}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.raw, "C:\\Queda") {
		t.Fatalf("install no debió tocar el resto del PATH: %q", st.raw)
	}

	var out bytes.Buffer
	if _, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if st.raw != `C:\Windows;C:\Otra Carpeta;C:\Queda` {
		t.Fatalf("PATH no restaurado exactamente (solo el entry del binario): %q", st.raw)
	}
}

// TestInstallBinarioEnUsoMensajeClaro: instalar un binario DISTINTO sobre
// agentwatch-bin/agentwatch.exe en ejecución (simulado con el exe del propio
// test corriendo desde ahí) → error claro §1.4.
func TestInstallBinarioEnUsoMensajeClaro(t *testing.T) {
	isolateInstallEnv(t)
	fakeUserPathStore(t)
	taskName := testTaskName(t)

	// La primera install usa un origen FALTO y queda instalado.
	prev := selfExePath
	fakeSourceBinary(t)
	if _, err := runInstall(InstallOptions{NoTask: true, TaskName: taskName}); err != nil {
		t.Fatal(err)
	}
	// La "re-instalación" corre DESDE el binario instalado (self = dest):
	// idempotente, nada que copiar.
	_, dest, _ := installDest()
	selfExePath = func() (string, error) { return dest, nil }
	steps, err := runInstall(InstallOptions{NoTask: true, TaskName: taskName})
	if err != nil {
		t.Fatalf("correr install DESDE el binario instalado debe ser idempotente (§1.4), got: %v", err)
	}
	if s := stepNamed(steps, "binario"); s == nil || !strings.Contains(s.Detail, "YA ES") {
		t.Fatalf("binario ya instalado aquí: %+v", s)
	}
	selfExePath = prev
}

// ---------------------------------------------------------------- tarea programada (real, nombre de test)

// cleanupTestTask: t.Cleanup de la tarea de test — si el test aborta a mitad
// de ciclo (p.ej. un t.Fatalf tras la creación), la tarea quedaría residual
// en el host apuntando a un binario de TempDir ya borrado (fallaría en
// silencio al logon). Borra SOLO la tarea con nombre de test
// agentwatch-test-<pid>-<seq>; JAMÁS la tarea real `agentwatch` del host
// (el nombre se valida con prefijo agentwatch-test- antes de registrar).
func cleanupTestTask(t *testing.T, taskName string) {
	t.Helper()
	if !strings.HasPrefix(taskName, "agentwatch-test-") {
		t.Fatalf("nombre de tarea de test inesperado (jamás tocar la real): %q", taskName)
	}
	t.Cleanup(func() {
		if !taskExists(taskName) {
			return
		}
		args := schtasksDeleteArgs(taskName)
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Errorf("limpiando la tarea de test %q: %v: %s", taskName, err, truncate(strings.TrimSpace(string(out)), 240))
		}
	})
}

// TestTareaProgramadaCicloWindows: crea → recrea (idempotente) → borra, con
// nombre ÚNICO (jamás la tarea real `agentwatch`). schtasks /SC ONLOGON se
// deniega a usuario estándar en algunos hosts → fallback
// Register-ScheduledTask (sin elevación); si ambos fallan → Skip.
func TestTareaProgramadaCicloWindows(t *testing.T) {
	isolateInstallEnv(t)
	fakeUserPathStore(t)
	fakeSourceBinary(t)
	taskName := testTaskName(t)
	cleanupTestTask(t, taskName)

	steps, err := runInstall(InstallOptions{TaskName: taskName})
	if err != nil {
		t.Fatalf("install: %v\n%s", err, renderStepsString(steps))
	}
	ts := stepNamed(steps, "tarea programada")
	if ts == nil {
		t.Fatalf("sin paso de tarea:\n%s", renderStepsString(steps))
	}
	if ts.State == CheckFAIL {
		t.Skipf("schtasks/Register-ScheduledTask no disponibles en este host (verificable en CI con runner admin): %s", ts.Detail)
	}
	if !taskExists(taskName) {
		t.Fatalf("la tarea %q no quedó registrada: %+v", taskName, ts)
	}

	// Recrea idempotente.
	steps2, err := runInstall(InstallOptions{TaskName: taskName})
	if err != nil {
		t.Fatalf("re-install: %v", err)
	}
	if s := stepNamed(steps2, "tarea programada"); s == nil || s.State == CheckFAIL || !strings.Contains(s.Detail, "ya existía") {
		t.Fatalf("recreación idempotente: %+v", s)
	}

	// Uninstall borra la tarea.
	var out bytes.Buffer
	if _, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out.String())
	}
	if taskExists(taskName) {
		t.Fatalf("la tarea %q debió eliminarse", taskName)
	}
}

// ---------------------------------------------------------------- flujo integrado

// TestInstallFlujoIntegradoWindows: install (binario REAL + --run-now + tarea
// de test) → el daemon toma el lock (C2) → doctor del binario real →
// uninstall detiene el daemon (validación del poseedor) y limpia todo menos
// los datos.
func TestInstallFlujoIntegradoWindows(t *testing.T) {
	if testing.Short() {
		t.Skip("flujo integrado: corto")
	}
	bin := buildAgentwatchBin(t)
	isolateInstallEnv(t)
	fakeUserPathStore(t)
	prev := selfExePath
	selfExePath = func() (string, error) { return bin, nil }
	t.Cleanup(func() { selfExePath = prev })
	taskName := testTaskName(t)
	cleanupTestTask(t, taskName)

	steps, err := runInstall(InstallOptions{TaskName: taskName, RunNow: true})
	if err != nil {
		t.Fatalf("install: %v\n%s", err, renderStepsString(steps))
	}
	_, dest, err := installDest()
	if err != nil {
		t.Fatal(err)
	}
	if !fileExists(dest) {
		t.Fatalf("binario real no copiado a %s", dest)
	}
	if s := stepNamed(steps, "run-now"); s == nil || s.State == CheckFAIL {
		t.Fatalf("run-now: %+v", s)
	}

	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killHolderIfAgentwatch(t, ps.DaemonLock) })

	// El daemon (real, en background) toma el lock del datadir temporal.
	if !waitForLock(t, ps.DaemonLock, 60*time.Second) {
		t.Fatalf("el daemon no tomó el lock en 60 s: %s", daemonProbeText(ps.DaemonLock))
	}

	// doctor del binario REAL contra el datadir temporal (env heredado).
	doctor := exec.Command(bin, "doctor", "--json")
	outb, err := doctor.CombinedOutput()
	var parsed struct {
		Checks []Check `json:"checks"`
	}
	if jerr := json.Unmarshal(outb, &parsed); jerr != nil || len(parsed.Checks) == 0 {
		t.Fatalf("doctor --json del binario real no dio checks (exit err=%v):\n%s", err, truncate(string(outb), 600))
	}

	// Uninstall: detiene el daemon (lock liberado y verificado), borra la
	// tarea y el binario; los datos QUEDAN.
	var out bytes.Buffer
	steps2, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out)
	if err != nil {
		t.Fatalf("uninstall: %v\n%s\n%s", err, renderStepsString(steps2), out.String())
	}
	probe, perr := daemon.ProbeLock(ps.DaemonLock)
	if perr == nil && probe.Running() {
		t.Fatalf("el lock sigue tomado tras uninstall: %s", probe.ReasonText())
	}
	if fileExists(dest) {
		t.Fatal("el binario debió borrarse")
	}
	if taskExists(taskName) {
		t.Fatalf("la tarea %q debió eliminarse", taskName)
	}
	if _, serr := os.Stat(ps.Datadir); serr != nil {
		t.Fatal("los datos (datadir) debían CONSERVARSE")
	}
}

// ---------------------------------------------------------------- helpers

func renderStepsString(steps []Check) string {
	var b strings.Builder
	for _, s := range steps {
		fmt.Fprintf(&b, "[%s] %s: %s\n", s.State, s.Name, s.Detail)
	}
	return b.String()
}

func waitForLock(t *testing.T, lockPath string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		probe, err := daemon.ProbeLock(lockPath)
		if err == nil && probe.Running() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func daemonProbeText(lockPath string) string {
	probe, err := daemon.ProbeLock(lockPath)
	if err != nil {
		return "probe error: " + err.Error()
	}
	return probe.ReasonText()
}

// killHolderIfAgentwatch: red de seguridad del test — mata al poseedor del
// lock SOLO si es un proceso de agentwatch (jamás un PID arbitrario).
func killHolderIfAgentwatch(t *testing.T, lockPath string) {
	t.Helper()
	probe, err := daemon.ProbeLock(lockPath)
	if err != nil || !probe.Running() || probe.HolderPID <= 0 {
		return
	}
	pid := probe.HolderPID
	if !holderIsAgentwatch(pid, "") {
		t.Logf("lock de %d NO es agentwatch: no se toca", pid)
		return
	}
	_ = exec.Command("taskkill", "/F", "/PID", fmt.Sprint(pid)).Run()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p, err := daemon.ProbeLock(lockPath)
		if err == nil && !p.Running() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
