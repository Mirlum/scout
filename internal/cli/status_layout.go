package cli

// Status table LAYOUT — the presentation layer of `scout status` (owner
// decision: the layout lives in ONE independent file so changing how the
// table looks — tree connectors, columns, styles, width rules — touches
// ONLY this file; data extraction stays in status.go and --json never
// changes).
//
// The tree (first column, 3 levels):
//
//	opencode            ← harness: the PARENT row (bold, other cells empty)
//	└ sesion-a          ← session (the root row of the view)
//	     └─ agente-hija ← agent nested under the session (X2/D6)
//
// The HARNESS COLUMN is GONE: grouping by harness replaces it (roots are
// grouped alphabetically by harness; within a group the view's order is
// kept). The row count of SESSIONS is unchanged — the summary ("N agents
// (root)") still counts root sessions, harness rows are presentation only.

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/harness/model"
)

// humanReasons translates the CONTRACT reasons into HUMAN text for the table
// (v1.17, owner decision: the user who installs scout and looks at the screen
// must read a CLEAR, REAL state — "recent activity", not "actividad_reciente";
// the CFO must never see "schema_unverified"). The contract and --json keep
// the EXACT reason (machine-readable); only the table speaks human. Reasons
// not in the map pass through as-is (free-form reasons exist by contract).
var humanReasons = map[string]string{
	"turno_en_curso":     "turn in progress",
	"running_sin_avance": "running, no progress",
	"agent_turn_failed":  "agent turn failed",
	"actividad_reciente": "recent activity",
	"turno_succeeded":    "turn succeeded",
	"historica":          "idle (historical)",
	"sin procesos vivos": "no live process",
	// Typed UNKNOWN reasons (§1.5). schema_unverified no longer gates states
	// (v1.17) but PERSISTED samples from older scouts still carry it — the
	// table translates it until the daemon re-samples.
	"schema_unverified":  "format not verified",
	"schema_drift":       "format changed",
	"source_unreadable":  "source unreadable",
	"daemon_not_running": "scout daemon stopped",
	"stale":              "no recent data",
}

// humanReason maps a (possibly COMPOUND "primary + secondary", ConSecundaria)
// contract reason to its human presentation text.
func humanReason(r string) string {
	if r == "" {
		return ""
	}
	parts := strings.Split(r, " + ")
	for i, p := range parts {
		if h, ok := humanReasons[strings.TrimSpace(p)]; ok {
			parts[i] = h
		}
	}
	return strings.Join(parts, " + ")
}

// rowLabel composes the name of a row (v1.17/v1.19, owner decision): the
// HUMAN label "<session> · <agent> - <short-id>" — the session comes FIRST
// (the session is what launches the agent, not the other way around; its
// token is the real title when the source exposes one, else the project
// folder) and the short id is ALWAYS LAST, separated by " - " so it stays
// recognizable. The agent token is the agent name (v1.17) or — for a verified
// Antigravity subagent — its LOCAL-ONLY display name (v1.19). Fallbacks
// (degradation, never invention): persisted display name, then the truncated
// native id (nativeBudget).
func rowLabel(a *AgentStatus, nativeBudget int) string {
	// v1.19: the session token is the real title (LOCAL-ONLY
	// agent_locations.title) when present, else the project folder; the agent
	// token is the agent name (v1.17) or the verified subagent display name
	// (v1.19, LOCAL-ONLY agent_locations.subagent).
	agent := a.Agent
	if agent == "" {
		agent = a.Subagent
	}
	if label := agentloc.RowLabel(a.Title, a.WorkDir, a.AgentID, agent); label != "" {
		return label
	}
	if a.DisplayName != "" {
		return a.DisplayName
	}
	return truncate(nativeID(a.AgentID), nativeBudget)
}

// Tree prefixes of the first column (LAYOUT: to change the aspect of the
// tree, change ONLY these constants).
const (
	harnessRowPrefix = ""         // harness: the parent row, no connector
	sessionRowPrefix = "└ "       // session under its harness
	agentRowPrefix   = "     └─ " // agent under its session (indented tree)
)

// harnessGroup is one harness's block of the tree: the parent row plus the
// root sessions that belong to it.
type harnessGroup struct {
	name  string
	roots []*AgentStatus
}

// groupByHarness groups the root sessions by harness (ALPHABETICAL between
// groups; within a group the view's order is kept — the store's order, not
// re-sorted). An empty harness (defensive: the collectors always set it)
// groups under "(unknown)", the same degrade as LOCATION.
func groupByHarness(roots []*AgentStatus) []*harnessGroup {
	var out []*harnessGroup
	byName := map[string]*harnessGroup{}
	for _, a := range roots {
		name := a.Harness
		if name == "" {
			name = "(unknown)"
		}
		g, ok := byName[name]
		if !ok {
			g = &harnessGroup{name: name}
			byName[name] = g
			out = append(out, g)
		}
		g.roots = append(g.roots, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// buildStatusTable builds the rows table (shared by one-shot `status` and
// the --live frame, point 4). `changes` != nil highlights (point 4 req 5)
// the rows whose agent_id changed since the previous refresh — ONLY with
// color (colorEnabled, unique mechanism of point 2); the STATE column keeps
// its state color inside the highlighted row. The harness parent rows carry
// NO agent_id: they are never highlighted (their id slot is "").
//
// `width` (Task 8, req 2): > 0 truncates every row to that width with the
// clear yielding rule — LOCATION and SESSION (and MODEL/TOKENS if needed)
// are the FLEXIBLE ones; STATE/REASON/CONF are NEVER truncated (the state
// contract §1.5 always comes out complete). 0 = no cap (pipe: no known
// console, the row goes in full).
func buildStatusTable(view *StatusView, health DaemonHealth, changes map[string]bool, width int) *table {
	nowMS := view.GeneratedAtMS
	// REASON/CONF (req 2): the state's reason and the confidence travel TOGETHER with
	// the state in the table. Compact column: the reason is truncated with "…" and the
	// COMPLETE version is in --json (reason/confidence, full fields).
	//
	// SESSION (v1.6, point 3; renamed in Task 8, req 4) carries the readable
	// name (project folder + short session id; falls back to the truncated
	// native id if there is no agent_locations yet). HARNESS is NOT a column
	// anymore: it is the tree's parent row (grouping below). --json does not
	// change (it uses display_name).
	home, _ := os.UserHomeDir()
	t := newTable("SESSION", "STATE", "REASON", "CONF", "MODEL", "TOKENS", "COST", "LOCATION", "LAST SAMPLE")
	t.setColorFn(1, colorStateCell)
	if width > 0 {
		// Yielding rule (Task 8, req 2). (1) FLEXIBLES, in order:
		// LOCATION first (auxiliary path), then MODEL and TOKENS
		// (context), LAST SAMPLE (compact age) and SESSION last (the
		// row identity is the last to yield). STATE/REASON/CONF
		// are not in the list: they never yield. (2) Droppable right to
		// left (DESCENDING indexes: each drop only affects columns to its
		// right), never the protected ones: LAST, LOCATION, COST,
		// TOKENS, MODEL.
		t.setMaxWidth(width,
			[]flexCol{
				{7, 8}, // LOCATION (min = its header)
				{4, 6}, // MODEL
				{5, 6}, // TOKENS
				{8, 6}, // LAST SAMPLE (the compact age "40s"/"19.9h")
				{0, 8}, // SESSION: the identity, the last to yield
			},
			[]int{8, 7, 6, 5, 4},
		)
	}
	// Row order (harness groups → sessions → children, X2/D6) for the
	// --live per-row highlight (rowPaint looks up ids by index when
	// rendering). Harness rows keep an EMPTY id slot: they are never
	// highlighted (there is no agent_id to change).
	ids := make([]string, 0, len(view.Agents))
	isHarness := make([]bool, 0, len(view.Agents))
	if colorEnabled() {
		// ONE painter for the row-level decoration: the harness parent
		// rows in BOLD and the --live changed rows in bold (req 5). It
		// applies only to cells without per-column color (writeRow): the
		// STATE column keeps its state color. Padding is computed over
		// the PLAIN cell — ANSI never misaligns the table.
		t.setRowPaint(func(i int, c string) string {
			if c == "" {
				return c
			}
			out := c
			if i < len(isHarness) && isHarness[i] {
				out = ansiBold + out + ansiReset
			}
			if i < len(ids) && changes[ids[i]] {
				out = ansiBold + out + ansiReset
			}
			return out
		})
	}
	// content extracts the DATA cells of one row (session or agent): the
	// first cell is the NAME only — the tree connector is prepended by the
	// layout below (prefixes are LAYOUT, names are data).
	content := func(a *AgentStatus) []string {
		session := rowLabel(a, 28)
		location := "(unknown)"
		if a.WorkDir != "" {
			location = truncate(agentloc.ShortHome(a.WorkDir, home), 38)
		}
		// Last known state (Task 8, req 6): "UNKNOWN (OK 20.0h ago)"
		// — the part in parentheses is painted DIMMED (colorStateCell).
		state := a.State
		if a.PreviousState != "" {
			state = fmt.Sprintf("%s (%s %s)", a.State, a.PreviousState, humanAgo(a.LastSampleMS, nowMS))
		}
		return []string{
			truncate(session, 30), state,
			truncate(humanReason(a.Reason), 20), confidenceText(a.Confidence), truncate(a.Model, 22),
			tokensCell(a), costCell(a), location,
			humanShortAge(a.LastSampleMS, nowMS),
		}
	}
	// addRow appends ONE session/agent row: the first cell is the tree
	// connector (LAYOUT) + the row name (DATA, truncated by the caller with
	// its own budget — sessions 30, children 28/26 as before the tree).
	addRow := func(a *AgentStatus, prefix, name string) {
		ids = append(ids, a.AgentID)
		isHarness = append(isHarness, false)
		c := content(a)
		c[0] = prefix + name
		t.row(c...)
	}
	for _, g := range groupByHarness(view.Agents) {
		// The harness PARENT row: the name in the first cell, the rest
		// empty (bold via rowPaint when color is on).
		ids = append(ids, "")
		isHarness = append(isHarness, true)
		parent := make([]string, len(t.headers))
		parent[0] = harnessRowPrefix + g.name
		t.row(parent...)
		for _, a := range g.roots {
			addRow(a, sessionRowPrefix, truncate(rowLabel(a, 28), 30))
			for _, ch := range a.Children {
				addRow(ch, agentRowPrefix, truncate(rowLabel(ch, 26), 28))
			}
		}
	}
	return t
}

// confidenceText presents the confidence in the table (Task 8, req 5): the
// COMPLETE word — 'measured'/'estimated', not 'med'/'est' (the abbreviation
// read as "half"; the table has room and --json already carried the full
// word, which does not change). Empty → "-".
func confidenceText(c string) string {
	switch c {
	case string(model.ConfidenceMeasured):
		return "measured"
	case string(model.ConfidenceEstimated):
		return "estimated"
	default:
		return "-"
	}
}

// costCell presents the COST column ("-" without cost data).
func costCell(a *AgentStatus) string {
	if !a.HasCost {
		return "-"
	}
	return humanMoney(a.CostWindow)
}

// tokensCell is the TOKENS column (Task 9 — distinguish "0 new" from
// "0 ever"; the table is SHARED by `status` and the --live frame,
// point 4, so the fix reaches both):
//
//   - tokens_window > 0 → the window is what matters (as today, unchanged);
//   - tokens_window == 0 and the session has a cumulative in its attrs →
//     "0 (total <cumulative>)" — the same compact table format:
//     "0 new" in the window is NOT confused with a session that never
//     consumed (frozen buffer with no rollup in the window, Task 9);
//   - tokens_window == 0 with no cumulative or a REAL 0 cumulative → "0" with no suffix.
//     The 0-measured vs no-data distinction is NOT invented here: it is covered by the
//     state's REASON (§1.5: the sample persists its cause) and --json
//     (tokens_total_in/out present = measured, including 0; absent = no
//     data).
func tokensCell(a *AgentStatus) string {
	if a.TokensWindow != 0 {
		return humanTokens(a.TokensWindow)
	}
	if tot := totalTokensFrom(a); tot != nil && *tot > 0 {
		return fmt.Sprintf("0 (total %s)", humanTokens(*tot))
	}
	return "0"
}

// totalTokensFrom sums the PRESENT cumulatives of the row (nil = the last
// sample brought none; a partial breakdown sums whatever is there).
func totalTokensFrom(a *AgentStatus) *int64 {
	switch {
	case a.TokensTotalIn != nil && a.TokensTotalOut != nil:
		t := *a.TokensTotalIn + *a.TokensTotalOut
		return &t
	case a.TokensTotalIn != nil:
		t := *a.TokensTotalIn
		return &t
	case a.TokensTotalOut != nil:
		t := *a.TokensTotalOut
		return &t
	default:
		return nil
	}
}
