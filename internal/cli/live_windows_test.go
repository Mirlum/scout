//go:build windows

package cli

// Point 4 acceptance on Windows: "Ctrl+C leaves the terminal usable".
// The escape sequence is tested portably (TestLiveTerminalSecuencias,
// TestLiveCtrlCRestauraTerminal); HERE the CONSOLE MODE mechanism is tested:
// the mode observed on ENTRY (saveConsoleMode, via GetConsoleMode
// — the same handle/VT as point 2) comes back EXACTLY with
// restoreConsoleMode — the SAME call liveScreen.restore runs on the
// Ctrl+C path.

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestLiveRestoresWindowsConsoleMode(t *testing.T) {
	// The REAL console (CONOUT$): go test has it when it runs in a
	// terminal; under a CI pipe it is skipped (the escape sequence is
	// already covered portably and by mac/linux CI).
	h, err := windows.CreateFile(
		windows.StringToUTF16Ptr("CONOUT$"),
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Skip("no real console available (CI stdout redirected)")
	}
	f := os.NewFile(uintptr(h), "CONOUT$")
	t.Cleanup(func() { f.Close() })

	var m0 uint32
	if err := windows.GetConsoleMode(windows.Handle(f.Fd()), &m0); err != nil {
		t.Skipf("GetConsoleMode on CONOUT$ failed: %v", err)
	}

	// The --live path: save → (the on-screen session alters it) →
	// restore with the SAME function liveScreen.restore uses after Ctrl+C.
	mode, ok := saveConsoleMode(f)
	if !ok {
		t.Fatal("saveConsoleMode did not observe the mode of a valid console")
	}
	if mode != m0 {
		t.Fatalf("the saved mode %d does not match the real one %d", mode, m0)
	}

	// Alter the mode (as the --live VT session would) and put it back.
	altered := m0 ^ windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
	if err := windows.SetConsoleMode(windows.Handle(f.Fd()), altered); err != nil {
		t.Skipf("the console does not allow altering the mode: %v", err)
	}
	if !restoreConsoleMode(f, m0) {
		t.Fatal("restoreConsoleMode failed: the terminal would be unusable after Ctrl+C")
	}
	var m1 uint32
	if err := windows.GetConsoleMode(windows.Handle(f.Fd()), &m1); err != nil {
		t.Fatalf("GetConsoleMode after restoring: %v", err)
	}
	if m1 != m0 {
		t.Fatalf("the console mode was NOT left as it was: before %d, after %d", m0, m1)
	}
}
