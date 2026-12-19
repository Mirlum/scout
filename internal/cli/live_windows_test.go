//go:build windows

package cli

// Aceptación del punto 4 en Windows: "Ctrl+C deja la terminal utilizable".
// La secuencia de escapes se prueba portable (TestLiveTerminalSecuencias,
// TestLiveCtrlCRestauraTerminal); AQUÍ se prueba el mecanismo de MODO DE
// CONSOLA: el modo observado al ENTRAR (saveConsoleMode, vía GetConsoleMode
// — el mismo handle/VT del punto 2) vuelve EXACTAMENTE con
// restoreConsoleMode — la MISMA llamada que liveScreen.restore ejecuta en
// el camino de Ctrl+C.

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestLiveRestoresWindowsConsoleMode(t *testing.T) {
	// La consola REAL (CONOUT$): go test la tiene cuando corre en un
	// terminal; bajo un pipe de CI se salta (la secuencia de escapes ya
	// está cubierta portable y por CI de mac/linux).
	h, err := windows.CreateFile(
		windows.StringToUTF16Ptr("CONOUT$"),
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Skip("sin consola real disponible (stdout de CI redirigido)")
	}
	f := os.NewFile(uintptr(h), "CONOUT$")
	t.Cleanup(func() { f.Close() })

	var m0 uint32
	if err := windows.GetConsoleMode(windows.Handle(f.Fd()), &m0); err != nil {
		t.Skipf("GetConsoleMode sobre CONOUT$ falló: %v", err)
	}

	// El camino del --live: guardar → (la sesión en pantalla alterna) →
	// restaurar con la MISMA función que usa liveScreen.restore tras Ctrl+C.
	mode, ok := saveConsoleMode(f)
	if !ok {
		t.Fatal("saveConsoleMode no observó el modo de una consola válida")
	}
	if mode != m0 {
		t.Fatalf("el modo guardado %d no coincide con el real %d", mode, m0)
	}

	// Alterar el modo (como lo haría la sesión VT del --live) y devolverlo.
	altered := m0 ^ windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
	if err := windows.SetConsoleMode(windows.Handle(f.Fd()), altered); err != nil {
		t.Skipf("la consola no permite alterar el modo: %v", err)
	}
	if !restoreConsoleMode(f, m0) {
		t.Fatal("restoreConsoleMode falló: la terminal quedaría inservible tras Ctrl+C")
	}
	var m1 uint32
	if err := windows.GetConsoleMode(windows.Handle(f.Fd()), &m1); err != nil {
		t.Fatalf("GetConsoleMode tras restaurar: %v", err)
	}
	if m1 != m0 {
		t.Fatalf("el modo de consola NO quedó como estaba: antes %d, después %d", m0, m1)
	}
}
