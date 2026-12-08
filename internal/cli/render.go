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

// colorEstadoCelda pinta la celda de ESTADO (Encargo 8, req 6): el estado del
// contrato §1.5 con su color; si la celda lleva el ÚLTIMO ESTADO CONOCIDO
// atenuado — "UNKNOWN (OK hace 20 h)" — esa parte extra va en gris:
// información adicional que NUNCA sustituye al estado. Sin color devuelve el
// texto tal cual (los ANSI jamás salen con NO_COLOR o pipe).
func colorEstadoCelda(s string) string {
	if i := strings.Index(s, " ("); i >= 0 && strings.HasSuffix(s, ")") {
		if !colorEnabled() {
			return s // NO_COLOR/pipe: texto plano, JAMÁS escapes (req 7)
		}
		return colorEstado(s[:i]) + ansiGray + s[i:] + ansiReset
	}
	return colorEstado(s)
}

// stripANSI elimina las secuencias de escape ANSI (CSI/ESC-x) de s.
func stripANSI(s string) string {
	var b strings.Builder
	inEsc := false
	for _, r := range s {
		switch {
		case r == '\x1b':
			inEsc = true
		case inEsc:
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false // byte final de la secuencia
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// visibleLen mide s en runes VISIBLES: los ANSI NO cuentan (el patrón que ya
// usaba la tabla con su texto sin color; Encargo 8, req 2: el recorte ignora
// los códigos de color al medir).
func visibleLen(s string) int { return runeLen(stripANSI(s)) }

// truncarVisible recorta s a n runes VISIBLES (los ANSI no cuentan) y, si el
// corte cae dentro de un color, cierra con reset para no sangrar el color a
// lo que siga en la línea.
func truncarVisible(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if visibleLen(s) <= n {
		return s
	}
	var b strings.Builder
	vis, inEsc, cut := 0, false, false
	for _, r := range s {
		if r == '\x1b' {
			inEsc = true
			b.WriteRune(r)
			continue
		}
		if inEsc {
			b.WriteRune(r)
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false
			}
			continue
		}
		if vis == n {
			cut = true
			break
		}
		b.WriteRune(r)
		vis++
	}
	if cut && strings.Contains(s, "\x1b[") {
		b.WriteString(ansiReset)
	}
	return b.String()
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

// flexCol es UNA columna FLEXIBLE del recorte por ancho de terminal
// (Encargo 8, req 2): cede hasta `min` y en el ORDEN de registro (ceden
// primero las registradas antes). ESTADO/MOTIVO/CONF nunca van en esta
// lista (prescripción del propietario: el contrato de estados no se recorta).
type flexCol struct {
	col int // índice de columna (0-based)
	min int // ancho mínimo que conserva
}

// table dibuja una tabla simple con cabecera y separador; las celdas van
// columnas → filas → celdas (ya con anchos calculados sobre el texto sin
// color, para que los ANSI no rompan el alineado).
type table struct {
	headers []string
	rows    [][]string
	colors  []func(string) string // por columna: transformador de color (o nil)
	// maxWidth (0 = sin tope — pipe/sin terminal conocida): ancho máximo de
	// cada fila renderizada (Encargo 8, req 2). Escalera de cedencia, en
	// orden: (1) las columnas FLEXIBLES ceden hasta su mínimo; (2) si aún no
	// cabe, se DESCARTAN columnas enteras de la derecha en el orden `drops`
	// (jamás ESTADO/MOTIVO/CONF — prescripción del propietario); (3) última
	// línea de defensa: recorte de la línea al ancho (terminales por debajo
	// de ~65 columnas, donde ni el núcleo protegido cabe).
	maxWidth int
	flex     []flexCol
	drops    []int
	lineTrim int
	// rowPaint (opcional): transformador POR FILA (índice de fila, celda) —
	// el resaltado de filas cambiadas del --live (req 5 del punto 4). Se
	// aplica solo a celdas sin color por columna (la columna ESTADO conserva
	// su color por estado).
	rowPaint func(row int, cell string) string
}

func newTable(headers ...string) *table { return &table{headers: headers} }

func (t *table) row(cells ...string) { t.rows = append(t.rows, cells) }

// setMaxWidth fija el ancho máximo de fila, las columnas flexibles EN ORDEN
// DE CEDENCIA y las columnas descartables EN ORDEN DE ABANDONO (Encargo 8,
// req 2).
func (t *table) setMaxWidth(ancho int, flex []flexCol, drops []int) {
	t.maxWidth = ancho
	t.flex = flex
	t.drops = drops
}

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
	widths := make([]int, len(t.headers))
	for i, h := range t.headers {
		widths[i] = runeLen(h)
	}
	for _, r := range t.rows {
		for i, c := range r {
			if i < len(widths) && runeLen(c) > widths[i] {
				widths[i] = runeLen(c)
			}
		}
	}
	if t.maxWidth > 0 {
		widths = t.encuadrar(widths)
	}
	// cols DESPUÉS del encuadre: el descarte de columnas (último recurso,
	// Encargo 8) reduce cabeceras, filas y anchos a la vez.
	cols := len(t.headers)
	// Cabecera + separador (el lineTrim del encuadre también los alcanza:
	// TODA fila del frame mide ≤ maxWidth — Encargo 8, req 2).
	writeRow(w, -1, t.headers, widths, nil, nil, t.lineTrim)
	seps := make([]string, cols)
	for i := range seps {
		seps[i] = strings.Repeat("-", widths[i])
	}
	writeRow(w, -1, seps, widths, nil, nil, t.lineTrim)
	for i, r := range t.rows {
		writeRow(w, i, r, widths, t.colors, t.rowPaint, t.lineTrim)
	}
}

// encuadrar recorta los anchos de columna para que cada fila quepa en
// t.maxWidth (Encargo 8, req 2). Escalera de cedencia:
//
//  1. las FLEXIBLES ceden EN ORDEN DE REGISTRO hasta su mínimo (con "…" en
//     la celda recortada) — UBICACIÓN/MODELO/TOKENS/ÚLTIMA MUESTRA y SESIÓN
//     al final (la identidad de la fila es lo último en ceder);
//  2. si AÚN no cabe, se DESCARTAN columnas enteras en el orden `drops`
//     (de derecha a izquierda; ESTADO/MOTIVO/CONF jamás en la lista);
//  3. si ni el núcleo protegido cabe (terminal < ~65 columnas), la línea se
//     recorta (lineTrim) — última línea de defensa, la fila SIEMPRE mide
//     ≤ maxWidth y jamás hace wrap.
func (t *table) encuadrar(widths []int) []int {
	needed := 0
	for _, wd := range widths {
		needed += wd
	}
	if len(widths) > 1 {
		needed += 2 * (len(widths) - 1) // separadores de 2 espacios
	}
	exceso := needed - t.maxWidth
	if exceso <= 0 {
		return widths
	}
	for _, f := range t.flex {
		if exceso <= 0 {
			break
		}
		if f.col >= len(widths) {
			continue
		}
		reducir := widths[f.col] - f.min
		if reducir > exceso {
			reducir = exceso
		}
		if reducir <= 0 {
			continue
		}
		widths[f.col] -= reducir
		exceso -= reducir
		for i, row := range t.rows {
			if f.col < len(row) {
				t.rows[i][f.col] = truncate(row[f.col], widths[f.col])
			}
		}
		if runeLen(t.headers[f.col]) > widths[f.col] {
			t.headers[f.col] = truncate(t.headers[f.col], widths[f.col])
		}
	}
	// (2) columnas enteras descartadas: quítalas de cabecera, filas y anchos
	// (el índice `d` es el ORIGINAL — se re-resuelve en la tabla viva).
	for _, d := range t.drops {
		if exceso <= 0 {
			break
		}
		pos := -1
		if d < len(widths) {
			pos = d
		}
		if pos < 0 {
			continue
		}
		if pos > 0 {
			exceso -= 2 // su separador también se va
		}
		exceso -= widths[pos]
		for i, row := range t.rows {
			if pos < len(row) {
				t.rows[i] = append(row[:pos:pos], row[pos+1:]...)
			}
		}
		t.headers = append(t.headers[:pos:pos], t.headers[pos+1:]...)
		if pos < len(t.colors) {
			// el transformador de color es POR COLUMNA: baja con ella (si
			// no, pintaría la columna que ocupa su sitio — el uppercase del
			// MOTIVO que mostraba el golden a 60 columnas).
			t.colors = append(t.colors[:pos:pos], t.colors[pos+1:]...)
		}
		widths = append(widths[:pos:pos], widths[pos+1:]...)
	}
	if exceso > 0 {
		t.lineTrim = t.maxWidth
	}
	return widths
}

func writeRow(w io.Writer, row int, cells []string, widths []int, colors []func(string) string, rowPaint func(int, string) string, lineTrim int) {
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
	// Último recurso del encuadre (Encargo 8, req 2): con la terminal más
	// estrecha que el mínimo de todas las columnas, la línea entera se
	// recorta — midiendo SIN los ANSI (visibleLen) para no romper el alineado.
	if lineTrim > 0 && visibleLen(line) > lineTrim {
		line = truncarVisible(line, lineTrim)
	}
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

// humanEdadCorta es la edad SIN el prefijo "hace " para la celda de ÚLTIMA
// MUESTRA (Encargo 8, req 2 — la columna YA se llama "ÚLTIMA MUESTRA": el
// prefijo repetía el título y engordaba el ancho fijo de la tabla; sin él,
// a 120 columnas entra la tabla completa sin recortar SESIÓN ni UBICACIÓN).
// La cabecera de status ("última muestra hace 1m") y el pie del --live
// ("datos de hace 2s") conservan la forma larga con humanAgo.
func humanEdadCorta(tsMS, nowMS int64) string {
	if tsMS <= 0 {
		return "nunca"
	}
	return strings.TrimPrefix(humanAgo(tsMS, nowMS), "hace ")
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
