package cli

// `scout status --live` (v1.6, point 4 of the assignment): the LIVE VIEW.
//
// Owner's prescription, applied as-is:
//
//   - Name `--live` (NEVER `--watch`, which designates the daemon). LOCAL
//     refresh: no network, no loopback — each cycle builds the SAME view as
//     the hot path (computeStatusHot, status.go) reading the buffer in
//     ModeReadOnly.
//   - `--interval`: default 2 s, minimum 500 ms. DOCUMENTED decision: smaller
//     values are RESCALED to 500 ms with a warning on stderr
//     (resolveInterval) — the cap is what protects the buffer; an error
//     would break the invocation with no protection benefit.
//   - With a terminal: alternate screen + cursor-home/clear-below refresh
//     (NEVER \x1b[2J); on exit via Ctrl+C the terminal is RESTORED on all
//     3 platforms (liveScreen; Windows via the VT mechanism of point 2).
//   - No terminal (pipe) or --json: ONE line per CHANGE (delta), not per
//     tick; with --json, one JSON object per line (JSONL).
//   - Changed rows are highlighted (with color if colorEnabled()) and
//     below goes the event log: '4s ago: ses_db… now WARNING'
//     (max 8 lines, most recent first), fed by the DELTAS between
//     the previous and the new view — ALL in-memory (req 8: --live never
//     writes to the buffer or the datadir).
//   - Header with the daemon health (DaemonHealth.HeaderText of point
//     1, probed FRESH on each cycle): if the daemon falls between refreshes,
//     the next cycle shows it; if the read fails, the frame REDRAWS
//     the latest data (lv.prev) with the warning on top — the old data
//     stays visible with its age (decision documented in DESIGN.md).
//   - Req 7: each cycle the readonly connection is OPENED, READ and CLOSED
//     (inside computeStatusHot) — nothing held between cycles; the
//     daemon's WAL checkpoints (60 s) are not blocked (D5).
//
// Out of scope (post-milestone): keyboard interaction; --live is
// read-only + Ctrl+C. It is a pure READER: with no buffer it returns a clear
// error asking for `scout watch` (it never triggers the cold sweep — the
// assignment's rest test).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
)

// Defaults and caps for --live (prescription of point 4).
const (
	liveIntervalDefault = 2 * time.Second
	liveIntervalMin     = 500 * time.Millisecond
	liveMaxEvents       = 8 // lines of the on-screen event log
)

// Frame defaults when the terminal cannot be measured (Assignment 8,
// req 7: "clipping with a pipe uses a reasonable default width"): 120
// columns is the assignment's default; 24 rows, the historical minimum of a
// terminal. In production the real measurement (terminalSize) is the
// normal path — the defaults are for tests and exotic consoles.
const (
	liveWidthDefault  = 120
	liveHeightDefault = 24
)

// errInterrupted marks exit via Ctrl+C/SIGTERM: CLEAN exit (exit 0)
// with the terminal restored (the restore runs in runStatusLive's defer).
var errInterrupted = errors.New("live: interrupted")

// resolveInterval applies the prescription of point 4: default 2 s,
// minimum 500 ms. Documented decision: smaller values are rescaled with a
// warning (not an error) — a script asking for 100 ms still gets the view,
// without a refresh that hammers the buffer.
func resolveInterval(raw string, stderr io.Writer) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return liveIntervalDefault, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("--interval %q is not a duration (e.g. 2s, 1500ms): %w", raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("--interval %q must be positive (e.g. 2s)", raw)
	}
	if d < liveIntervalMin {
		fmt.Fprintf(stderr, "warning: --interval %s is below the minimum %s — rescaled to %s\n", humanDur(d), humanDur(liveIntervalMin), humanDur(liveIntervalMin))
		d = liveIntervalMin
	}
	return d, nil
}

// ---------------------------------------------------------------- deltas

// liveEvent is ONE transition detected between two cycles (req 8): the
// on-screen event log's entry and the delta mode's line. It lives ONLY in
// memory — --live never writes to the buffer nor the datadir.
type liveEvent struct {
	AtMS        int64  `json:"ts_ms"`
	Type        string `json:"tipo"` // "estado" (contract §1.5) | "daemon"
	AgentID     string `json:"agent_id,omitempty"`
	Harness     string `json:"harness,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	From        string `json:"from,omitempty"`
	To          string `json:"to"`
	Reason      string `json:"reason,omitempty"`
	// ContractVersion (step 2, RF-0.11/RNF-08): the --json output
	// contract's version. Every --live --json event carries it so each
	// stream line is self-describing. At the END so the order of the
	// existing keys is not altered.
	ContractVersion string `json:"contract_version"`
}

// text redacts the event ('4s ago: ses_db… now WARNING', req 5) — the
// SAME text serves the on-screen log and the delta mode's lines.
func (e liveEvent) text(nowMS int64) string {
	when := humanAgo(e.AtMS, nowMS)
	if e.Type == "daemon" {
		return fmt.Sprintf("%s: the daemon is now %s", when, e.To)
	}
	name := e.DisplayName
	if name == "" {
		name = truncate(nativeID(e.AgentID), 28)
	}
	return fmt.Sprintf("%s: %s is now %s", when, name, colorState(e.To))
}

// diffStates compares the previous view with the new one (req 8): ONE event
// per state/reason transition (§1.5) of an agent present in BOTH views.
// Agents entering or leaving the active window are NOT transitions
// (--window is a presentation filter, not an agent state); tokens/cost
// refresh in the table without being events (the delta is of STATE —
// 'one line per change', req 4/5).
func diffStates(prev, cur *StatusView) []liveEvent {
	if prev == nil || cur == nil {
		return nil
	}
	flatStates := func(v *StatusView) map[string]*AgentStatus {
		m := map[string]*AgentStatus{}
		var walk func(as []*AgentStatus)
		walk = func(as []*AgentStatus) {
			for _, a := range as {
				m[a.AgentID] = a
				walk(a.Children)
			}
		}
		walk(v.Agents)
		return m
	}
	previous, current := flatStates(prev), flatStates(cur)
	var out []liveEvent
	for id, a := range current {
		b, ok := previous[id]
		if !ok {
			continue
		}
		if b.State != a.State || b.Reason != a.Reason {
			out = append(out, liveEvent{
				ContractVersion: ContractVersion,
				AtMS:            cur.GeneratedAtMS,
				Type:            "estado",
				AgentID:         a.AgentID,
				Harness:         a.Harness,
				DisplayName:     a.DisplayName,
				From:            b.State,
				To:              a.State,
				Reason:          a.Reason,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AgentID < out[j].AgentID })
	return out
}

// diffHealth detects the daemon's health change between cycles (req 6): the
// daemon falling between refreshes shows up as an event on the next cycle
// ('the daemon is now not running (…').
func diffHealth(prev string, health DaemonHealth) (liveEvent, bool) {
	cur := health.lockSummary()
	if prev != "" && prev != cur {
		return liveEvent{ContractVersion: ContractVersion, AtMS: health.NowMS, Type: "daemon", From: prev, To: cur}, true
	}
	return liveEvent{}, false
}

// ---------------------------------------------------------------- state

// liveView is the --live state between cycles (all in-memory; req 8).
type liveView struct {
	ps       paths.PathSet
	cfg      config.Config
	opts     StatusOptions
	window   time.Duration
	interval time.Duration
	out      io.Writer   // delta mode (pipe/JSONL)
	errw     io.Writer   // warnings (stderr)
	screen   *liveScreen // nil = delta mode (pipe, --json, console without VT)
	// size (Assignment 8, req 2): the terminal size reader for the
	// frame — nil = 120×24 defaults (tests); in production terminalSizeFor
	// builds it and measures on EVERY call (the terminal may change).
	size           func() (int, int)
	now            func() time.Time
	prev           *StatusView
	previousHealth string
	lastHealth     DaemonHealth // the last cycle's probe (fresh, req 6)
	// supervision (Task 6, req 4/5): probed ONCE on entry (the
	// state does not change live) and reused on every cycle — a schtasks/
	// systemctl subprocess per cycle would break the CPU budget (§9.4).
	supervision *SupervisionInfo
	latest      time.Time // instant of the last good view (data age)
	lastError   string    // current warning (failed read; on screen)
	lastWarning string    // last warning EMITTED to stderr (anti-spam, delta mode)
	events      []liveEvent
	// defLines (v1.18/paso 4b): the precomputed AGENTS/SKILLS section lines for
	// the frame — derived from the PERSISTED occurrences (the daemon scans on the
	// reconcile, NO per-cycle FS scan) + the view's sessions. nil = no sections.
	// The frame budgets them (they yield WHOLE before the summary, after the
	// events — bonus content, the state table is the contract).
	defLines []string
}

// terminalDimensions returns the (width, height) the frame is budgeted
// against: measured NOW (the terminal may be resized between cycles, req 2);
// no reader or no measurable console → the assignment's defaults.
func (lv *liveView) terminalDimensions() (int, int) {
	if lv.size != nil {
		return lv.size()
	}
	return liveWidthDefault, liveHeightDefault
}

// terminalDimensionsFor builds the size reader for the --live frame: it
// measures the console's REAL size on EVERY call
// (GetConsoleScreenBufferInfo on Windows — x/sys/windows, already
// transitive; TIOCGWINSZ with syscall on POSIX, no cgo). No measurable
// console: 120×24 defaults (req 7).
func terminalDimensionsFor(f *os.File) func() (int, int) {
	return func() (int, int) {
		if w, h, ok := terminalSize(f); ok {
			return w, h
		}
		return liveWidthDefault, liveHeightDefault
	}
}

// cycle runs ONE --live cycle: probes the daemon's health (fresh,
// req 6), builds the view with the SAME logic as the hot path
// (computeStatusHot: opens/reads/closes the readonly connection, req 7) and
// produces the corresponding mode's output. A read error does NOT kill the
// view: it warns and REDRAWS the latest data with its age (renderFrame with
// lv.prev and the warning on top — decision documented in DESIGN.md).
func (lv *liveView) cycle(ctx context.Context) error {
	now := lv.now()
	health, perr := probeDaemonHealth(lv.ps, lv.cfg, now, 0, lv.supervision)
	daemonSt := daemonStatusFrom(health, perr)
	// This cycle's FRESH health feeds the frame's header EVEN IF the read
	// fails (req 6): without this prior assignment, the first failed cycle
	// would print the zero probe — "not running (no lock file)" —
	// even though the SAME cycle's probe concluded "alive".
	lv.lastHealth = health
	view, err := computeStatusHot(ctx, lv.ps, lv.cfg, lv.opts, health, daemonSt, lv.window, now)
	if err != nil {
		if lv.prev != nil {
			// The header keeps the LAST GOOD sample's time (the fresh
			// probe arrives without samples: the lock probe does not look
			// at them).
			health.LastSampleMS = lv.prev.LastSampleMS
			lv.lastHealth = health
		}
		// The warning carries the age at the BEGINNING: the frame clips
		// every line to the terminal width (Assignment 8, req 2) and on a
		// narrow console what can be lost is the error's detail, not the
		// essential (what data is on screen and its age).
		warning := fmt.Sprintf("buffer read failed — %s: %v", lv.dataAge(now.UnixMilli()), err)
		lv.lastError = warning
		if lv.screen != nil {
			lv.renderFrame(now, lv.prev, nil) // redraws the latest data with the warning on top
		} else if warning != lv.lastWarning {
			// Anti-spam on pipe: the warning is only emitted when it changes.
			lv.lastWarning = warning
			fmt.Fprintln(lv.errw, "live: "+warning)
		}
		return nil
	}
	lv.lastError = ""
	lv.lastWarning = ""

	evts := diffStates(lv.prev, view)
	health.LastSampleMS = view.LastSampleMS
	if e, ok := diffHealth(lv.previousHealth, health); ok {
		evts = append(evts, e)
	}
	lv.lastHealth = health
	lv.prev = view
	lv.previousHealth = health.lockSummary()
	lv.latest = now

	// Event log (req 5): most recent on TOP, cap liveMaxEvents.
	if len(evts) > 0 {
		lv.events = append(evts, lv.events...)
		if len(lv.events) > liveMaxEvents {
			lv.events = lv.events[:liveMaxEvents]
		}
	}

	if lv.screen != nil {
		// v1.18/paso 4b: the definition sections from the PERSISTED occurrences
		// (no FS scan per cycle — §9.4). Best-effort: any failure → nil (the
		// frame renders without sections; the state table is the contract).
		lv.defLines = definitionSectionLinesForLive(ctx, lv.ps, view)
		lv.renderFrame(now, view, evts)
	} else {
		for _, e := range evts {
			lv.writeDelta(e)
		}
	}
	return nil
}

// dataAge is the age of the data ON SCREEN (req 6): "2s ago" or
// "no data on screen yet" when no cycle ever got to read.
func (lv *liveView) dataAge(nowMS int64) string {
	if lv.latest.IsZero() {
		return "no data on screen yet"
	}
	return humanAgo(lv.latest.UnixMilli(), nowMS)
}

// writeDelta emits ONE line per CHANGE (req 4): on pipe, the event's
// human line; with --json, one JSON object per line (compact JSONL).
func (lv *liveView) writeDelta(e liveEvent) {
	if lv.opts.JSON {
		_ = json.NewEncoder(lv.out).Encode(e)
		return
	}
	fmt.Fprintln(lv.out, e.text(lv.now().UnixMilli()))
}

// renderFrame writes the --live's full frame (req 3/5/6 + Assignment 8):
// header with the daemon health (HeaderText of point 1), summary block
// (statusSummaryText), table with the changed rows highlighted
// (buildStatusTable), event log and footer with the data age.
// On read failure (view == lv.prev, lastError current) the warning — with
// the age — goes ON TOP of the table: the last successful refresh's data
// stays visible (decision documented in DESIGN.md).
//
// CORRECT repaint (Assignment 8, req 1 — the residue Assignment 7 diagnosed
// came from three defects, all fixed here):
//
//   - every frame line is written followed by \x1b[K (erase to the end of
//     the line): a new line shorter than the one occupying that position
//     does NOT leave the previous one's tail;
//   - the frame is budgeted against the measured viewport (terminalSize: it
//     is read on EVERY cycle — the user may resize; with no measurable
//     console, 120×24): it NEVER exceeds the height, so the refresh does not
//     SCROLL and the next cycle's cursor-home + clear-below always reaches
//     what was painted before. With more agent rows than fit, the table is
//     cut with an honest counter ("… +N more rows") — pagination does not
//     exist in a keyboard-less --live and scrolling is forbidden because of
//     the residue it produces;
//   - the frame's line ending is explicit CRLF (frameNL): a bare \n does
//     not guarantee returning to column 0 (xterm/Windows Terminal interpret
//     it as pure LF under VT) — the frame would come out diagonal and the
//     footer would be glued to other lines.
//
// The refresh is cursor-home + clear-below INSIDE the alternate screen —
// NEVER \x1b[2J (clearing the whole screen is forbidden, req 3).
func (lv *liveView) renderFrame(now time.Time, view *StatusView, changes []liveEvent) {
	if lv.screen == nil {
		return
	}
	nowMS := now.UnixMilli()
	health := lv.lastHealth
	health.NowMS = nowMS
	width, height := lv.terminalDimensions()
	usable := height - 1 // the frame's last \r\n must not scroll

	// --- fixed lines: header, warning (if the read failed) and summary
	var lines []string
	lines = append(lines, line(fmt.Sprintf(
		"scout status --live — every %s — window %s — %s",
		humanDur(lv.interval), humanDur(lv.window), health.HeaderText()), width))
	if lv.lastError != "" {
		// Read failure on THIS cycle: the table's data is the LAST
		// successful refresh's (view == lv.prev) — the warning (with the
		// age) goes ON TOP of the table (req 6: honesty about old data;
		// the doc promises the latest data is kept).
		lines = append(lines, line("warning: "+lv.lastError, width))
	}
	var summary []string
	if view != nil {
		var rb strings.Builder
		statusSummaryText(&rb, view)
		summary = strings.Split(strings.TrimRight(rb.String(), "\n"), "\n")
	}

	// --- budget (Assignment 8, req 1): the frame NEVER exceeds the viewport.
	// Structure: header [+ warning] + summary + [sep] + table(2+rows) +
	// [+ sep + "events:" + n] + sep + footer. The footer ALWAYS goes on its
	// own line with a blank one before (req 3); if everything does not fit,
	// the events yield first, then the summary lines (header and footer stay).
	//
	// The warning (failed read) is already in `lines` (above the table) and
	// COUNTS toward the budget: without it the frame overflows `usable` by
	// exactly 1 line and the final guard clips the FOOTER — the data age
	// disappeared exactly on the failure cycle (Assignment 8 revision;
	// repro: TestDiagnosticoResiduoAvisoEntraEnPresupuesto).
	warningCount := 0
	if lv.lastError != "" {
		warningCount = 1
	}
	eventCount := 0
	if len(lv.events) > 0 {
		eventCount = len(lv.events) + 2 // + sep + "events:"
	}
	firstSeparator := 0
	if view != nil {
		firstSeparator = 1 // blank separator between summary and table
	}
	// v1.18/paso 4b: the AGENTS/SKILLS definition sections (precomputed lines).
	// BONUS content — they yield WHOLE after the events and BEFORE the summary
	// (header and footer ALWAYS stay; the state table is the contract). With
	// sectionCount=0 every condition is EXACTLY the pre-v1.18 one (the goldens
	// and the residue tests are untouched).
	defLines := lv.defLines
	sectionCount := len(defLines)
	fits := func() bool {
		return 1+warningCount+len(summary)+firstSeparator+eventCount+sectionCount+2 <= usable
	}
	for eventCount > 0 && !fits() {
		eventCount = 0 // events yield WHOLE before the table
	}
	for sectionCount > 0 && !fits() {
		sectionCount = 0 // the definition sections yield WHOLE before the summary
		defLines = nil
	}
	for len(summary) > 0 && !fits() {
		summary = summary[:len(summary)-1]
	}
	for i, l := range summary {
		summary[i] = line(l, width)
	}
	lines = append(lines, summary...)

	// --- table with a row cap
	if view != nil {
		lines = append(lines, "")                                                                           // separator between summary and table
		displayedRows := usable - (1 + warningCount + len(summary) + 1 + eventCount + 2 + sectionCount) - 2 // -2: table header+separator; +sectionCount: the definition sections
		totalRows := 0
		for _, a := range view.Agents {
			totalRows += 1 + len(a.Children)
		}
		changedID := map[string]bool{}
		for _, e := range changes {
			if e.Type == "estado" {
				changedID[e.AgentID] = true
			}
		}
		switch {
		case displayedRows < 1:
			// Console that cannot fit EVEN ONE table row: honest counter.
			lines = append(lines, line(fmt.Sprintf(
				"(the terminal is %d rows: %d agent rows do not fit — widen the window or filter with --harness/--estado/--agent)", height, totalRows), width))
		default:
			var tb strings.Builder
			buildStatusTable(view, health, changedID, width).render(&tb)
			tableLines := strings.Split(strings.TrimRight(tb.String(), "\n"), "\n")
			if len(tableLines) > 2+displayedRows {
				// More agent rows than fit: first N-1 and a counter
				// (the --live does not scroll: no pagination possible and
				// scrolling leaves residue — Assignment 8, req 1).
				moreCount := len(tableLines) - 2 - (displayedRows - 1)
				tableLines = append(tableLines[:2+displayedRows-1], line(fmt.Sprintf(
					"… +%d more rows — widen the terminal or filter with --harness/--estado/--agent", moreCount), width))
			}
			lines = append(lines, tableLines...)
		}
	}

	// --- v1.18/paso 4b: the AGENTS/SKILLS definition sections (after the table,
	// before the events). Each line clipped to the width (req 2: no wrap → no
	// scroll → no residue). sectionCount=0 (the goldens/tests) renders nothing.
	if sectionCount > 0 {
		for _, l := range defLines {
			lines = append(lines, line(l, width))
		}
	}

	// --- event log (req 5): most recent on TOP, budget cap
	// (short terminals sacrifice it before the table)
	if eventCount > 0 {
		lines = append(lines, "")
		lines = append(lines, line("events:", width))
		for _, e := range lv.events[:eventCount-2] {
			lines = append(lines, line("  "+e.text(nowMS), width))
		}
	}

	// --- footer, ALWAYS on its own line (req 3), preceded by a blank one.
	// The footer goes through the clipping like EVERY frame line (req 2): with
	// a full table and a footer wider than the terminal the wrap added a
	// physical row → the final \r\n pushes a SCROLL — residue out of the
	// clear-below's reach (Assignment 8 revision; repro:
	// TestDiagnosticoResiduoPieMasAnchoQueTerminal).
	lines = append(lines, "")
	if lv.latest.IsZero() {
		lines = append(lines, line("(no data yet · Ctrl+C to exit)", width))
	} else {
		lines = append(lines, line(fmt.Sprintf("(data from %s · Ctrl+C to exit)", humanAgo(lv.latest.UnixMilli(), nowMS)), width))
	}
	// Final guard (defensive: the budget already guarantees it).
	if len(lines) > usable {
		lines = lines[:usable]
	}

	// --- emission: \x1b[H + every line followed by \x1b[K + CRLF, and at the
	// end \x1b[0J for whatever is BELOW (req 1; never \x1b[2J, req 3).
	var b strings.Builder
	b.WriteString(seqCursorHome)
	for _, l := range lines {
		b.WriteString(l)
		b.WriteString(seqClearLine)
		b.WriteString(frameNL)
	}
	b.WriteString(seqClearBelow) // ONLY from the cursor down (req 3)
	lv.screen.write(b.String())
}

// line clips s to the terminal width (Assignment 8, req 2: EVERY frame line
// fits — a wider line would wrap and with it scroll). ANSI codes do not
// count when measuring (visibleLen).
func line(s string, width int) string {
	if width > 0 && visibleLen(s) > width {
		return truncateVisible(s, width)
	}
	return s
}

// ---------------------------------------------------------------- loop

// runStatusLive is the --live entry point: resolves the output mode
// (alternate screen vs delta), sets up the Ctrl+C/SIGTERM capture and runs
// the loop. Returns (exit, last view, error): exit 0 on signal exit
// (terminal already restored); error only at startup (no buffer).
func runStatusLive(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, interval time.Duration, out *os.File, stderr io.Writer) (int, *StatusView, error) {
	if !fileExists(ps.Buffer) {
		return 1, nil, fmt.Errorf("--live is a pure buffer reader and %s does not exist: run `scout watch` first (the live view does not run the one-shot's cold sweep)", ps.Buffer)
	}
	lv := &liveView{
		ps:       ps,
		cfg:      cfg,
		opts:     opts,
		window:   statusWindow(opts, cfg),
		interval: interval,
		out:      out,
		errw:     stderr,
		now:      opts.now,
		size:     terminalDimensionsFor(out), // size measured on EVERY cycle (Assignment 8, req 2)
	}
	// Task 6 (req 4/5): supervision is probed ONCE (the frame's header
	// reports it on every cycle with the already-computed data).
	lv.supervision = probeSupervision()
	// Output mode (req 3/4): alternate screen ONLY with a terminal and no
	// --json (a JSONL of deltas makes no sense on a screen that is
	// rewritten); pipe, --json or legacy console → one line per change.
	if !opts.JSON {
		lv.screen = newLiveScreen(out)
		if lv.screen == nil && isTTY(out) {
			fmt.Fprintln(stderr, "warning: the console does not support VT sequences (or color is degraded) — delta mode: one line per change")
		}
	}

	// Ctrl+C / SIGTERM (req 3): the signal ends the loop's WAIT and the
	// clean exit — the terminal's restore runs in runStatusLive's defer on
	// ALL paths (signal, context, fatal error).
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigc)
	wait := func(d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sigc:
			return errInterrupted
		case <-t.C:
			return nil
		}
	}
	exit, view, err := runLive(ctx, lv, wait, 0)
	if err != nil {
		return 1, view, err
	}
	return exit, view, nil
}

// runLive is the --live loop (separable for tests: `wait` injectable
// and a cycle cap — 0 = until signal/context, production). The loop is
// SEQUENTIAL (dragging req): a new cycle NEVER starts before the previous
// one ends — if a cycle takes longer than --interval, it CHAINS (the
// next runs as soon as the previous ends) and readers never pile up in
// parallel.
func runLive(ctx context.Context, lv *liveView, wait func(time.Duration) error, maxCycles int) (int, *StatusView, error) {
	// Terminal entry and restore (req 3) here, in the loop: the
	// defer runs on ALL exits — Ctrl+C/SIGTERM, context or error —
	// and on a nil *liveScreen it is a no-op (delta mode).
	lv.screen.enter()
	defer lv.screen.restore()
	for cycle := 1; ; cycle++ {
		if err := lv.cycle(ctx); err != nil {
			return 1, lv.prev, err
		}
		if maxCycles > 0 && cycle >= maxCycles {
			return 0, lv.prev, nil
		}
		if err := wait(lv.interval); err != nil {
			// Ctrl+C / SIGTERM / context: clean exit (exit 0).
			return 0, lv.prev, nil
		}
	}
}
