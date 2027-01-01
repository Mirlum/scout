package cli

// CLI output render (§7): text table (no dependencies — the
// binary talks to nobody, §8.2), colors per state according to the UNIQUE
// color mechanism (color.go: colorEnabled — terminal + NO_COLOR/TERM=dumb +
// VT on Windows) with green OK, yellow WARNING, red CRITICAL, gray UNKNOWN,
// and human formatting of numbers and times.

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// ANSI (§7 colors per state; --live uses bold to highlight rows
// that changed since the previous refresh, req 5 of point 4).
const (
	ansiReset  = "\x1b[0m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiRed    = "\x1b[31m"
	ansiGray   = "\x1b[90m"
	ansiBold   = "\x1b[1m"
)

// colorState paints the state (§7: OK/WARNING/CRITICAL/UNKNOWN). The color
// decision is NOT passed as a parameter: it queries the UNIQUE gate (colorEnabled,
// color.go) resolved once per execution.
func colorState(state string) string {
	s := strings.ToUpper(state)
	if !colorEnabled() {
		return s
	}
	switch strings.ToUpper(state) {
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

// colorStateCell paints the STATE cell (Task 8, req 6): the contract §1.5
// state with its color; if the cell carries the dimmed LAST KNOWN STATE —
// "UNKNOWN (OK 20.0h ago)" — that extra part goes in gray:
// additional information that NEVER replaces the state. Without color it
// returns the text as is (ANSI never comes out with NO_COLOR or pipe).
func colorStateCell(s string) string {
	if i := strings.Index(s, " ("); i >= 0 && strings.HasSuffix(s, ")") {
		if !colorEnabled() {
			return s // NO_COLOR/pipe: plain text, NEVER escapes (req 7)
		}
		return colorState(s[:i]) + ansiGray + s[i:] + ansiReset
	}
	return colorState(s)
}

// stripANSI removes the ANSI escape sequences (CSI/ESC-x) from s.
func stripANSI(s string) string {
	var b strings.Builder
	inEsc := false
	for _, r := range s {
		switch {
		case r == '\x1b':
			inEsc = true
		case inEsc:
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false // final byte of the sequence
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// visibleLen measures s in VISIBLE runes: ANSI do NOT count (the pattern the
// table already used with its colorless text; Task 8, req 2: the truncation
// ignores color codes when measuring).
func visibleLen(s string) int { return runeLen(stripANSI(s)) }

// truncateVisible truncates s to n VISIBLE runes (ANSI do not count) and, if
// the cut falls inside a color, closes with reset so the color does not bleed
// into whatever follows on the line.
func truncateVisible(s string, n int) string {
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

func runeLen(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}

// flexCol is ONE FLEXIBLE column of the terminal-width truncation
// (Task 8, req 2): it yields down to `min` and in REGISTRATION ORDER (those
// registered earlier yield first). STATE/REASON/CONF never go in this
// list (owner's prescription: the state contract is not truncated).
type flexCol struct {
	col int // column index (0-based)
	min int // minimum width it keeps
}

// table draws a simple table with header and separator; the cells go
// columns → rows → cells (already with widths computed over the colorless
// text, so ANSI do not break alignment).
type table struct {
	headers []string
	rows    [][]string
	colors  []func(string) string // per column: color transformer (or nil)
	// maxWidth (0 = no cap — pipe/no known terminal): maximum width of
	// each rendered row (Task 8, req 2). Yielding ladder, in
	// order: (1) the FLEXIBLE columns yield down to their minimum; (2) if it
	// still does not fit, whole columns are DROPPED in the `drops` order
	// (never STATE/REASON/CONF — owner's prescription); (3) last
	// line of defense: line truncation to the width (terminals below
	// ~65 columns, where even the protected core does not fit).
	maxWidth int
	flex     []flexCol
	drops    []int
	lineTrim int
	// rowPaint (optional): PER-ROW transformer (row index, cell) — the
	// changed-row highlight of --live (req 5 of point 4). It is
	// applied only to cells without per-column color (the STATE column keeps
	// its state color).
	rowPaint func(row int, cell string) string
}

func newTable(headers ...string) *table { return &table{headers: headers} }

func (t *table) row(cells ...string) { t.rows = append(t.rows, cells) }

// setMaxWidth sets the maximum row width, the flexible columns in YIELDING
// ORDER and the droppable columns in DROP ORDER (Task 8,
// req 2).
func (t *table) setMaxWidth(width int, flex []flexCol, drops []int) {
	t.maxWidth = width
	t.flex = flex
	t.drops = drops
}

// setColorFn registers the color by column index (0-based).
func (t *table) setColorFn(col int, fn func(string) string) {
	for len(t.colors) <= col {
		t.colors = append(t.colors, nil)
	}
	t.colors[col] = fn
}

// setRowPaint registers the per-row transformer (--live highlight).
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
		widths = t.frame(widths)
	}
	// cols AFTER framing: column dropping (last resort,
	// Task 8) reduces headers, rows and widths at once.
	cols := len(t.headers)
	// Header + separator (the framing's lineTrim reaches them too:
	// EVERY frame row measures ≤ maxWidth — Task 8, req 2).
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

// frame truncates the column widths so every row fits in
// t.maxWidth (Task 8, req 2). Yielding ladder:
//
//  1. the FLEXIBLE ones yield IN REGISTRATION ORDER down to their minimum (with "…" in
//     the truncated cell) — LOCATION/MODEL/TOKENS/LAST SAMPLE and SESSION
//     last (the row identity is the last to yield);
//  2. if it STILL does not fit, whole columns are DROPPED in the `drops` order
//     (right to left; STATE/REASON/CONF never in the list);
//  3. if even the protected core does not fit (terminal < ~65 columns), the line is
//     truncated (lineTrim) — last line of defense, the row ALWAYS measures
//     ≤ maxWidth and never wraps.
func (t *table) frame(widths []int) []int {
	needed := 0
	for _, wd := range widths {
		needed += wd
	}
	if len(widths) > 1 {
		needed += 2 * (len(widths) - 1) // 2-space separators
	}
	excess := needed - t.maxWidth
	if excess <= 0 {
		return widths
	}
	for _, f := range t.flex {
		if excess <= 0 {
			break
		}
		if f.col >= len(widths) {
			continue
		}
		reduce := widths[f.col] - f.min
		if reduce > excess {
			reduce = excess
		}
		if reduce <= 0 {
			continue
		}
		widths[f.col] -= reduce
		excess -= reduce
		for i, row := range t.rows {
			if f.col < len(row) {
				t.rows[i][f.col] = truncate(row[f.col], widths[f.col])
			}
		}
		if runeLen(t.headers[f.col]) > widths[f.col] {
			t.headers[f.col] = truncate(t.headers[f.col], widths[f.col])
		}
	}
	// (2) whole columns dropped: remove them from header, rows and widths
	// (the `d` index is the ORIGINAL — it is re-resolved in the live table).
	for _, d := range t.drops {
		if excess <= 0 {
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
			excess -= 2 // its separator goes too
		}
		excess -= widths[pos]
		for i, row := range t.rows {
			if pos < len(row) {
				t.rows[i] = append(row[:pos:pos], row[pos+1:]...)
			}
		}
		t.headers = append(t.headers[:pos:pos], t.headers[pos+1:]...)
		if pos < len(t.colors) {
			// the color transformer is PER COLUMN: it goes down with it (otherwise
			// it would paint the column that takes its place — the REASON
			// uppercase that the 60-column golden showed).
			t.colors = append(t.colors[:pos:pos], t.colors[pos+1:]...)
		}
		widths = append(widths[:pos:pos], widths[pos+1:]...)
	}
	if excess > 0 {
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
		// EMPTY cells stay EMPTY: a transformer over "" would emit invisible
		// ANSI (e.g. the state column's gray) that blocks the trailing trim
		// and breaks the stripANSI(colored) == plain invariant (the harness
		// parent row has empty STATE/REASON/… cells).
		visible := cell
		if cell != "" {
			if colors != nil && i < len(colors) && colors[i] != nil {
				visible = colors[i](cell)
			} else if rowPaint != nil {
				visible = rowPaint(row, cell)
			}
		}
		b.WriteString(visible)
		pad := widths[i] - runeLen(cell)
		if pad > 0 {
			b.WriteString(strings.Repeat(" ", pad))
		}
		b.WriteString("  ")
	}
	line := strings.TrimRight(b.String(), " ")
	// Last resort of framing (Task 8, req 2): with a terminal narrower
	// than the minimum of all columns, the whole line is
	// truncated — measuring WITHOUT the ANSI (visibleLen) so alignment is not broken.
	if lineTrim > 0 && visibleLen(line) > lineTrim {
		line = truncateVisible(line, lineTrim)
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

// humanMoney: cost with 4 decimals (AI costs live in cents);
// a real $0 is valid data (D4).
func humanMoney(v float64) string { return fmt.Sprintf("$%.4f", v) }

// humanDur: readable duration (e.g. "24h0m0s" → "24h").
func humanDur(d time.Duration) string {
	if d%(24*time.Hour) == 0 && d >= 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return d.String()
}

// humanAgo: "2m ago" / "3h ago" / "5d ago" from an epoch ms.
func humanAgo(tsMS, nowMS int64) string {
	if tsMS <= 0 {
		return "never"
	}
	d := time.Duration(nowMS-tsMS) * time.Millisecond
	if d < 0 {
		return "now"
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%.1fh ago", d.Hours())
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// humanShortAge is the age WITHOUT the " ago" suffix for the LAST SAMPLE
// cell (Task 8, req 2 — the column is already called "LAST SAMPLE": the
// suffix repeated the title and fattened the table's fixed width; without it,
// at 120 columns the full table fits without truncating SESSION nor LOCATION).
// The status header ("last sample 1m ago") and the --live footer
// ("data from 2s ago") keep the long form with humanAgo.
func humanShortAge(tsMS, nowMS int64) string {
	if tsMS <= 0 {
		return "never"
	}
	return strings.TrimSuffix(humanAgo(tsMS, nowMS), " ago")
}

// truncate: shortens a long string with an ellipsis at the end (session ids).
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
