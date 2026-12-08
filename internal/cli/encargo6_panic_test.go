package cli

// Encargo 6 (req 3), extremo a extremo en las tres plataformas: un pánico
// FORZADO del binario real (gancho AGENTWATCH_FORCE_PANIC — sin comando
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
)

// TestPanicoForzadoLogYExit70 (aceptación req 3).
func TestPanicoForzadoLogYExit70(t *testing.T) {
	if testing.Short() {
		t.Skip("compila el binario real: corto")
	}
	bin := buildAgentwatchBin(t)

	// Datadir sintético (paths responde al env del binario heredado).
	tmp := t.TempDir()
	env := envFilteredFor(map[string]string{
		"CGO_ENABLED":            "0",
		"AGENTWATCH_FORCE_PANIC": "1",
	})
	if runtime.GOOS == "windows" {
		env = append(env, "LOCALAPPDATA="+tmp, "USERPROFILE="+tmp)
	} else {
		env = append(env, "HOME="+tmp)
	}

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
	if !strings.Contains(string(out), "panic: AGENTWATCH_FORCE_PANIC") {
		t.Fatalf("stderr sin el pánico:\n%s", out)
	}

	// El sink recibió el pánico (log JSON en <datadir>/agentwatch.log).
	logPath := filepath.Join(tmp, "agentwatch", "agentwatch.log")
	b, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("el log del sink no existe (%v): el pánico murió en silencio", rerr)
	}
	linea := string(b)
	for _, want := range []string{
		`"level":"ERROR"`,
		"pánico no recuperado",
		"AGENTWATCH_FORCE_PANIC",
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
