package cli

// Tests de aceptación del mecanismo ÚNICO de color (color.go):
//   - salida redirigida (pipe/archivo) → CERO secuencias de escape;
//   - NO_COLOR=1 → sin color incluso con "terminal" (la decisión pura con
//     tty=true lo demuestra; el estándar https://no-color.org gana en auto);
//   - --color=always + salida redirigida → SÍ hay escapes (el modo forzado
//     existe para capturar en CI/testing);
//   - --color=never / TERM=dumb → jamás;
//   - doctor/install/uninstall consumen la MISMA puerta (colorEnabled);
//   - el sink de logs (logging) jamás lleva ANSI.

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/logging"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
)

// unsetEnv elimina una variable de entorno con restauración (t.Setenv no
// puede UNSET, y el entorno del host no debe decidir estos tests: una CI con
// NO_COLOR o TERM=dumb definidas no puede colar).
func unsetEnv(t *testing.T, k string) {
	t.Helper()
	old, had := os.LookupEnv(k)
	os.Unsetenv(k)
	t.Cleanup(func() {
		if had {
			os.Setenv(k, old)
		}
	})
}

// hostColorTest prepara el home sintético para correr el root command real
// (paths.Default() bajo tempdir, igual que los demás tests de CLI).
func hostColorTest(t *testing.T) paths.PathSet {
	t.Helper()
	unsetEnv(t, "NO_COLOR")
	unsetEnv(t, "TERM")
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", "")
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", filepath.Join(home, "localappdata"))
	}
	ps, err := paths.Default()
	if err != nil {
		t.Fatalf("paths.Default: %v", err)
	}
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	return ps
}

// bufferConAgente deja un buffer con UN agente y UNA muestra fresca (el
// daemon no corre → el estado re-evaluado es UNKNOWN daemon_not_running,
// C1 — la celda gris que en Windows salía como `←[90m` literal).
func bufferConAgente(t *testing.T, ps paths.PathSet) {
	t.Helper()
	now := timeNowMS()
	writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:s1", "claude-code", "", now)},
		[]model.Sample{sampleOf("a:root:s1", now-30_000, model.EstadoOK, "actividad", 1200, nil)})
}

// runRootCaptured corre el root command con os.Stdout redirigido a un pipe
// (la lectura es CONCURRENTE: una salida grande bloquearía si nadie leyera).
func runRootCaptured(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- b
	}()
	root := NewRootCmd()
	root.SetArgs(args)
	err = root.Execute()
	w.Close()
	os.Stdout = oldStdout
	out := string(<-read)
	r.Close()
	return out, err
}

// captureStdout ejecuta fn con os.Stdout redirigido y devuelve lo impreso.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- b
	}()
	fn()
	w.Close()
	os.Stdout = oldStdout
	out := string(<-read)
	r.Close()
	return out
}

// ---------------------------------------------------------------- decisión pura

// TestResolverColor: la tabla completa de la decisión (never/off gana
// SIEMPRE; always/on fuerza SIEMPRE; auto exige tty + sin NO_COLOR +
// TERM != dumb + VT).
func TestResolverColor(t *testing.T) {
	cases := []struct {
		name                       string
		mode                       string
		tty, noColor, termDumb, vt bool
		want                       bool
	}{
		{"auto: terminal + entorno limpio + VT", "auto", true, false, false, true, true},
		{"auto: salida redirigida (pipe)", "auto", false, false, false, true, false},
		{"auto: NO_COLOR definida gana al TTY (no-color.org)", "auto", true, true, false, true, false},
		{"auto: NO_COLOR con valor vacío TAMBIÉN cuenta (definida)", "auto", true, true, false, true, false},
		{"auto: TERM=dumb", "auto", true, false, true, true, false},
		{"auto: Windows consola legacy sin VT (degradación silenciosa)", "auto", true, false, false, false, false},
		{"always fuerza aunque la salida sea redirigida", "always", false, false, false, true, true},
		{"always fuerza incluso con NO_COLOR", "always", true, true, true, false, true},
		{"never jamás (ni con terminal limpio)", "never", true, false, false, true, false},
		{"on = alias de always (config status.colors)", "on", false, true, true, true, true},
		{"off = alias de never (config status.colors)", "off", true, false, false, true, false},
		{"modo vacío → auto", "", true, false, false, true, true},
		{"modo desconocido → auto (no rompe)", "raro", true, false, false, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolverColor(c.mode, c.tty, c.noColor, c.termDumb, c.vt); got != c.want {
				t.Fatalf("resolverColor(%q, tty=%v, noColor=%v, dumb=%v, vt=%v) = %v, want %v",
					c.mode, c.tty, c.noColor, c.termDumb, c.vt, got, c.want)
			}
		})
	}
}

// TestColorEnvEstandar: colorEnv lee NO_COLOR (definida, CUALQUIER valor) y
// TERM=dumb en TODAS las plataformas.
func TestColorEnvEstandar(t *testing.T) {
	unsetEnv(t, "NO_COLOR")
	unsetEnv(t, "TERM")
	if noColor, _ := colorEnv(); noColor {
		t.Fatal("sin NO_COLOR definida: noColor=true")
	}
	t.Setenv("NO_COLOR", "0") // "cualquier valor incluyendo 0/vacío" (no-color.org)
	t.Setenv("TERM", "xterm-256color")
	noColor, dumb := colorEnv()
	if !noColor || dumb {
		t.Fatalf("NO_COLOR=0 → (%v,%v), want (true,false)", noColor, dumb)
	}
	unsetEnv(t, "NO_COLOR")
	t.Setenv("TERM", "DUMB") // insensible a mayúsculas
	if _, dumb := colorEnv(); !dumb {
		t.Fatal("TERM=DUMB → dumb=false, want true")
	}
}

// ---------------------------------------------------------------- aceptación: status

// TestColorSalidaRedirigidaSinEscapes: `mirlum status` con stdout a un
// pipe/archivo NO emite NINGUNA secuencia de escape (CERO `\x1b[`).
func TestColorSalidaRedirigidaSinEscapes(t *testing.T) {
	ps := hostColorTest(t)
	bufferConAgente(t, ps)
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status")
	// exit 3 es el diseño (daemon no corriendo → UNKNOWN persistente, §7);
	// el reporte ya se imprimió — lo que asertamos es la SALIDA.
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status: %v (salida:\n%s)", err, out)
	}
	if !strings.Contains(out, "ESTADO") || !strings.Contains(out, "UNKNOWN") {
		t.Fatalf("la salida no muestra la tabla esperada:\n%s", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("salida redirigida CON escapes ANSI (debe ser texto plano):\n%s", out)
	}
}

// TestColorNOColorSinEscapes: NO_COLOR=1 → sin escapes ni siquiera con
// terminal "sí" (la parte de terminal sí se demuestra en TestResolverColor;
// aquí además el comando real con stdout redirigido).
func TestColorNOColorSinEscapes(t *testing.T) {
	ps := hostColorTest(t)
	bufferConAgente(t, ps)
	t.Setenv("NO_COLOR", "1")
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status: %v (salida:\n%s)", err, out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("NO_COLOR=1 con escapes ANSI (debe ser texto plano):\n%s", out)
	}
	// En auto, la decisión pura: tty SÍ + NO_COLOR → SIN color (la garantía
	// fuerte de la aceptación: "ni siquiera con terminal sí").
	if resolverColor("auto", true, true, false, true) {
		t.Fatal("auto con tty=true y NO_COLOR=1 dio color, want SIN color")
	}
}

// TestColorAlwaysFuerzaConSalidaRedirigida: --color=always + stdout
// redirigido → SÍ aparecen escapes (el modo forzado existe para capturar),
// incluso con NO_COLOR definida.
func TestColorAlwaysFuerzaConSalidaRedirigida(t *testing.T) {
	ps := hostColorTest(t)
	bufferConAgente(t, ps)
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status", "--color=always")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status --color=always: %v (salida:\n%s)", err, out)
	}
	if !strings.Contains(out, "\x1b[") {
		t.Fatalf("--color=always con salida redirigida SIN escapes (debe forzar):\n%s", out)
	}
	// always gana incluso a NO_COLOR (fuerza explícita del usuario).
	t.Setenv("NO_COLOR", "1")
	out2, err := runRootCaptured(t, "status", "--color=always")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status --color=always con NO_COLOR: %v", err)
	}
	if !strings.Contains(out2, "\x1b[") {
		t.Fatalf("--color=always con NO_COLOR=1 sin escapes, want forzado:\n%s", out2)
	}
}

// TestColorNeverJamas: --color=never → sin escapes (y la decisión pura con
// terminal "sí" tampoco).
func TestColorNeverJamas(t *testing.T) {
	ps := hostColorTest(t)
	bufferConAgente(t, ps)
	colorOn = true // estado previo ensuciado a propósito: never lo aplasta
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status", "--color=never")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status --color=never: %v", err)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("--color=never CON escapes (jamás debe):\n%s", out)
	}
	if !strings.Contains(out, "ESTADO") {
		t.Fatalf("salida vacía/inesperada:\n%s", out)
	}
	if resolverColor("never", true, false, false, true) {
		t.Fatal("never con terminal: want sin color")
	}
}

// ---------------------------------------------------------------- puerta única en doctor/install/uninstall

// TestColorDoctorRenderPuertaUnica: el render de doctor consulta la MISMA
// puerta (colorEnabled) — sin color con salida redirigida y con escapes solo
// si la puerta está activa.
func TestColorDoctorRenderPuertaUnica(t *testing.T) {
	checks := []Check{
		{Group: "g", Name: "ok", State: CheckOK, Detail: "d"},
		{Group: "g", Name: "warn", State: CheckWARN, Detail: "d"},
		{Group: "g", Name: "fail", State: CheckFAIL, Detail: "d"},
		{Group: "g", Name: "otro", State: CheckState("OTRO"), Detail: "d"}, // rama default (gris)
	}
	t.Cleanup(func() { colorOn = false })

	colorOn = false
	out := captureStdout(t, func() { renderDoctor(os.Stdout, checks, DoctorOptions{}) })
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("doctor con puerta cerrada CON escapes:\n%s", out)
	}
	if !strings.Contains(out, "[OK]") || !strings.Contains(out, "[FAIL]") {
		t.Fatalf("doctor sin los estados esperados:\n%s", out)
	}

	colorOn = true
	out = captureStdout(t, func() { renderDoctor(os.Stdout, checks, DoctorOptions{}) })
	if !strings.Contains(out, ansiGreen+"OK"+ansiReset) || !strings.Contains(out, ansiRed+"FAIL"+ansiReset) {
		t.Fatalf("doctor con puerta abierta SIN los colores esperados:\n%q", out)
	}
}

// TestColorRenderStepsPuertaUnica: install/uninstall ya NO deciden con
// isTTY propio (era la segunda puerta): consultan colorEnabled.
func TestColorRenderStepsPuertaUnica(t *testing.T) {
	steps := []Check{
		{Group: "install", Name: "binario", State: CheckOK, Detail: "d"},
		{Group: "install", Name: "PATH de usuario", State: CheckFAIL, Detail: "d"},
	}
	t.Cleanup(func() { colorOn = false })

	colorOn = false
	out := captureStdout(t, func() { renderSteps(os.Stdout, "install", steps, false, false) })
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("renderSteps con puerta cerrada CON escapes:\n%s", out)
	}

	colorOn = true
	out = captureStdout(t, func() { renderSteps(os.Stdout, "install", steps, false, false) })
	if !strings.Contains(out, ansiRed+"FAIL"+ansiReset) {
		t.Fatalf("renderSteps con puerta abierta sin color FAIL:\n%q", out)
	}
}

// TestColorEstadoPuertaUnica: colorEstado ya no recibe el bool por parámetro:
// consulta colorEnabled (una sola puerta para todo el render).
func TestColorEstadoPuertaUnica(t *testing.T) {
	t.Cleanup(func() { colorOn = false })
	colorOn = false
	if got := colorEstado("ok"); got != "OK" {
		t.Fatalf("colorEstado con puerta cerrada = %q, want \"OK\"", got)
	}
	colorOn = true
	if got := colorEstado("ok"); got != ansiGreen+"OK"+ansiReset {
		t.Fatalf("colorEstado con puerta abierta = %q", got)
	}
	if got := colorEstado("unknown"); got != ansiGray+"UNKNOWN"+ansiReset {
		t.Fatalf("UNKNOWN gris = %q (el literal ←[90m de Windows venía de aquí sin VT)", got)
	}
}

// ---------------------------------------------------------------- logs sin ANSI

// TestLogsJamasANSI: el sink de logging (archivo del datadir) jamás emite
// secuencias de escape — el color es cosa del render de la CLI, nunca del log.
func TestLogsJamasANSI(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mirlum.log")
	sink, err := logging.Open(path, logging.Options{Level: "info", Stderr: false})
	if err != nil {
		t.Fatal(err)
	}
	sink.Logger().Info("prueba de log", "clave", "valor")
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\x1b[") {
		t.Fatalf("el log lleva ANSI (jamás debe):\n%s", b)
	}
	if len(b) == 0 {
		t.Fatal("el log quedó vacío: la prueba no escribió nada")
	}
}

// ---------------------------------------------------------------- hook del flag en el render de status

// TestColorSetupWireFlag: setupColorMode cablea flag root > config > auto.
// Con out = pipe (no-TTY, como la salida redirigida): auto → sin color,
// config on/off se respetan y el flag del root pisa a la config.
func TestColorSetupWireFlag(t *testing.T) {
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer outR.Close()
	defer outW.Close()

	cases := []struct {
		name   string
		args   []string // flags --color (vacío = no cambiar)
		config string
		want   bool
	}{
		{"sin flag ni config → auto (pipe → sin color)", nil, "", false},
		{"config on → color aunque pipe", nil, "on", true},
		{"config off → sin color", nil, "off", false},
		{"flag always pisa config off", []string{"--color=always"}, "off", true},
		{"flag never pisa config on", []string{"--color=never"}, "on", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(func() { colorOn = false })
			cfg := defaultCfg()
			cfg.Status.Colors = c.config
			root := NewRootCmd()
			cmd, _, err := root.Find([]string{"status"})
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.ParseFlags(c.args); err != nil {
				t.Fatalf("ParseFlags(%v): %v", c.args, err)
			}
			setupColorMode(cmd, cfg, outW)
			if colorOn != c.want {
				t.Fatalf("colorOn = %v, want %v", colorOn, c.want)
			}
		})
	}
}
