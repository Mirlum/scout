// Tests del autoborrado del uninstall (defecto observado en uso real): si el
// uninstall corre DESDE el binario instalado, Windows deniega borrar la imagen
// en ejecución ("Access is denied") y el usuario se queda sin desinstalar.
// El arreglo detecta self == dest y APARTA el binario con rename; el borrado
// del residuo queda diferido al final del proceso (o al siguiente
// install/uninstall). Los tests simulan la semántica del SO inyectando
// removeBinaryFile, sin necesitar un proceso real corriendo desde el fichero.
package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// denyRunningImage devuelve un removeBinaryFile que se comporta como Windows
// con la imagen en ejecución: deniega el borrado de los paths indicados.
func denyRunningImage(paths ...string) func(string) error {
	return func(p string) error {
		for _, denied := range paths {
			if samePathFold(p, denied) {
				return &os.PathError{Op: "remove", Path: p, Err: errors.New("Access is denied.")}
			}
		}
		return os.Remove(p)
	}
}

// stubSelf fija selfExePath a path durante el test.
func stubSelf(t *testing.T, path string) {
	t.Helper()
	prev := selfExePath
	selfExePath = func() (string, error) { return path, nil }
	t.Cleanup(func() { selfExePath = prev })
}

// stubRemove fija removeBinaryFile durante el test.
func stubRemove(t *testing.T, fn func(string) error) {
	t.Helper()
	prev := removeBinaryFile
	removeBinaryFile = fn
	t.Cleanup(func() { removeBinaryFile = prev })
}

// TestUninstallAutoborradoAparta (mutación-reversión): con este proceso
// corriendo DESDE dest, el paso NO llama a remove(dest) — lo aparta y borra el
// residuo. Sin la detección de self, remove(dest) devuelve access denied y el
// paso falla: el test cae.
func TestUninstallAutoborradoAparta(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("solo Windows deniega borrar la imagen del proceso en ejecución")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "agentwatch.exe")
	if err := os.WriteFile(dest, []byte("binario de prueba"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubSelf(t, dest)
	if !selfRunningFrom(dest) {
		t.Fatalf("selfRunningFrom(%q) debe ser true: el binario instalado ES este proceso", dest)
	}
	removedDest := false
	stubRemove(t, func(p string) error {
		if samePathFold(p, dest) {
			removedDest = true // el código viejo llegaba aquí y fallaba
		}
		return denyRunningImage(dest)(p)
	})

	b := &checkBuilder{}
	removeBinaryStep(b, dest)

	if removedDest {
		t.Fatal("el paso intentó borrar la imagen en ejecución: debía apartarla (rename) antes de borrar")
	}
	if b.fails != 0 {
		t.Fatalf("el autoborrado no debe fallar (exit 0): %+v", b.checks)
	}
	if fileExists(dest) {
		t.Fatalf("%s sigue existiendo: debía apartarse", dest)
	}
	if fileExists(dest + staleSelfSuffix) {
		t.Fatalf("el residuo %s debía borrarse (no estaba bloqueado en el test)", dest+staleSelfSuffix)
	}
	if len(b.checks) != 1 || b.checks[0].State != CheckOK || !strings.Contains(b.checks[0].Detail, "binario") {
		t.Fatalf("paso inesperado: %+v", b.checks)
	}
}

// TestUninstallAutoborradoResiduoDiferido: si Windows también bloquea el
// fichero ya renombrado, el paso sigue siendo OK y deja el residuo, que limpia
// cleanStaleBinary en el siguiente arranque.
func TestUninstallAutoborradoResiduoDiferido(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("borrado diferido del residuo solo aplica a Windows")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "agentwatch.exe")
	if err := os.WriteFile(dest, []byte("binario de prueba"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubSelf(t, dest)
	stale := dest + staleSelfSuffix
	stubRemove(t, denyRunningImage(dest, stale))

	b := &checkBuilder{}
	removeBinaryStep(b, dest)

	if b.fails != 0 {
		t.Fatalf("el residuo diferido no es un fallo: %+v", b.checks)
	}
	if fileExists(dest) {
		t.Fatalf("%s sigue existiendo: debía apartarse", dest)
	}
	if !fileExists(stale) {
		t.Fatalf("debía quedar el residuo %s para el siguiente arranque", stale)
	}
	if len(b.checks) != 1 || !strings.Contains(b.checks[0].Detail, "apartado") {
		t.Fatalf("el detalle debe explicar el borrado diferido: %+v", b.checks)
	}

	// El siguiente install/uninstall ya no está bloqueado: limpia el residuo.
	stubRemove(t, os.Remove)
	if cleaned := cleanStaleBinary(dest); cleaned == "" {
		t.Fatal("cleanStaleBinary debía borrar el residuo")
	}
	if fileExists(stale) {
		t.Fatalf("el residuo %s debía borrarse", stale)
	}
}

// TestUninstallAutoborradoResiduoBloqueado: si un <dest>.old previo sigue
// bloqueado, Windows no permite renombrar ENCIMA del existente. El paso usa un
// nombre único por PID en vez de fallar (antes: rename fallaba → exit 3 falso).
func TestUninstallAutoborradoResiduoBloqueado(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("rename-sobre-existente solo aplica a Windows")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "agentwatch.exe")
	if err := os.WriteFile(dest, []byte("binario de prueba"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldResidue := dest + staleSelfSuffix
	if err := os.WriteFile(oldResidue, []byte("residuo bloqueado"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubSelf(t, dest)
	stubRemove(t, denyRunningImage(dest, oldResidue))
	var renamedTo string
	prevRename := renameBinaryFile
	renameBinaryFile = func(from, to string) error { renamedTo = to; return os.Rename(from, to) }
	t.Cleanup(func() { renameBinaryFile = prevRename })

	b := &checkBuilder{}
	removeBinaryStep(b, dest)

	if b.fails != 0 {
		t.Fatalf("un residuo bloqueado NO debe impedir desinstalar: %+v", b.checks)
	}
	if fileExists(dest) {
		t.Fatalf("%s debía apartarse", dest)
	}
	if !fileExists(oldResidue) {
		t.Fatalf("el residuo bloqueado %s debía conservarse", oldResidue)
	}
	unique := fmt.Sprintf("%s%s-%d", dest, staleSelfSuffix, os.Getpid())
	if renamedTo != unique {
		t.Fatalf("debía renombrarse a %s al estar %s bloqueado; se usó %q", unique, oldResidue, renamedTo)
	}
}

// TestUninstallRenameFallaEsFailHonesto: si ni el rename es posible, el paso
// falla con la instrucción correcta (exit 3 honesto: el binario sigue ahí).
func TestUninstallRenameFallaEsFailHonesto(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("solo Windows deniega borrar la imagen en ejecución")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "agentwatch.exe")
	if err := os.WriteFile(dest, []byte("binario de prueba"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubSelf(t, dest)
	stubRemove(t, denyRunningImage(dest))
	prevRename := renameBinaryFile
	renameBinaryFile = func(string, string) error { return errors.New("Access is denied.") }
	t.Cleanup(func() { renameBinaryFile = prevRename })

	b := &checkBuilder{}
	removeBinaryStep(b, dest)

	if b.fails != 1 {
		t.Fatalf("un rename imposible debe ser FAIL (exit 3): %+v", b.checks)
	}
	if len(b.checks) != 1 || b.checks[0].State != CheckFAIL || !strings.Contains(b.checks[0].Detail, "OTRA copia") {
		t.Fatalf("el FAIL debe indicar ejecutar desde otra copia: %+v", b.checks)
	}
	if !fileExists(dest) {
		t.Fatalf("%s no debía desaparecer si el rename falló", dest)
	}
}

// TestUninstallNoBorraCarpetaCompartida (mutación-reversión del bloqueante):
// el paso borra la carpeta SOLO si es la exclusiva de agentwatch. Una carpeta
// vacía que no lo es (p. ej. ~/.local/bin en POSIX, o cualquier otra aquí)
// debe sobrevivir. Con el borrado incondicional anterior, este test falla.
func TestUninstallNoBorraCarpetaCompartida(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "agentwatch")
	if err := os.WriteFile(dest, []byte("binario de prueba"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubSelf(t, filepath.Join(t.TempDir(), "otra-copia"))

	b := &checkBuilder{}
	removeBinaryStep(b, dest)

	if b.fails != 0 {
		t.Fatalf("el borrado no debe fallar: %+v", b.checks)
	}
	if fileExists(dest) {
		t.Fatalf("%s debía borrarse", dest)
	}
	if !dirExists(dir) {
		t.Fatal("la carpeta NO exclusiva de agentwatch no debía borrarse aunque quedara vacía")
	}
}

// TestUninstallBorraDesdeOtraCopia: la regresión del camino normal — si este
// proceso NO corre desde dest, el borrado es directo y correcto.
func TestUninstallBorraDesdeOtraCopia(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "agentwatch.exe")
	if err := os.WriteFile(dest, []byte("binario de prueba"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubSelf(t, filepath.Join(dir, "otra-copia.exe"))

	b := &checkBuilder{}
	removeBinaryStep(b, dest)

	if b.fails != 0 {
		t.Fatalf("el borrado desde otra copia no debe fallar: %+v", b.checks)
	}
	if fileExists(dest) {
		t.Fatalf("%s debía borrarse", dest)
	}
	if len(b.checks) != 1 || b.checks[0].State != CheckOK {
		t.Fatalf("paso inesperado: %+v", b.checks)
	}
}
