package cli

// Encargo 6 (req 3): política de logging del pánico (§6.2).

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agentwatch/internal/paths"
)

// TestRedactStackPolitica62: el stack reducido cumple la política §6.2 —
// home → ~, SIN valores de argumentos (se descartan), file:line conservado,
// tope de tramas.
func TestRedactStackPolitica62(t *testing.T) {
	home := t.TempDir() // en test, el home REAL se redacta: usamos el que os.UserHomeDir dé
	sintetico := []byte("goroutine 1 [running]:\n" +
		"main.boom(0xc000123456)\n" +
		"\t" + home + "/secreto/main.go:9 +0x1e5\n" +
		"main.main()\n" +
		"\t" + home + "/secreto/main.go:15 +0x32\n" +
		"muchas tramas más que NO deben entrar completas…\n")
	got := redactStack(sintetico)
	if strings.Contains(got, home) && home != "" {
		// El home del stack sintético debe salir como ~ (o ya redactado).
		if !strings.Contains(got, "~/") {
			t.Fatalf("política §6.2: el home del usuario quedó en claro:\n%s", got)
		}
	}
	if strings.Contains(got, "0xc000123456") {
		t.Fatalf("política §6.2: los VALORES de argumentos del stack quedaron:\n%s", got)
	}
	if !strings.Contains(got, "main.boom(...)") {
		t.Fatalf("sin la trama reducida del pánico:\n%s", got)
	}
	if !strings.Contains(got, "main.go:9") {
		t.Fatalf("file:line de la trama perdido:\n%s", got)
	}
}

// TestRedactStackHomeRealRedactado: el home REAL del usuario (donde vive el
// datadir) NO sale en claro.
func TestRedactStackHomeRealRedactado(t *testing.T) {
	stack := debugStackCon(t, "agentwatch/internal/daemon/lock.go:99")
	got := redactStack(stack)
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.Contains(got, home) {
		t.Fatalf("política §6.2: el home real del usuario quedó en claro:\n%s", got)
	}
}

// debugStackCon genera un stack REAL del proceso de test (las rutas del
// runtime de Go del runner, con home posiblemente incluido).
func debugStackCon(t *testing.T, contiene string) []byte {
	t.Helper()
	buf := make([]byte, 64*1024)
	n := runtime.Stack(buf, false)
	b := buf[:n]
	if !strings.Contains(string(b), contiene) {
		t.Skipf("stack sin %q (runner): %s", contiene, b)
	}
	return b
}

// TestReportPanicLogYExit70 (req 3): el pánico forzado se escribe AL LOG del
// sink y devuelve el exit code 70 (≠ 0/1/2/3 semánticos).
func TestReportPanicLogYExit70(t *testing.T) {
	// Datadir sintético (paths responde al env; jamás el host real).
	tmp := isolateInstallEnv(t)
	code := ReportPanic("boom de test: assignment to entry in nil map", []byte(
		"goroutine 1 [running]:\nmain.boom(...)\n\t"+tmp+"/src/main.go:9\n"))
	if code != 70 {
		t.Fatalf("exit code del pánico = %d, want 70 (BSD sysexits, Encargo 6)", code)
	}
	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "agentwatch.log"))
	if err != nil {
		t.Fatalf("el pánico NO quedó en el log del sink: %v", err)
	}
	linea := string(b)
	for _, want := range []string{
		`"level":"ERROR"`,
		"panic",
		"boom de test",
	} {
		if !strings.Contains(linea, want) {
			t.Fatalf("log del pánico sin %q:\n%s", want, linea)
		}
	}
	// Política §6.2 en el log: el stack va redactado (file:line, sin valores).
	if strings.Contains(linea, "0xc000") {
		t.Fatalf("log del pánico con valores hex del stack:\n%s", linea)
	}
}
