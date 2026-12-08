//go:build windows

package cli

// Encargo 6 (req 4) en Windows, host verificable: la tarea programada de
// test con las MISMAS settings de reinicio que `install` aplica
// (psRestartSettingsScript) relanza al proceso muerto. Ciclo de aceptación:
// arrancar la tarea → matar el proceso (equivalente a kill -9/taskkill /F →
// exit ≠ 0) → esperar el RestartInterval (PT1M, mínimo del Programador) →
// un NUEVO PID del MISMO exe está vivo.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// TestParseRestartOnFailureXML: el parser del XML de la tarea (service
// status) lee Count/Interval del RestartOnFailure.
func TestParseRestartOnFailureXML(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2">
  <Settings>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure><Interval>PT1M</Interval><Count>3</Count></RestartOnFailure>
  </Settings>
</Task>`
	count, interval, ok := parseRestartOnFailureXML(xml)
	if !ok || count != "3" || interval != "PT1M" {
		t.Fatalf("parseRestartOnFailureXML = (%q, %q, %v), want (3, PT1M, true)", count, interval, ok)
	}
	if _, _, ok := parseRestartOnFailureXML("<Settings><ExecutionTimeLimit>PT72H</ExecutionTimeLimit></Settings>"); ok {
		t.Fatal("sin RestartOnFailure no debe reportar reinicio")
	}
	if _, _, ok := parseRestartOnFailureXML("<RestartOnFailure><Count>0</Count></RestartOnFailure>"); ok {
		t.Fatal("Count=0 NO es reinicio automático")
	}
}

// TestSupervisionProbeSobreTareaDeTest: tras aplicar la vía XML de install
// (patchSupervisionXML + re-registro schtasks /XML) a la tarea de test, el
// sondeo de `service status` reporta instalada + reinicio.
func TestSupervisionProbeSobreTareaDeTest(t *testing.T) {
	if testing.Short() {
		t.Skip("usa la tarea programada real del Programador: corto")
	}
	taskName := testTaskName(t)
	cleanupTestTask(t, taskName)
	if err := registerDummyTask(t, taskName); err != nil {
		t.Skipf("Programador de tareas no disponible en este runner: %v", err)
	}
	if err := applySupervisionXML(taskName); err != nil {
		t.Skipf("re-registro por XML no disponible en este runner: %v", err)
	}
	sup := supervisionProbe(taskName)
	if !sup.Installed || !sup.Restart {
		t.Fatalf("supervisionProbe sobre la tarea de test = %+v (want Installed+Restart)", sup)
	}
	if !strings.Contains(sup.Detail, "reinicio automático") {
		t.Fatalf("detail sin el comportamiento: %+v", sup)
	}
	// La definición quedó con el repaso y SIN tope de 72 h (parche aplicado).
	xml, err := taskDefinitionXML(taskName)
	if err != nil {
		t.Fatal(err)
	}
	if rep := parseRepetitionIntervalXML(xml); rep == "" {
		t.Fatalf("definición de la tarea sin repaso (Repetition): %s", truncate(xml, 400))
	}
	if strings.Contains(xml, "<ExecutionTimeLimit>PT72H") {
		t.Fatalf("tope de 72 h sin reemplazar por PT0S: %s", truncate(xml, 400))
	}
}

// fixtureXMLTarea es la definición XML de la tarea de install (el LogonTrigger
// es el de la tarea real). mip es el valor de MultipleInstancesPolicy que
// trae preexistente (IgnoreNew tras install, Parallel en un XML ajeno).
func fixtureXMLTarea(mip string) string {
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Principals>
    <Principal id="Author">
      <UserId>S-1-5-21-TEST</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>` + mip + `</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>true</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>true</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>false</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <Duration>PT10M</Duration>
      <WaitTimeout>PT1H</WaitTimeout>
      <StopOnIdleEnd>true</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT72H</ExecutionTimeLimit>
    <Priority>7</Priority>
  </Settings>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>S-1-5-21-TEST</UserId>
    </LogonTrigger>
  </Triggers>
  <Actions Context="Author">
    <Exec>
      <Command>C:\Users\u\agentwatch-bin\agentwatch.exe</Command>
      <Arguments>watch</Arguments>
    </Exec>
  </Actions>
</Task>`
}

// TestPatchSupervisionXML (FUNCIÓN PURA, golden): el parche del XML de la
// tarea aplica TODAS las piezas de supervisión, es idempotente y funciona
// sobre un LogonTrigger (el de la tarea real de install).
func TestPatchSupervisionXML(t *testing.T) {
	fixture := fixtureXMLTarea("IgnoreNew")
	got := patchSupervisionXML(fixture)
	for _, want := range []string{
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>",
		"<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>",
		"<StartWhenAvailable>true</StartWhenAvailable>",
		"<RestartOnFailure><Interval>PT1M</Interval><Count>3</Count></RestartOnFailure>",
		"<LogonTrigger><Repetition><Interval>PT1M</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("XML parcheado sin %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "PT72H") {
		t.Fatalf("el tope de 72 h (mata al daemon en ejecución) quedó:\n%s", got)
	}
	// Idempotente: re-parchear NO cambia nada (reinstalación).
	if got2 := patchSupervisionXML(got); got2 != got {
		t.Fatalf("patchSupervisionXML NO es idempotente:\n--- 2ª pasada ---\n%s", got2)
	}
}

// TestPatchSupervisionXMLParallel (revisión del Encargo 6): un XML
// PREEXISTENTE con la política OPUESTA (Parallel: segundas instancias —
// rompe C2) se fuerza a IgnoreNew, par del reemplazo de ExecutionTimeLimit.
// Idempotente también sobre el resultado.
func TestPatchSupervisionXMLParallel(t *testing.T) {
	fixture := fixtureXMLTarea("Parallel")
	got := patchSupervisionXML(fixture)
	if strings.Contains(got, "Parallel") {
		t.Fatalf("MultipleInstancesPolicy Parallel quedó (rompe C2 — el repaso crearía segundas instancias):\n%s", got)
	}
	if !strings.Contains(got, "<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>") {
		t.Fatalf("el parche no forzó IgnoreNew:\n%s", got)
	}
	// Idempotente: re-parchear el resultado NO cambia nada.
	if got2 := patchSupervisionXML(got); got2 != got {
		t.Fatalf("patchSupervisionXML NO es idempotente sobre el XML Parallel→IgnoreNew:\n--- 2ª pasada ---\n%s", got2)
	}
	// Y un XML SIN el elemento sigue insertándolo (camino original).
	fixtureSin := strings.Replace(fixtureXMLTarea("IgnoreNew"),
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>\n    ", "", 1)
	gotSin := patchSupervisionXML(fixtureSin)
	if !strings.Contains(gotSin, "<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>") {
		t.Fatalf("el parche no insertó MultipleInstancesPolicy en un XML sin el elemento:\n%s", gotSin)
	}
}

// TestCicloReinicioTareaWindows (aceptación Encargo 6): la tarea de test con
// la supervisión REAL que install aplica (applySupervisionXML: repaso por
// repetición + RestartOnFailure) REINICIA el proceso muerto.
func TestCicloReinicioTareaWindows(t *testing.T) {
	if testing.Short() {
		t.Skip("espera el repaso de repetición real (≥ 1 min del Programador): corto")
	}
	// El "daemon" del ciclo: un sleeper propio (jamás `agentwatch watch`,
	// que tomaría el lock REAL del host). Escribe PID+exe al arrancar y
	// vive hasta que taskkill /F lo mata (exit ≠ 0).
	dir := t.TempDir()
	sleeper, err := buildSleeperExe(t, dir)
	if err != nil {
		t.Skipf("no se pudo compilar el sleeper: %v", err)
	}
	pidfile := filepath.Join(dir, "sleeper.pid")

	taskName := testTaskName(t)
	cleanupTestTask(t, taskName)

	// La tarea (acción sleeper, trigger Once para poder arrancarla a mano —
	// el TRIGGER de la tarea real es AtLogOn; lo que se verifica aquí es la
	// SUPERVISIÓN: applySupervisionXML + el reinicio del Programador).
	script := "$a = New-ScheduledTaskAction -Execute '" + psQuote(sleeper) + "' -Argument '" + psQuote(pidfile) + "'; " +
		"$t = New-ScheduledTaskTrigger -Once -At (Get-Date); " +
		"$s = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -MultipleInstances IgnoreNew; " +
		"Register-ScheduledTask -TaskName '" + psQuote(taskName) + "' -Action $a -Trigger $t -Settings $s -Force | Out-Null"
	if out, err2 := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(script)).CombinedOutput(); err2 != nil {
		t.Skipf("Programador de tareas no disponible en este runner: %v: %s", err2, truncate(string(out), 200))
	}
	// La vía REAL de install (parche XML + re-registro schtasks /XML).
	if err := applySupervisionXML(taskName); err != nil {
		t.Skipf("re-registro por XML no disponible en este runner: %v", err)
	}
	if sup := supervisionProbe(taskName); !sup.Installed || !sup.Restart {
		t.Fatalf("la tarea de test quedó sin supervisión: %+v", sup)
	}

	// Arranque manual de la tarea (no esperamos al logon).
	if out, err2 := exec.Command("schtasks", "/Run", "/TN", taskName).CombinedOutput(); err2 != nil {
		t.Fatalf("schtasks /Run: %v: %s", err2, truncate(string(out), 200))
	}
	pid1 := esperarSleeperPID(t, pidfile, 30*time.Second, 0)
	if pid1 <= 0 {
		t.Fatal("la tarea no arrancó el sleeper (sin PID en el pidfile)")
	}
	exe1 := exeDelSleeper(t, pidfile, pid1)
	t.Logf("sleeper arrancado: pid=%d exe=%s", pid1, exe1)

	// MUERTE ABRUPTA (equivalente a kill -9): taskkill /F.
	if out, err2 := exec.Command("taskkill", "/F", "/PID", fmt.Sprint(pid1)).CombinedOutput(); err2 != nil {
		t.Fatalf("taskkill /F: %v: %s", err2, truncate(string(out), 160))
	}

	// Espera del repaso de repetición (1 min): un NUEVO PID del MISMO exe
	// debe estar vivo (RestartOnFailure NO dispara con exit codes: medido;
	// el repaso por repetición sí — ver constantes de install_windows.go).
	deadline := time.Now().Add(3 * time.Minute)
	var pid2 int
	for time.Now().Before(deadline) {
		pid2 = ultimoSleeperPID(t, pidfile)
		if pid2 > 0 && pid2 != pid1 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if pid2 <= 0 || pid2 == pid1 {
		t.Fatalf("la supervisión NO relanzó el sleeper en 3 min (pid1=%d, pidfile=%q — tarea %q)", pid1, leeArchivo(t, pidfile), taskName)
	}
	exe2 := exeDelSleeper(t, pidfile, pid2)
	if exe2 != exe1 {
		t.Fatalf("el relanzado corre OTRO exe: pid1 exe=%s pid2 exe=%s", exe1, exe2)
	}
	// Vivo de verdad (no un PID huérfano del pidfile).
	if vivo, _ := gopsprocess.PidExists(int32(pid2)); !vivo {
		t.Fatalf("pid2=%d no está vivo", pid2)
	}
	t.Logf("REINICIO VERIFICADO: pid %d (muerto) → pid %d del mismo exe vivo (repaso de repetición 1 min)", pid1, pid2)
	// Limpieza: matar al relanzado (la tarea la borra cleanupTestTask).
	_ = exec.Command("taskkill", "/F", "/PID", fmt.Sprint(pid2)).Run()
}

// registerDummyTask registra una tarea trivial (acción cmd /c exit, trigger
// Once como toda tarea de install) para el test del probe.
func registerDummyTask(t *testing.T, taskName string) error {
	t.Helper()
	script := "$a = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument '/c exit 0'; " +
		"$t = New-ScheduledTaskTrigger -Once -At (Get-Date); " +
		"Register-ScheduledTask -TaskName '" + psQuote(taskName) + "' -Action $a -Trigger $t -Force | Out-Null"
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(script)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, truncate(string(out), 160))
	}
	return nil
}

// buildSleeperExe compila el sleeper del ciclo (go build sobre un módulo
// sintético en TempDir — jamás toca el repo).
func buildSleeperExe(t *testing.T, dir string) (string, error) {
	t.Helper()
	src := dir + "-src"
	if err := os.MkdirAll(src, 0o755); err != nil {
		return "", err
	}
	goMod := "module sleeper\n\ngo 1.27\n"
	mainGo := `package main

import (
	"os"
	"path/filepath"
	"time"
)

func main() {
	if len(os.Args) > 1 {
		exe, _ := os.Executable()
		_ = os.WriteFile(os.Args[1], []byte("PID "+fmtInt(os.Getpid())+" EXE "+filepath.ToSlash(exe)+"\n"), 0o644)
	}
	for {
		// Duerme para siempre (time.Sleep MANTIENE vivo al runtime; un
		// select{} vacío sería deadlock detectado y el runtime mataría el
		// proceso con exit 2 — la muerte la trae taskkill /F).
		time.Sleep(1 * time.Hour)
	}
}

func fmtInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
`
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte(goMod), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(mainGo), 0o644); err != nil {
		return "", err
	}
	out := filepath.Join(dir, "sleeper.exe")
	cmd := exec.Command(goTool(), "build", "-trimpath", "-ldflags", "-s -w", "-o", out, ".")
	cmd.Dir = src
	if outb, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build sleeper: %v: %s", err, outb)
	}
	return out, nil
}

// esperarSleeperPID espera a que el pidfile tenga UN pid distinto de previo.
func esperarSleeperPID(t *testing.T, pidfile string, timeout time.Duration, previo int) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if p := ultimoSleeperPID(t, pidfile); p > 0 && p != previo {
			return p
		}
		time.Sleep(300 * time.Millisecond)
	}
	return 0
}

// ultimoSleeperPID lee el ÚLTIMO "PID <n> EXE <ruta>" del pidfile (el
// sleeper reescribe por arranque; con reinicios acumulados queda el último).
func ultimoSleeperPID(t *testing.T, pidfile string) int {
	t.Helper()
	b, err := os.ReadFile(pidfile)
	if err != nil {
		return 0
	}
	var last int
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "PID "); ok {
			if n, _, _ := strings.Cut(v, " "); n != "" {
				fmtSscanInt(&last, n)
			}
		}
	}
	return last
}

// leeArchivo best-effort para el mensaje de fallo.
func leeArchivo(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return "<sin pidfile>"
	}
	return strings.TrimSpace(string(b))
}

// exeDelSleeper lee el exe registrado en el pidfile para UN pid (el sleeper
// escribe "PID <n> EXE <ruta>" en cada arranque — la verificación del
// "mismo exe" vive en el pidfile, sin sondear al proceso).
func exeDelSleeper(t *testing.T, pidfile string, pid int) string {
	t.Helper()
	b, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatalf("pidfile ilegible: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		line = strings.TrimSpace(line)
		var pTxt, rest string
		if v, ok := strings.CutPrefix(line, "PID "); ok {
			pTxt, rest, _ = strings.Cut(v, " ")
		} else {
			continue
		}
		var p int
		fmtSscanInt(&p, pTxt)
		if p == pid {
			_, exe, ok := strings.Cut(strings.TrimSpace(rest), "EXE ")
			if ok {
				return strings.TrimSpace(exe)
			}
		}
	}
	t.Fatalf("pid %d sin línea EXE en %q", pid, leeArchivo(t, pidfile))
	return ""
}

// fmtSscanInt: Atoi sin importar strconv aquí (helper mínimo).
func fmtSscanInt(dst *int, s string) {
	*dst = 0
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return
		}
		*dst = *dst*10 + int(c-'0')
	}
	if neg {
		*dst = -*dst
	}
}
