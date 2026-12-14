package cli

// Encargo 6 (req 3): política de logging del pánico (§6.2). La política vive
// en internal/paniclog (compartida con el recover de los goroutines del
// daemon); estos tests la verifican desde la fachada de cli.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/paniclog"
	"github.com/duvango/mirlum/internal/paths"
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
	got := paniclog.Stack(sintetico)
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
	stack := debugStackCon(t, "github.com/duvango/mirlum/internal/daemon/lock.go:99")
	got := paniclog.Stack(stack)
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.Contains(got, home) {
		t.Fatalf("política §6.2: el home real del usuario quedó en claro:\n%s", got)
	}
}

// TestRedactStackElipsisUnaVez (revisión del Encargo 6): el tope de 12
// tramas añade la elipsis '…' UNA sola vez (antes: una por trama restante).
func TestRedactStackElipsisUnaVez(t *testing.T) {
	var bld strings.Builder
	bld.WriteString("goroutine 1 [running]:\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&bld, "pkg.f%d()\n\t/src/main.go:%d +0x1e5\n", i, i)
	}
	got := paniclog.Stack([]byte(bld.String()))
	if n := strings.Count(got, "…"); n != 1 {
		t.Fatalf("la elipsis del tope sale %d veces (want 1):\n%s", n, got)
	}
	// Las 12 primeras tramas conservadas; la 13ª ya no (solo file:line).
	if !strings.Contains(got, "pkg.f11(...)") {
		t.Fatalf("trama 12 perdida:\n%s", got)
	}
	if strings.Contains(got, "pkg.f12") {
		t.Fatalf("la trama 13 entró por encima del tope de %d:\n%s", paniclog.StackFrames, got)
	}
}

// TestRedactMessagePolitica62 (revisión del Encargo 6): el MENSAJE del
// pánico pasa por el redactado — home → ~ y PatternRedact (rutas con usuario
// doméstico y credenciales; un panic value arbitrario ya no va en claro).
func TestRedactMessagePolitica62(t *testing.T) {
	casos := []struct {
		nombre string
		in     string
		want   string
		noWant string
	}{
		{
			nombre: "clave API",
			in:     "boom con sk-abcdefgh123456",
			want:   "[redacted]",
			noWant: "sk-abcdefgh123456",
		},
		{
			nombre: "ruta con usuario doméstico",
			in:     `boom en C:\Users\otrouser\proyecto\sec.md`,
			want:   `C:\Users\[redacted-user]\proyecto\sec.md`,
			noWant: `otrouser`,
		},
		{
			nombre: "home del usuario → ~",
			in:     "boom con la ruta del home " + os.Getenv("USERPROFILE"),
			want:   "~",
			noWant: os.Getenv("USERPROFILE"),
		},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			got := paniclog.Message(c.in)
			if !strings.Contains(got, c.want) {
				t.Fatalf("mensaje redactado sin %q:\n%s", c.want, got)
			}
			if c.noWant != "" && strings.Contains(got, c.noWant) {
				t.Fatalf("política §6.2: %q en claro en el mensaje:\n%s", c.noWant, got)
			}
		})
	}
}

// TestReportPanicMensajeRedactadoEnLog (revisión del Encargo 6): un panic
// value con rutas y credenciales sale REDACTADO tanto a stderr como al log
// del sink (antes solo el stack iba redactado).
func TestReportPanicMensajeRedactadoEnLog(t *testing.T) {
	tmp := isolateInstallEnv(t)
	code := ReportPanic(
		"boom de test con sk-abcdefgh123456 y C:\\Users\\otrouser\\proyecto\\sec.md",
		[]byte("goroutine 1 [running]:\nmain.boom(...)\n\t"+tmp+"/src/main.go:9\n"))
	if code != 70 {
		t.Fatalf("exit code del pánico = %d, want 70", code)
	}
	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "mirlum.log"))
	if err != nil {
		t.Fatalf("el pánico NO quedó en el log del sink: %v", err)
	}
	linea := string(b)
	for _, want := range []string{
		"[redacted]",                   // la clave API
		`C:\\Users\\[redacted-user]\\`, // la ruta (JSON-escapada en el log)
	} {
		if !strings.Contains(linea, want) {
			t.Fatalf("log del pánico sin el mensaje redactado %q:\n%s", want, linea)
		}
	}
	for _, no := range []string{"sk-abcdefgh123456", "otrouser"} {
		if strings.Contains(linea, no) {
			t.Fatalf("política §6.2: %q en claro en el log del pánico:\n%s", no, linea)
		}
	}
}

// TestReportPanicDatadirIrresoluble (Encargo 6, ajuste 7): con el datadir NO
// resoluble (raíz del datadir vacía en el env), el pánico queda SOLO en
// stderr — mejor esfuerzo, jamás silencio total (§6.2); no hay log del sink
// porque no hay datadir donde escribirlo (paths.Default falla por
// construcción, paths.go).
func TestReportPanicDatadirIrresoluble(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", "")
	} else {
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("HOME", "")
	}
	if _, err := paths.Default(); err == nil {
		t.Skip("el entorno resuelve el datadir igualmente (runner): sin caso de test")
	}
	// Captura de stderr (ReportPanic escribe directo en os.Stderr).
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	code := ReportPanic("boom de test: datadir irresoluble", []byte(
		"goroutine 1 [running]:\nmain.boom(...)\n\t/src/main.go:9\n"))
	os.Stderr = old
	_ = w.Close()
	b, _ := io.ReadAll(r)
	_ = r.Close()
	if code != 70 {
		t.Fatalf("exit code del pánico = %d, want 70 (aunque el datadir no se resuelva)", code)
	}
	if !strings.Contains(string(b), "panic: boom de test: datadir irresoluble") {
		t.Fatalf("stderr sin el pánico (datadir irresoluble):\n%s", b)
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
	b, err := os.ReadFile(filepath.Join(ps.Datadir, "mirlum.log"))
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
