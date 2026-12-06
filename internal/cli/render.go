package cli

// Render de salida de la CLI (§7): tabla de texto (sin dependencias — el
// binario no habla con nadie, §8.2), colores por estado según el mecanismo
// ÚNICO de color (color.go: colorEnabled — terminal + NO_COLOR/TERM=dumb +
// VT en Windows) con OK verde, WARNING amarillo, CRITICAL rojo, UNKNOWN gris,
// y formato humano de números y tiempos.

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// ANSI (§7 colores por estado; el --live usa el bold para resaltar filas
// que cambiaron desde el refresco anterior, req 5 del punto 4).
const (
	ansiReset  = "\x1b[0m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiRed    = "\x1b[31m"
	ansiGray   = "\x1b[90m"
	ansiBold   = "\x1b[1m"
)

// colorEstado pinta el estado (§7: OK/WARNING/CRITICAL/UNKNOWN). La decisión
// de color NO se pasa por parámetro: consulta la ÚNICA puerta (colorEnabled,
// color.go) resuelta una vez por ejecución.
func colorEstado(estado string) string {
	s := strings.ToUpper(estado)
	if !colorEnabled() {
		return s
	}
	switch strings.ToUpper(estado) {
	case "OK":
		return ansiGreen + s + ansiReset
	case "WARNING":
		return ansiYellow + s + ansiReset
	case "CRITICAL":
		return ansiRed + s + ansiReset
	case "WARN", "FAIL":
		return ansiYellow + s + ansiReset
	default:
		return ansiGray + s + ansiReset
	}
}

// tableCell es una celda: el texto SIN color (para calcular anchos) y su
// versión pintada (para la salida).
type tableCell struct {
	text  string
	width int // ancho en RUNES del texto visible (los ANSI no cuentan)
}

func runeLen(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}

// table dibuja una tabla simple con cabecera y separador; las celdas van
// columnas → filas → celdas (ya con anchos calculados sobre el texto sin
// color, para que los ANSI no rompan el alineado).
type table struct {
	headers []string
	rows    [][]string
	colors  []func(string) string // por columna: transformador de color (o nil)
	// rowPaint (opcional): transformador POR FILA (índice de fila, celda) —
	// el resaltado de filas cambiadas del --live (req 5 del punto 4). Se
	// aplica solo a celdas sin color por columna (la columna ESTADO conserva
	// su color por estado).
	rowPaint func(row int, cell string) string
}

func newTable(headers ...string) *table { return &table{headers: headers} }

func (t *table) row(cells ...string) { t.rows = append(t.rows, cells) }

// setColorFn registra el color por índice de columna (0-based).
func (t *table) setColorFn(col int, fn func(string) string) {
	for len(t.colors) <= col {
		t.colors = append(t.colors, nil)
	}
	t.colors[col] = fn
}

// setRowPaint registra el transformador por fila (resaltado del --live).
func (t *table) setRowPaint(fn func(row int, cell string) string) { t.rowPaint = fn }

func (t *table) render(w io.Writer) {
	cols := len(t.headers)
	widths := make([]int, cols)
	for i, h := range t.headers {
		widths[i] = runeLen(h)
	}
	for _, r := range t.rows {
		for i, c := range r {
			if i < cols && runeLen(c) > widths[i] {
				widths[i] = runeLen(c)
			}
		}
	}
	// Cabecera + separador.
	writeRow(w, -1, t.headers, widths, nil, nil)
	seps := make([]string, cols)
	for i := range seps {
		seps[i] = strings.Repeat("-", widths[i])
	}
	writeRow(w, -1, seps, widths, nil, nil)
	for i, r := range t.rows {
		writeRow(w, i, r, widths, t.colors, t.rowPaint)
	}
}

func writeRow(w io.Writer, row int, cells []string, widths []int, colors []func(string) string, rowPaint func(int, string) string) {
	var b strings.Builder
	for i := range widths {
		cell := ""
		if i < len(cells) {
			cell = cells[i]
		}
		visible := cell
		if colors != nil && i < len(colors) && colors[i] != nil {
			visible = colors[i](cell)
		} else if rowPaint != nil {
			visible = rowPaint(row, cell)
		}
		b.WriteString(visible)
		pad := widths[i] - runeLen(cell)
		if pad > 0 {
			b.WriteString(strings.Repeat(" ", pad))
		}
		b.WriteString("  ")
	}
	line := strings.TrimRight(b.String(), " ")
	fmt.Fprintln(w, line)
}

// humanTokens: 1234 → "1.2k", 5600000 → "5.6M".
func humanTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 10_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	case n >= 1000:
		return fmt.Sprintf("%.2fk", float64(n)/1_000)
	default:
		return fmt.Sprint(n)
	}
}

// humanMoney: costo con 4 decimales (costos de IA viven en centavos);
// $0 real es dato válido (D4).
func humanMoney(v float64) string { return fmt.Sprintf("$%.4f", v) }

// humanDur: duración legible (p. ej. "24h0m0s" → "24h").
func humanDur(d time.Duration) string {
	if d%(24*time.Hour) == 0 && d >= 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return d.String()
}

// humanAgo: "hace 2m" / "hace 3h" / "hace 5d" desde un epoch ms.
func humanAgo(tsMS, nowMS int64) string {
	if tsMS <= 0 {
		return "nunca"
	}
	d := time.Duration(nowMS-tsMS) * time.Millisecond
	if d < 0 {
		return "ahora"
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("hace %ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("hace %dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("hace %.1fh", d.Hours())
	default:
		return fmt.Sprintf("hace %dd", int(d.Hours()/24))
	}
}

// truncate: acorta un string largo con elipsis al final (ids de sesión).
func truncate(s string, n int) string {
	if n <= 0 || runeLen(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
