package cli

// Encargo 6 (req 3), extremo a extremo en las tres plataformas: un pánico
// FORZADO del binario real (gancho SCOUT_FORCE_PANIC — sin comando
// nuevo, no se duplica nada) escribe al log del sink y termina con exit 70.
// Antes del cambio: stderr + exit 2 (medido empíricamente antes de tocar
// código; el sink no recibía nada).

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/paths"
)

// TestPanicoForzadoLogYExit70 (aceptación req 3).
func TestPanicoForzadoLogYExit70(t *testing.T) {
	if testing.Short() {
		t.Skip("compila el binario real: corto")
	}
	bin := buildScoutBin(t)

	// Datadir sintético: el env del binario hijo + el env del test (para
	// paths.Default() de este proceso) apuntan al mismo tmp. En Linux hay que
	// fijar XDG_DATA_HOME (sino el datadir es HOME/.local/share/scout, no tmp/scout).
	tmp := t.TempDir()
	overrides := map[string]string{
		"CGO_ENABLED":       "0",
		"SCOUT_FORCE_PANIC": "1",
	}
	if runtime.GOOS == "windows" {
		overrides["LOCALAPPDATA"] = tmp
		overrides["USERPROFILE"] = tmp
		t.Setenv("LOCALAPPDATA", tmp)
		t.Setenv("USERPROFILE", tmp)
	} else {
		overrides["HOME"] = tmp
		t.Setenv("HOME", tmp)
		if runtime.GOOS == "linux" {
			overrides["XDG_DATA_HOME"] = tmp
			t.Setenv("XDG_DATA_HOME", tmp)
		}
	}
	env := envFilteredFor(overrides)

	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(ps.Datadir, "scout.log")

	cmd := exec.Command(bin, "watch")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	if exitCode != 70 {
		t.Fatalf("exit del pánico forzado = %d (want 70):\n%s", exitCode, out)
	}
	if !strings.Contains(string(out), "panic: SCOUT_FORCE_PANIC") {
		t.Fatalf("stderr sin el pánico:\n%s", out)
	}

	// El sink recibió el pánico (log JSON en <datadir>/scout.log).
	b, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("el log del sink no existe (%v): el pánico murió en silencio", rerr)
	}
	linea := string(b)
	for _, want := range []string{
		`"level":"ERROR"`,
		"pánico no recuperado",
		"SCOUT_FORCE_PANIC",
		"main.main",
	} {
		if !strings.Contains(linea, want) {
			t.Fatalf("log del pánico sin %q:\n%s", want, linea)
		}
	}
	// Política §6.2: sin home del usuario en claro en el stack del log.
	if home, _ := os.UserHomeDir(); home != "" && home != tmp && strings.Contains(linea, home) {
		t.Fatalf("política §6.2: home en claro en el log del pánico:\n%s", linea)
	}
}

// TestPanicoGoroutineDaemonLogYExit70 (Encargo 6, revisión — aceptación del
// recover en los GOROUTINES del daemon): un pánico en un goroutine NO invoca
// los deferred de main (panic en goroutine B), así que sin wrapper el
// proceso muere con exit 2 stderr-only. Con el wrapper (conRecover →
// panicDeGoroutine): mensaje REDACTADO (§6.2) a stderr + al log del sink del
// daemon y exit 70. Gancho de test: SCOUT_TEST_PANIC_GOROUTINE (mismo
// pattern as SCOUT_FORCE_PANIC of main). The goroutine of the event path
// is "watcher events" (the watcher handler runs in its own goroutine).
func TestPanicoGoroutineDaemonLogYExit70(t *testing.T) {
	if testing.Short() {
		t.Skip("compila el binario real: corto")
	}
	bin := buildScoutBin(t)

	// Datadir sintético: el env del binario hijo + el env del test (para
	// paths.Default() de este proceso) apuntan al mismo tmp.
	tmp := t.TempDir()
	// El MENSAJE del pánico lleva material que §6.2 redacta (clave API de
	// test + ruta de OTRO usuario — no el home, que el home→~ ya cubre).
	panicMsg := "pánico de test con sk-abcdefgh123456 y C:\\Users\\otrouser\\proyecto\\sec.md"
	overrides := map[string]string{
		"CGO_ENABLED":                "0",
		"SCOUT_TEST_PANIC_GOROUTINE": panicMsg,
	}
	if runtime.GOOS == "windows" {
		overrides["LOCALAPPDATA"] = tmp
		overrides["USERPROFILE"] = tmp
		t.Setenv("LOCALAPPDATA", tmp)
		t.Setenv("USERPROFILE", tmp)
	} else {
		overrides["HOME"] = tmp
		t.Setenv("HOME", tmp)
		if runtime.GOOS == "linux" {
			overrides["XDG_DATA_HOME"] = tmp
			t.Setenv("XDG_DATA_HOME", tmp)
		}
	}
	env := envFilteredFor(overrides)

	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(ps.Datadir, "scout.log")

	cmd := exec.Command(bin, "watch")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	if exitCode != 70 {
		t.Fatalf("exit del pánico en goroutine del daemon = %d (want 70):\n%s", exitCode, out)
	}
	// stderr: el MENSAJE sale REDACTADO (política §6.2, revisión).
	if !strings.Contains(string(out), "panic: pánico de test con [redacted] y C:\\Users\\[redacted-user]\\proyecto\\sec.md") {
		t.Fatalf("stderr sin el mensaje del pánico redactado:\n%s", out)
	}

	// El sink del daemon (ya abierto en <datadir>/scout.log) recibió el
	// pánico CON el nombre del goroutine y el stack.
	b, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("el log del sink no existe (%v): el pánico del goroutine murió en silencio", rerr)
	}
	linea := string(b)
	for _, want := range []string{
		`"level":"ERROR"`,
		"pánico no recuperado en el goroutine watcher events",
		"daemon.go:", // file:line de la trama reducida del stack (§6.2)
		"[redacted]", // la clave API del mensaje
		`C:\\Users\\[redacted-user]\\proyecto\\sec.md`, // la ruta (JSON-escapada)
	} {
		if !strings.Contains(linea, want) {
			t.Fatalf("log del pánico en goroutine sin %q:\n%s", want, linea)
		}
	}
	// Política §6.2: ni la clave ni la ruta del panic value en claro.
	for _, no := range []string{"sk-abcdefgh123456", "otrouser"} {
		if strings.Contains(linea, no) {
			t.Fatalf("política §6.2: %q en claro en el log del pánico:\n%s", no, linea)
		}
	}
}
