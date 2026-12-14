//go:build !windows

// Tests de install/uninstall en POSIX: idempotencia con HOME temporal (rc del
// shell real bajo el tmp, jamás el del usuario), escritura de la unidad
// systemd --user (Linux) / LaunchAgent (macOS) con warning honesto si el
// supervisor no está disponible, y stop del daemon por señal. La EJECUCIÓN
// real de systemctl/launchctl queda [A VERIFICAR por CI] (mac/linux).
package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/paths"
)

// TestInstallUninstallIdempotentePOSIX: install ×2 → uninstall ×2 con HOME
// temporal (los rcs y la unidad/plist caen bajo el tmp). El flujo corre SIN
// autostart (NoTask) para no activar supervisores del runner de CI; el
// archivo de autostart se verifica en TestInstallAutostartEscritoPOSIX.
func TestInstallUninstallIdempotentePOSIX(t *testing.T) {
	home := isolateInstallEnv(t)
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
		t.Fatalf("binario no copiado a %s", dest)
	}
	// PATH anotado en el rc del shell.
	rc := filepath.Join(home, ".profile")
	if !rcFileContains(rc, dirOf(dest)) {
		t.Fatalf("%s sin la línea del PATH:\n%s", rc, slurp(rc))
	}

	// Segunda install: PATH ya anotado (idempotente).
	steps2, err := runInstall(InstallOptions{NoTask: true, TaskName: taskName})
	if err != nil {
		t.Fatalf("install idempotente: %v\n%s", err, renderStepsString(steps2))
	}
	if s := stepNamed(steps2, "PATH de usuario"); s == nil || !strings.Contains(s.Detail, "ya está") {
		t.Fatalf("PATH idempotente: %+v", s)
	}

	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	steps3, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out)
	if err != nil {
		t.Fatalf("uninstall: %v\n%s\n%s", err, renderStepsString(steps3), out.String())
	}
	if fileExists(dest) {
		t.Fatal("binario debió borrarse")
	}
	if rcFileContains(rc, dirOf(dest)) {
		t.Fatalf("%s aún contiene el entry del PATH:\n%s", rc, slurp(rc))
	}
	if s := stepNamed(steps3, "datos"); s == nil || !strings.Contains(s.Detail, "CONSERVADOS") {
		t.Fatalf("datos: %+v", s)
	}
	if _, serr := os.Stat(ps.Datadir); serr == nil {
		t.Fatalf("sin purge, el datadir %s no debía existir", ps.Datadir)
	}

	// Segundo uninstall: idempotente → exit 0.
	var out2 bytes.Buffer
	steps4, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out2)
	if err != nil {
		t.Fatalf("uninstall idempotente debe salir 0: %v\n%s", err, renderStepsString(steps4))
	}
	if s := stepNamed(steps4, "instalación"); s == nil || !strings.Contains(s.Detail, "nada que desinstalar") {
		t.Fatalf("mensaje idempotente: %+v", s)
	}
}

// TestInstallAutostartEscritoPOSIX: el ARCHIVO de autostart del usuario se
// escribe correcto (unidad systemd --user en Linux, LaunchAgent en macOS) —
// contenido verificado contra las plantillas golden. La activación real
// (systemctl/launchctl) queda [A VERIFICAR por CI].
func TestInstallAutostartEscritoPOSIX(t *testing.T) {
	isolateInstallEnv(t)
	fakeSourceBinary(t)
	_, dest, err := installDest()
	if err != nil {
		t.Fatal(err)
	}
	b := &checkBuilder{}
	path := writeAutostartPOSIX(b, dest)
	if path == "" {
		t.Fatalf("autostart no escrito:\n%s", renderStepsString(b.checks))
	}
	if !fileExists(path) {
		t.Fatalf("autostart no existe: %s", path)
	}
	content := slurp(path)
	switch runtime.GOOS {
	case "linux":
		if want := systemdUnitContent(dest, homeDirForTest(t)); content != want {
			t.Fatalf("unidad no coincide con la plantilla:\n--- got ---\n%s\n--- want ---\n%s", content, want)
		}
	case "darwin":
		if want := launchdPlistContent(dest); content != want {
			t.Fatalf("plist no coincide con la plantilla:\n--- got ---\n%s\n--- want ---\n%s", content, want)
		}
	}
	// Uninstall lo quita (idempotente, supervisor best-effort).
	var out bytes.Buffer
	steps, err := runUninstall(UninstallOptions{TaskName: testTaskName(t)}, bytes.NewReader(nil), &out)
	if err != nil {
		t.Fatalf("uninstall con autostart presente: %v\n%s", err, renderStepsString(steps))
	}
	if fileExists(path) {
		t.Fatalf("autostart debió borrarse: %s", path)
	}
}

// TestInstallPATHSesionYaContiene: si ~/.local/bin ya está en el PATH de la
// sesión, install NO toca ningún rc (idempotente).
func TestInstallPATHSesionYaContiene(t *testing.T) {
	isolateInstallEnv(t)
	fakeSourceBinary(t)
	_, dest, err := installDest()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+dirOf(dest))
	steps, err := runInstall(InstallOptions{NoTask: true, TaskName: testTaskName(t)})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if s := stepNamed(steps, "PATH de usuario"); s == nil || !strings.Contains(s.Detail, "ya está en el PATH de la sesión") {
		t.Fatalf("PATH de sesión: %+v", s)
	}
	home, _ := homeDirOrErr()
	for _, rc := range []string{".profile", ".bashrc", ".zshrc"} {
		if rcFileContains(filepath.Join(home, rc), dirOf(dest)) {
			t.Fatalf("%s no debía escribirse", rc)
		}
	}
}

// TestUninstallRcSoloLineasMirlum (mutación-reversión): uninstall borra
// SOLO las líneas del entry; el resto del rc queda EXACTO.
func TestUninstallRcSoloLineasMirlum(t *testing.T) {
	home := isolateInstallEnv(t)
	fakeSourceBinary(t)
	taskName := testTaskName(t)
	_, dest, err := installDest()
	if err != nil {
		t.Fatal(err)
	}
	dir := dirOf(dest)

	rc := filepath.Join(home, ".profile")
	original := "# mi rc\nexport EDITOR=vim\nexport PATH=\"" + dir + ":$PATH\"  # mirlum (install)\n"
	if err := os.WriteFile(rc, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	// Instalado (rc ya anotado): install no duplica.
	if _, err := runInstall(InstallOptions{NoTask: true, TaskName: taskName}); err != nil {
		t.Fatal(err)
	}
	if got := slurp(rc); strings.Count(got, dir) != 1 {
		t.Fatalf("install debió respetar la línea existente:\n%s", got)
	}

	var out bytes.Buffer
	if _, err := runUninstall(UninstallOptions{TaskName: taskName}, bytes.NewReader(nil), &out); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	want := "# mi rc\nexport EDITOR=vim\n"
	if got := slurp(rc); got != want {
		t.Fatalf("rc no restaurado exactamente:\n--- got ---\n%q\n--- want ---\n%q", got, want)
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

func dirOf(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == os.PathSeparator {
			return p[:i]
		}
	}
	return p
}

func rcFileContains(path, dir string) bool {
	lines, err := readRcLines(path)
	if err != nil {
		return false
	}
	return rcHasDir(lines, dir)
}

// homeDirForTest: el home del entorno de test ya aislado (installEnvIsolate).
func homeDirForTest(t *testing.T) string {
	t.Helper()
	home, err := homeDirOrErr()
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func slurp(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "<sin archivo>"
	}
	return string(b)
}
