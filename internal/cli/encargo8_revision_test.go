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

	"github.com/duvango/mirlum/internal/daemon"
)

// salGolden es el SaludDaemon de los tests de render (el mismo del golden).
func salGolden(view *StatusView) SaludDaemon {
	return SaludDaemon{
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
// y CONF completo a 120. En pipe (ancho 0) la fila va completa.
func TestRecorteOneShotConTTY(t *testing.T) {
	base := time.Unix(1_765_000_000, 0).UTC()
	view, _ := vistaGolden(base)
	sal := salGolden(view)

	for _, c := range []struct {
		ancho    int
		wantDrop string // columna que NO debe estar (descartada a la derecha)
		wantConf string // forma de CONF: recortada a 60 (documentado), completa a 120
	}{
		{60, "HARNESS", "estim"}, // sin "estimado": lineTrim recorta CONF (DESIGN §7)
		{120, "", "estimado"},    // palabra completa (req 5 del commit 9ebade7)
	} {
		var buf bytes.Buffer
		renderStatusTableAncho(&buf, view, sal, c.ancho)
		out := buf.String()
		for i, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if n := visibleLen(l); n > c.ancho {
				t.Errorf("ancho %d: línea %d mide %d > %d columnas (la escalera no aplicó): %q", c.ancho, i+1, n, c.ancho, l)
			}
		}
		if c.wantDrop != "" && strings.Contains(out, c.wantDrop) {
			t.Errorf("ancho %d: la columna %s debió DESCARTARSE y sigue en la tabla:\n%s", c.ancho, c.wantDrop, out)
		}
		if !strings.Contains(out, c.wantConf) {
			t.Errorf("ancho %d: CONF sin la forma esperada %q:\n%s", c.ancho, c.wantConf, out)
		}
		if c.ancho == 60 && strings.Contains(out, "estimado") {
			t.Errorf("ancho 60: CONF salió completo ('estimado') — contradice el golden a 60 columnas (expectativa documentada en DESIGN §7):\n%s", out)
		}
	}

	// Pipe (ancho 0): sin consola conocida, la fila va COMPLETA.
	var buf bytes.Buffer
	renderStatusTableAncho(&buf, view, sal, 0)
	out := buf.String()
	for _, col := range []string{"HARNESS", "UBICACIÓN", "ÚLTIMA MUESTRA", "estimado"} {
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
func TestRecorteOneShotCabeceraYResumen(t *testing.T) {
	base := time.Unix(1_765_000_000, 0).UTC()
	view, _ := vistaGolden(base)
	sal := salGolden(view)

	var buf bytes.Buffer
	renderStatusTableAncho(&buf, view, sal, 60)
	linhas := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	// [0] = cabecera, [1] = primera línea del resumen (ambas > 60 sin
	// recorte): el recorte one-shot las deja EXACTAMENTE en el ancho.
	for _, i := range []int{0, 1} {
		if i >= len(linhas) {
			t.Fatalf("el render one-shot tiene menos líneas de las esperadas:\n%s", buf.String())
		}
		if n := visibleLen(linhas[i]); n != 60 {
			t.Errorf("línea %d (cabecera/resumen) mide %d, want 60 (recortada al ancho): %q", i+1, n, linhas[i])
		}
	}
}

// ---------------------------------------------------------------- menor 5b

// TestCeldaCompuestaConColorActivo: la celda compuesta atenuada
// ("UNKNOWN (OK hace 20.0h)") CON color activo (setupColorMode always — la
// mecánica única del punto 2): el estado lleva SU color, el paréntesis va
// atenuado en gris y nada desalinea la tabla (el padding se calcula sobre
// el texto sin color; visibleLen de cada línea es correcta).
func TestCeldaCompuestaConColorActivo(t *testing.T) {
	base := time.Unix(1_765_000_000, 0).UTC()
	view, _ := vistaGolden(base)
	sal := salGolden(view)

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

	var con bytes.Buffer
	buildStatusTable(view, sal, nil, 0).render(&con)
	colorOn = false // la MISMA tabla sin color (pipe/NO_COLOR jamás llevan ANSI)
	var sin bytes.Buffer
	buildStatusTable(view, sal, nil, 0).render(&sin)

	if strings.Contains(sin.String(), "\x1b[") {
		t.Fatalf("sin color salieron ANSI:\n%q", sin.String())
	}
	// Composición: estado con su color y el paréntesis ATENUADO (ansiGray),
	// cerrado con reset — nada sangra a las celdas siguientes.
	want := ansiGray + "UNKNOWN" + ansiReset + ansiGray + " (OK hace 20.0h)" + ansiReset
	if !strings.Contains(con.String(), want) {
		t.Fatalf("la celda compuesta con color no tiene la composición esperada (%q):\n%q", want, con.String())
	}
	// Sin desalinear: quitando los ANSI, la tabla es EXACTAMENTE la plana.
	if got := stripANSI(con.String()); got != sin.String() {
		t.Fatalf("los ANSI desalinean la tabla (stripANSI ≠ versión plana):\n--- CON COLOR (plano) ---\n%s\n--- SIN COLOR ---\n%s", got, sin.String())
	}
	for i, l := range strings.Split(strings.TrimSuffix(con.String(), "\n"), "\n") {
		if n, m := visibleLen(l), runeLen(stripANSI(l)); n != m {
			t.Fatalf("línea %d: visibleLen %d ≠ runes visibles %d (desalineado): %q", i+1, n, m, l)
		}
	}
}
