package cli

// Tests del par install/uninstall (post-hito 1, Opción A: el binario ES el
// instalador). Este archivo (sin build tag) cubre la lógica PURA compartida:
// args de schtasks (argv-lista, sin /RU SYSTEM), semántica del PATH de
// usuario, plantillas de autostart (golden: unit systemd / plist launchd),
// helpers de rc POSIX, y el flujo de datos del uninstall (R8 con y sin
// confirmación). Los tests que ESCRIBEN PATH/tareas viven por plataforma
// (install_windows_test.go / install_posix_test.go): la ejecución real de
// systemctl/launchctl queda [A VERIFICAR por CI].

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/paths"
)

// ---------------------------------------------------------------- helpers compartidos

var testTaskSeq int

// testTaskName: nombre ÚNICO de tarea para tests (flag --task-name oculto) —
// jamás toca la tarea real `scout` del host.
func testTaskName(t *testing.T) string {
	t.Helper()
	testTaskSeq++
	return fmt.Sprintf("scout-test-%d-%d", os.Getpid(), testTaskSeq)
}

// isolateInstallEnv aísla el entorno del test: el datadir/configdir/bin-dir de
// install/uninstall caen bajo un tmp (NUNCA el host real).
func isolateInstallEnv(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LOCALAPPDATA", tmp)
	default:
		os.Unsetenv("XDG_DATA_HOME") // datadir por HOME
		os.Unsetenv("XDG_CONFIG_HOME")
	}
	return tmp
}

// fakeSourceBinary escribe un binario FALSO (bytes de relleno) para los tests
// de copia, y cuelga selfExePath de él (el binario REAL se usa solo en el
// test de integración de Windows).
func fakeSourceBinary(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "scout-fake-src")
	if err := os.WriteFile(src, []byte("scout fake binary \x00\x01 test"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := selfExePath
	selfExePath = func() (string, error) { return src, nil }
	t.Cleanup(func() { selfExePath = prev })
	return src
}

func stepNamed(steps []Check, name string) *Check {
	for i := range steps {
		if steps[i].Name == name {
			return &steps[i]
		}
	}
	return nil
}

// ---------------------------------------------------------------- args de schtasks (§2.1.2 + §1.4)

// TestSchtasksArgsContrato: argv-lista (no string de shell), /TR con el
// comando ENTRE COMILLAS + ` watch`, ONLOGON + RL LIMITED, y JAMÁS /RU SYSTEM
// (§1.4: la tarea es del USUARIO, sin elevación).
func TestSchtasksArgsContract(t *testing.T) {
	exe := `C:\Users\un usuario con espacios\scout-bin\scout.exe`
	create := schtasksCreateArgs("scout", exe)
	if create[0] != "schtasks" {
		t.Fatalf("argv debe empezar por el ejecutable puro (sin shell): %q", create[0])
	}
	join := strings.Join(create, " ")
	if !strings.Contains(join, "/SC ONLOGON") || !strings.Contains(join, "/RL LIMITED") {
		t.Fatalf("faltan ONLOGON/RL LIMITED (§1.4): %v", create)
	}
	if strings.Contains(strings.ToUpper(join), "/RU") {
		t.Fatalf("PROHIBIDO /RU SYSTEM (§1.4): %v", create)
	}
	var tr string
	for i, a := range create {
		if a == "/TR" {
			tr = create[i+1]
		}
	}
	want := `"` + exe + `" watch`
	if tr != want {
		t.Fatalf("/TR = %q, want %q (comando entre comillas + watch)", tr, want)
	}
	if !strings.Contains(strings.Join(schtasksCreateArgs("t", exe), " "), "/F") {
		t.Fatal("la creación debe ser idempotente (/F)")
	}
	del := schtasksDeleteArgs("scout")
	if !strings.Contains(strings.Join(del, " "), "/Delete") || !strings.Contains(strings.Join(del, " "), "/F") {
		t.Fatalf("delete args: %v", del)
	}
}

// ---------------------------------------------------------------- PATH de usuario (puro)

// TestUserPathEntryAddRemove (mutación-reversión): añade no-duplica y quita
// SOLO el entry del binario (el resto del PATH intacto — jamás limpiarlo
// entero). Con %VAR% expandible (semántica del registro EXPAND_SZ).
// Solo Windows: las funciones usan separador `;` y expansión %VAR% del
// registro de Windows (HKCU\Environment).
func TestUserPathEntryAddRemove(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("solo Windows: separador ; y %VAR% del registro de usuario")
	}
	tmp := isolateInstallEnv(t)
	dir := filepath.Join(tmp, "scout-bin")

	raw := `C:\Windows;C:\Otra Carpeta;%LOCALAPPDATA%\scout-bin;C:\Queda`
	if !userPathHasEntry(raw, dir) {
		t.Fatal("el entry con %LOCALAPPDATA% debería matchear tras expandir")
	}
	newRaw, removed := userPathWithoutEntry(raw, dir)
	if !removed {
		t.Fatal("debió quitar el entry")
	}
	if newRaw != `C:\Windows;C:\Otra Carpeta;C:\Queda` {
		t.Fatalf("quitar SOLO el entry: got %q", newRaw)
	}
	// Añadir sobre un PATH SIN el entry (el no-duplicar vive en
	// userPathInstall, que chequea userPathHasEntry antes de append).
	rawWithout := `C:\Windows;C:\Otra Carpeta`
	if got := userPathAppendEntry(rawWithout, dir); got != rawWithout+";"+dir {
		t.Fatalf("append sobre PATH sin el entry: %q", got)
	}
	// PATH vacío → el entry solo.
	if got := userPathAppendEntry("", dir); got != dir {
		t.Fatalf("append sobre vacío: %q", got)
	}
	// Otros entries con el mismo prefijo NO se tocan.
	raw2 := `C:\Windows;C:\scout-bin-otra;` + dir
	if _, removed := userPathWithoutEntry(raw2, dir); !removed {
		t.Fatal("debió quitar el entry exacto")
	}
	if got, _ := userPathWithoutEntry(raw2, filepath.Join(tmp, "no-existe")); got != raw2 {
		t.Fatalf("sin match: el PATH no debe cambiar, got %q", got)
	}
}

// TestPathContainsDir: separador del OS y comparación limpia.
func TestPathContainsDir(t *testing.T) {
	dir := filepath.Join("opt", "scout", "bin")
	pathEnv := strings.Join([]string{filepath.Join("usr", "bin"), dir, filepath.Join("x", "y")}, string(os.PathListSeparator))
	if !pathContainsDir(pathEnv, dir) {
		t.Fatalf("pathContainsDir(%q) = false", pathEnv)
	}
	if pathContainsDir(pathEnv, filepath.Join("usr", "bin2")) {
		t.Fatal("falso positivo por prefijo")
	}
}

// ---------------------------------------------------------------- plantillas (golden)

// TestSystemdUnitGolden: the README unit, with %h when the binary lives
// under home (portable to the user's real home).
func TestSystemdUnitGolden(t *testing.T) {
	got := systemdUnitContent("/home/u/.local/bin/scout", "/home/u")
	want := `[Unit]
Description=Local observer for AI agents (scout)

[Service]
ExecStart=%h/.local/bin/scout watch
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
`
	if got != want {
		t.Fatalf("unit golden:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	// Path outside home → literal (no invented %h).
	if got := systemdUnitContent("/opt/aw/scout", "/home/u"); !strings.Contains(got, "ExecStart=/opt/aw/scout watch") {
		t.Fatalf("literal ExecStart: %s", got)
	}
}

// TestLaunchdPlistGolden: esqueleto del README (RunAtLoad + KeepAlive con la
// semántica de reinicio al fallar, Encargo 6) con el exe del usuario y Label
// com.scout.
func TestLaunchdPlistGolden(t *testing.T) {
	exe := "/Users/u/.local/bin/scout"
	got := launchdPlistContent(exe)
	for _, want := range []string{
		`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">`,
		"<key>Label</key><string>com.scout</string>",
		"<string>" + exe + "</string>",
		"<string>watch</string>",
		"<key>RunAtLoad</key><true/>",
		// Encargo 6 (req 4): KeepAlive DICIONARIO con SuccessfulExit=false —
		// launchd relanza SOLO si el daemon terminó ≠ 0 (crash/pánico); una
		// salida limpia (SIGTERM/uninstall) NO se repite. El <true/> plano
		// del scaffold repetía también las salidas limpias (semántica
		// equivocada; verificada y ajustada).
		"<key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key><false/>\n  </dict>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("plist sin %q:\n%s", want, got)
		}
	}
	if strings.Contains(launchdPlistContent("/a&b/c"), "/a&b/c") {
		t.Fatal("exe con & debe escaparse a XML")
	}
}

// ---------------------------------------------------------------- rc POSIX (puro)

// TestRcLinePure: la línea anotada es idempotente y el uninstall borra SOLO
// las líneas de scout (mutación-reversión sobre el rc).
func TestRCLinePure(t *testing.T) {
	dir := "/home/u/.local/bin"
	lines := []string{"# mi rc", "export EDITOR=vim"}
	newLines, changed := rcWithLine(lines, dir)
	if !changed {
		t.Fatal("debió añadir la línea")
	}
	if !rcHasDir(newLines, dir) {
		t.Fatal("la línea con el dir no quedó")
	}
	// Idempotente.
	if _, changed2 := rcWithLine(newLines, dir); changed2 {
		t.Fatal("segundo install no debe duplicar la línea")
	}
	// El resto del rc intacto tras quitar.
	out, removed := rcWithoutDir(newLines, dir)
	if !removed {
		t.Fatal("debió quitar las líneas del dir")
	}
	if len(out) != 2 || out[0] != "# mi rc" || out[1] != "export EDITOR=vim" {
		t.Fatalf("quitar SOLO las líneas de scout: %q", out)
	}
	// La línea anotada exporta el PATH con el dir primero.
	l := rcLineFor(dir)
	if !strings.HasPrefix(l, "export PATH=\""+dir+":$PATH\"") {
		t.Fatalf("rcLineFor: %q", l)
	}
}

// TestRcSoloMarcadorMutacionReversion (mutación-reversión): el borrado y la
// detección matchean por MARCADOR "# scout (install)" + dir — jamás por
// mera contención del dir. Fixture: (a) la línea anotada de scout,
// (b) una línea del USUARIO que menciona el dir sin marcador (otro export
// PATH) y (c) líneas ajenas. Contra el código previo (rcHasDir/rcWithoutDir
// por CONTENCIÓN del dir) este test FALLA en este host: el uninstall borraba
// la línea (b) del usuario y el install la trataba como suya (no-op) — de
// ahí la reversión EXACTA que este test exige.
func TestRCSOnlyMarkerMutationReversal(t *testing.T) {
	dir := "/home/u/.local/bin"
	// (b) línea del USUARIO que menciona el dir SIN el marcador.
	userLine := `export PATH="` + dir + `/extra:$PATH"  # mío, sin scout`
	// (c) líneas ajenas.
	lines := []string{"# mi rc", "export EDITOR=vim", userLine}

	// Detección: (b) presente NO cuenta como "ya anotado" por install.
	if rcHasDir(lines, dir) {
		t.Fatal("la línea del usuario (b), sin marcador, no debe contar como anotada por install")
	}

	// Install con (b) presente: NO la trata como suya — AÑADE la línea
	// anotada (a) con el marcador.
	newLines, changed := rcWithLine(lines, dir)
	if !changed {
		t.Fatal("install con la línea del usuario (b) presente debió añadir la anotada, no confundirla con la suya (no-op)")
	}
	if len(newLines) != len(lines)+1 || newLines[len(newLines)-1] != rcLineFor(dir) {
		t.Fatalf("install debió añadir SU línea anotada al final: %q", newLines)
	}

	// Uninstall: borra SOLO (a) la anotada; (b) y (c) quedan EXACTAS
	// (mutación-reversión exacta).
	out, removed := rcWithoutDir(newLines, dir)
	if !removed {
		t.Fatal("debió quitar la línea anotada (a)")
	}
	if len(out) != len(lines) {
		t.Fatalf("el uninstall debió borrar SOLO la línea anotada; borró %d de %d: %q", len(newLines)-len(out), len(newLines), out)
	}
	for i := range lines {
		if out[i] != lines[i] {
			t.Fatalf("rc no restaurado exacto (mutación-reversión):\n--- got ---\n%q\n--- want ---\n%q", out, lines)
		}
	}

	// Sin línea anotada → uninstall no toca NADA: (b) jamás se borra.
	if out2, removed2 := rcWithoutDir(lines, dir); removed2 {
		t.Fatalf("sin línea anotada el uninstall no debe tocar nada (la línea (b) del usuario jamás): %q", out2)
	}
}

// ---------------------------------------------------------------- datos (R8)

// TestUninstallPurgeDataSinConfirmacion: --purge-data sin --yes y sin TTY →
// error claro (nada borrado) tras imprimir la advertencia R8 ANTES.
func TestUninstallPurgeDataWithoutConfirmation(t *testing.T) {
	tmp := isolateInstallEnv(t)
	fakeSourceBinary(t)
	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ps.HashKey, bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	opts := UninstallOptions{PurgeData: true, TaskName: testTaskName(t)}
	_, err = runUninstall(opts, bytes.NewReader(nil), &out)
	if err == nil || !strings.Contains(err.Error(), "requires interactive confirmation") {
		t.Fatalf("without confirmation it must reject with a clear message: %v", err)
	}
	// The R8 warning was printed BEFORE (and with hash.key present, its own separately).
	low := strings.ToLower(out.String())
	if !strings.Contains(low, "r8") || !strings.Contains(low, "irreversib") {
		t.Fatalf("missing the R8 warning BEFORE deleting:\n%s", out.String())
	}
	if !strings.Contains(low, "hash.key") {
		t.Fatalf("missing the separate hash.key warning:\n%s", out.String())
	}
	if _, serr := os.Stat(ps.Datadir); serr != nil {
		t.Fatal("without confirmation it must NOT delete the datadir")
	}
	if _, serr := os.Stat(ps.HashKey); serr != nil {
		t.Fatal("hash.key must not be deleted without confirmation")
	}
	_ = tmp
}

// TestUninstallPurgeDataConYes: --purge-data --yes (scripts) → borra
// datadir+config y la advertencia R8 quedó impresa antes.
func TestUninstallPurgeDataWithYes(t *testing.T) {
	isolateInstallEnv(t)
	fakeSourceBinary(t)
	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ps.HashKey, bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	opts := UninstallOptions{PurgeData: true, Yes: true, TaskName: testTaskName(t)}
	steps, err := runUninstall(opts, bytes.NewReader(nil), &out)
	if err != nil {
		t.Fatalf("purge con --yes: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "R8") {
		t.Fatalf("la advertencia R8 debe imprimirse incluso con --yes:\n%s", out.String())
	}
	if s := stepNamed(steps, "data"); s == nil || s.State != CheckOK {
		t.Fatalf("data step: %+v", s)
	}
	for _, dir := range []string{ps.Datadir, ps.ConfigDir} {
		if _, serr := os.Stat(dir); !os.IsNotExist(serr) {
			t.Fatalf("purge: %s should have been deleted", dir)
		}
	}
}

// TestUninstallDefaultConservaDatos: default → datadir+config CONSERVADOS y
// la ruta impresa en el paso (R8: hash.key intacta).
func TestUninstallDefaultPreservesData(t *testing.T) {
	isolateInstallEnv(t)
	fakeSourceBinary(t)
	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	steps, err := runUninstall(UninstallOptions{TaskName: testTaskName(t)}, bytes.NewReader(nil), &out)
	if err != nil {
		t.Fatalf("uninstall default: %v\n%s", err, out.String())
	}
	s := stepNamed(steps, "data")
	if s == nil || !strings.Contains(s.Detail, ps.Datadir) || !strings.Contains(s.Detail, "KEPT") {
		t.Fatalf("the data step must keep and print the path: %+v", s)
	}
	if _, serr := os.Stat(ps.Datadir); serr != nil {
		t.Fatal("the datadir must be KEPT by default")
	}
	if _, serr := os.Stat(ps.ConfigDir); serr != nil {
		t.Fatal("the config dir must be KEPT by default")
	}
}

// ---------------------------------------------------------------- help

// TestInstallUninstallHelp: ambos comandos se documentan en el root (cobra).
func TestInstallUninstallHelp(t *testing.T) {
	for _, args := range [][]string{{"install", "--help"}, {"uninstall", "--help"}} {
		var out bytes.Buffer
		root := NewRootCmd()
		root.SetOut(&out)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute(%v): %v", args, err)
		}
		got := out.String()
		want := []string{"scout", "user"}
		if args[0] == "install" {
			want = append(want, "--no-task", "--run-now")
		} else {
			want = append(want, "--purge-data", "--yes")
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("help %v sin %q:\n%s", args, w, got)
			}
		}
	}
	// El root lista ambos comandos.
	var out bytes.Buffer
	root := NewRootCmd()
	root.SetOut(&out)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "install") || !strings.Contains(out.String(), "uninstall") {
		t.Fatalf("root help sin install/uninstall:\n%s", out.String())
	}
}
