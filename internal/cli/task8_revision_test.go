package cli

// Revisión del Encargo 8 (prescripción de revisión): tests del recorte
// one-shot con TTY (la escalera de cedencia aplicada al render de `status`),
// de la celda compuesta atenuada CON color activo y del recorte de
// cabecera/resumen al ancho (la MISMA regla del frame del --live).

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/daemon"
)

// salGolden es el SaludDaemon de los tests de render (el mismo del golden).
func healthGolden(view *StatusView) DaemonHealth {
	return DaemonHealth{
		Probe:        daemon.LockProbe{Exists: true, HolderPID: 999999, PIDAlive: true},
		Running:      true,
		LastSampleMS: view.LastSampleMS,
		StaleAfter:   15 * time.Minute,
	}
}

// ---------------------------------------------------------------- menor 5a

// TestRecorteOneShotConTTY: `renderStatusTableAncho` con ancho > 0 aplica la
// escalera de cedencia COMPLETA del Encargo 8 (req 2) al render one-shot:
// descarte de columnas de la derecha a 60, filas ≤ ancho (medición SIN ANSI)
// y CONF completo (v1.17: los REASON humanos achican la columna y CONF entra
// completo también a 60). En pipe (ancho 0) la fila va completa.
func TestTruncationOneShotWithTTY(t *testing.T) {
	base := time.Unix(1_765_000_000, 0).UTC()
	view, _ := goldenView(base)
	health := healthGolden(view)

	for _, c := range []struct {
		width    int
		wantDrop string // columna que NO debe estar (descartada a la derecha)
		wantConf string // forma de CONF esperada
	}{
		// v1.17: los REASON en texto humano ("recent activity" < "actividad_reciente")
		// achican la columna y CONF entra COMPLETO también a 60 (la expectativa
		// documentada en DESIGN §7 —"CONF recortado a 60"— quedó obsoleta: el
		// golden de 60 se regeneró con la tabla humana).
		{60, "LOCATION", "estimated"},
		{120, "", "estimated"}, // palabra completa (req 5 del commit 9ebade7)
	} {
		var buf bytes.Buffer
		renderStatusTableWidth(&buf, view, health, c.width)
		out := buf.String()
		for i, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if n := visibleLen(l); n > c.width {
				t.Errorf("ancho %d: línea %d mide %d > %d columnas (la escalera no aplicó): %q", c.width, i+1, n, c.width, l)
			}
		}
		if c.wantDrop != "" && strings.Contains(out, c.wantDrop) {
			t.Errorf("ancho %d: la columna %s debió DESCARTARSE y sigue en la tabla:\n%s", c.width, c.wantDrop, out)
		}
		if !strings.Contains(out, c.wantConf) {
			t.Errorf("ancho %d: CONF sin la forma esperada %q:\n%s", c.width, c.wantConf, out)
		}
	}

	// Pipe (ancho 0): sin consola conocida, la fila va COMPLETA.
	var buf bytes.Buffer
	renderStatusTableWidth(&buf, view, health, 0)
	out := buf.String()
	for _, col := range []string{"MODEL", "LOCATION", "LAST SAMPLE", "estimated"} {
		if !strings.Contains(out, col) {
			t.Errorf("pipe (ancho 0): la fila completa perdió %q:\n%s", col, out)
		}
	}
}

// ---------------------------------------------------------------- menor 5c

// TestRecorteOneShotCabeceraYResumen: la MISMA regla de ancho (Encargo 8,
// req 2) alcanza a la cabecera y al resumen del one-shot con TTY — toda
// línea del render mide ≤ ancho (en el --live ya era así; el one-shot
// quedó alineado en la revisión).
func TestTruncationOneShotHeaderAndSummary(t *testing.T) {
	base := time.Unix(1_765_000_000, 0).UTC()
	view, _ := goldenView(base)
	health := healthGolden(view)

	var buf bytes.Buffer
	renderStatusTableWidth(&buf, view, health, 60)
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	// [0] = cabecera, [1] = primera línea del resumen (ambas > 60 sin
	// recorte): el recorte one-shot las deja EXACTAMENTE en el ancho.
	for _, i := range []int{0, 1} {
		if i >= len(lines) {
			t.Fatalf("el render one-shot tiene menos líneas de las esperadas:\n%s", buf.String())
		}
		if n := visibleLen(lines[i]); n != 60 {
			t.Errorf("línea %d (cabecera/resumen) mide %d, want 60 (recortada al ancho): %q", i+1, n, lines[i])
		}
	}
}

// ---------------------------------------------------------------- menor 5b

// TestCeldaCompuestaConColorActivo: la celda compuesta atenuada
// ("UNKNOWN (OK hace 20.0h)") CON color activo (setupColorMode always — la
// mecánica única del punto 2): el estado lleva SU color, el paréntesis va
// atenuado en gris y nada desalinea la tabla (el padding se calcula sobre
// el texto sin color; visibleLen de cada línea es correcta).
func TestCompositeCellWithColorEnabled(t *testing.T) {
	base := time.Unix(1_765_000_000, 0).UTC()
	view, _ := goldenView(base)
	health := healthGolden(view)

	// Color SIEMPRE por el MISMO cable del binario (flag --color=always),
	// no escribiendo el global a mano.
	root := NewRootCmd()
	cmd, _, err := root.Find([]string{"status"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.ParseFlags([]string{"--color=always"}); err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer outR.Close()
	defer outW.Close()
	t.Cleanup(func() { colorOn = false })
	setupColorMode(cmd, defaultCfg(), outW)
	if !colorOn {
		t.Fatal("precondición: --color=always no activó el color")
	}

	var colored bytes.Buffer
	buildStatusTable(view, health, nil, 0).render(&colored)
	colorOn = false // la MISMA tabla sin color (pipe/NO_COLOR jamás llevan ANSI)
	var plain bytes.Buffer
	buildStatusTable(view, health, nil, 0).render(&plain)

	if strings.Contains(plain.String(), "\x1b[") {
		t.Fatalf("sin color salieron ANSI:\n%q", plain.String())
	}
	// Composición: estado con su color y el paréntesis ATENUADO (ansiGray),
	// cerrado con reset — nada sangra a las celdas siguientes.
	want := ansiGray + "UNKNOWN" + ansiReset + ansiGray + " (OK 20.0h ago)" + ansiReset
	if !strings.Contains(colored.String(), want) {
		t.Fatalf("la celda compuesta con color no tiene la composición esperada (%q):\n%q", want, colored.String())
	}
	// Sin desalinear: quitando los ANSI, la tabla es EXACTAMENTE la plana.
	if got := stripANSI(colored.String()); got != plain.String() {
		t.Fatalf("los ANSI desalinean la tabla (stripANSI ≠ versión plana):\n--- CON COLOR (plano) ---\n%s\n--- SIN COLOR ---\n%s", got, plain.String())
	}
	for i, l := range strings.Split(strings.TrimSuffix(colored.String(), "\n"), "\n") {
		if n, m := visibleLen(l), runeLen(stripANSI(l)); n != m {
			t.Fatalf("línea %d: visibleLen %d ≠ runes visibles %d (desalineado): %q", i+1, n, m, l)
		}
	}
}
