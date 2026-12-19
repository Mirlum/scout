// `scout status` (§7, A3/A4/C1, X2, step 5 §12): host summary.
//
//   - Reads the buffer in ModeReadOnly (D5: the DB is the interface — NEVER
//     touches the daemon, not even loopback); the history in samples is NOT
//     rewritten (C1).
//   - Evaluation AT READ TIME (C1): re-evaluates the state of each active
//     agent: last sample older than stale_after → UNKNOWN `stale`;
//     daemon not alive (orphaned lock/dead PID) → UNKNOWN
//     `daemon_not_running`. Live lock but old sample = stale; dead PID or
//     orphaned lock = daemon_not_running. The result comes out as
//     model.EstadoConMotivo: a non-OK state without a reason is impossible
//     (milestone req 1).
//   - Presentation (req 2): the reason and confidence travel TOGETHER with
//     the state — in the table (compact REASON/CONF columns, truncated; the
//     full value is in --json with reason/confidence) and in --json.
//   - Header (req 3): daemon health (DaemonHealth, health.go — the SAME
//     logic doctor consumes, req 4) + the time of the last sample;
//     dead daemon → "daemon: not running (PID X dead / orphan lock)".
//     Injectable clock (StatusOptions.Clock) to test thresholds without
//     sleeping.
//   - Location and readable name (v1.6, point 3): AGENT shows the readable
//     name (project folder + short session id, from LOCAL-ONLY §5
//     agent_locations) and the ROOT-hash column is REPLACED by LOCATION
//     (path with ~ for the home; "(unknown)" if the source did not
//     provide it — R5: never rebuilt from the slug). --json does NOT carry
//     working_directory EXCEPT with --with-paths (shareable by default);
//     display_name (basename + short id) always travels.
//   - "Agents" = active ROOT SESSIONS inside status.active_window
//     (default 24 h, A3): children (populated parent_agent_id, D6) are shown
//     NESTED under their parent and do NOT inflate the count (X2). --all
//     shows them all (and agents outside the window).
//   - A4 two paths: with buffer → readonly read (< 1 s, criterion §13);
//     without buffer → cold path: one-shot IN-PROCESS sweep (same pipeline,
//     persisting NOTHING) with an explicit warning and a < 30 s target.
//   - No buffer and nothing to scan → clear message "run `scout watch`
//     first" (never a stacktrace).
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
	"github.com/spf13/cobra"
)

// StatusOptions parameterizes the report (CLI flags + config). Clock is the
// INJECTABLE clock (C1: the stale/daemon_not_running thresholds are tested
// without sleeping; nil = system clock).
type StatusOptions struct {
	JSON      bool
	Harness   string
	State     string
	Agent     string
	Window    time.Duration // 0 = config status.active_window
	All       bool          // --all (X2): all sessions, outside the window too
	WithPaths bool          // --with-paths (v1.6): --json carries working_directory
	Live      bool          // --live (v1.6, point 4): the live view (live.go)
	Clock     Clock
}

// Clock is status's clock (injectable to test the C1 thresholds).
type Clock interface{ Now() time.Time }

// systemClock is the real clock (default).
type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// now returns the evaluation instant (clock injection, C1).
func (o StatusOptions) now() time.Time {
	if o.Clock != nil {
		return o.Clock.Now()
	}
	return systemClock{}.Now()
}

// AgentStatus is the row of ONE agent in the status view (with nested
// children, X2/D6).
type AgentStatus struct {
	AgentID      string `json:"agent_id"`
	Harness      string `json:"harness"`
	State        string `json:"estado"` // re-evaluated AT READ TIME (C1)
	Reason       string `json:"reason"` // reason ALWAYS present (§1.5)
	Confidence   string `json:"confidence,omitempty"`
	Model        string `json:"model,omitempty"`
	TokensWindow int64  `json:"tokens_window"`
	// TokensTotalIn/Out (Assignment 9): the session CUMULATIVES that live in
	// the last sample's attrs (attrs.tokens_input/_output, §5: the sample's
	// attrs are the harness's cumulatives, not window deltas).
	// nil = the last sample did NOT bring the cumulative (no data); 0 = a
	// REAL measured zero. The table's "measured 0 vs no data" distinction
	// is covered by the state's REASON (§1.5); here the pointer also
	// preserves it for --json without inventing new semantics.
	TokensTotalIn  *int64  `json:"tokens_total_in,omitempty"`
	TokensTotalOut *int64  `json:"tokens_total_out,omitempty"`
	CostWindow     float64 `json:"cost_usd_window"`
	HasCost        bool    `json:"has_cost"`
	ProjectHash    string  `json:"project_hash,omitempty"` // hash, never a path (§6.2)
	// DisplayName (v1.6): readable name '<project-folder> <short-id>'
	// (e.g. "mi-proyecto b3f5F"). SHAREABLE (only the project's basename +
	// short id): --json always carries it by default.
	DisplayName string `json:"display_name,omitempty"`
	// WorkDir is the INTERNAL location (clear-text path, LOCAL-ONLY): the
	// local table ALWAYS shows it; --json only with --with-paths (v1.6: a
	// redirected, shared JSON does not leak paths by accident).
	WorkDir string `json:"-"`
	// WorkingDirectory goes out in --json ONLY with --with-paths (v1.6).
	WorkingDirectory string `json:"working_directory,omitempty"`
	LastSampleMS     int64  `json:"last_sample_ms"`
	LastSeenMS       int64  `json:"last_seen_ms"`
	// PrevEstado (Assignment 8, req 6): the LAST KNOWN state of the
	// contract (the one persisted in the last sample) when the read-time
	// re-evaluation degraded the row to UNKNOWN (daemon_not_running /
	// stale). PRESENTATION ONLY: `json:"-"` — the --json contract does NOT
	// change (§1.5: additional information, never a substitute for the
	// state). The table shows it DIMMED with its age: "UNKNOWN (OK 20.0h
	// ago)".
	PreviousState string         `json:"-"`
	Children      []*AgentStatus `json:"children,omitempty"`
}

// DaemonStatus is the daemon state as seen at read time (C1/C2). Assignment
// 6: adds the SUPERVISION state (install/uninstall manage it — this field
// only queries) and the downtime estimate (down_since_ms: the last buffer
// write; 0 = no data). ADDITIVE keys: nothing published changes (§7).
type DaemonStatus struct {
	Running   bool   `json:"running"`
	LockPath  string `json:"lock_path"`
	HolderPID int    `json:"holder_pid,omitempty"`
	PIDAlive  bool   `json:"pid_alive"`
	Reason    string `json:"reason"`
	// Task 6 (req 4): "installed (automatic restart)" / "not installed
	// (run `scout install`)" / "" = not probed.
	Supervision string `json:"supervision,omitempty"`
	DownSinceMS int64  `json:"down_since_ms,omitempty"`
}

// StatusSummary is the top summary (the "product question": how many
// agents do I have and how much did they consume?).
type StatusSummary struct {
	WindowMS  int64          `json:"window_ms"`
	Agents    int            `json:"agents"` // ROOT SESSIONS shown (X2)
	Children  int            `json:"children"`
	ByState   map[string]int `json:"by_estado"`
	Tokens    int64          `json:"tokens_window"` // roots + children shown
	Cost      float64        `json:"cost_usd_window"`
	HasCost   bool           `json:"has_cost"`
	NoSamples int            `json:"without_samples"` // roots omitted for having no sample yet
}

// StatusView is status's full output (table and --json come from here).
type StatusView struct {
	GeneratedAtMS int64          `json:"generated_at_ms"`
	ColdPath      bool           `json:"cold_path"`
	WindowMS      int64          `json:"window_ms"`
	LastSampleMS  int64          `json:"last_sample_ms"` // the MOST RECENT in the buffer (0 = no samples)
	Daemon        DaemonStatus   `json:"daemon"`
	Summary       StatusSummary  `json:"summary"`
	Agents        []*AgentStatus `json:"agents"`
	// ContractVersion (step 2, RF-0.11/RNF-08): version of the --json
	// output contract. ALWAYS present (no omitempty): also goes out on the
	// cold path. It is independent of the buffer's schema_version — it is
	// not read from the buffer, it is the cli.ContractVersion package
	// constant. Declared at the END so the order of existing keys is not
	// altered.
	ContractVersion string `json:"contract_version"`
}

// anyUnknown reports whether any SHOWN agent ended up UNKNOWN (exit 3, §7):
// it walks the whole tree — a UNKNOWN child counts too (§7: persistent
// UNKNOWN, at the root or nested under its parent, X2/D6).
func (v *StatusView) anyUnknown() bool {
	var walk func(as []*AgentStatus) bool
	walk = func(as []*AgentStatus) bool {
		for _, a := range as {
			if a.State == string(model.EstadoUnknown) || walk(a.Children) {
				return true
			}
		}
		return false
	}
	return walk(v.Agents)
}

func newStatusCmd() *cobra.Command {
	var opts StatusOptions
	cmd := &cobra.Command{
		Use:   "status",
		Short: "State of local agents (active window; readonly buffer read, §7)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			opts.JSON, _ = c.Flags().GetBool("json")
			// SINGLE color mechanism (color.go): resolved ONCE here; the
			// render consults colorEnabled() — no opts.Colors.
			setupColorMode(c, cfg, os.Stdout)
			if w, _ := c.Flags().GetString("window"); strings.TrimSpace(w) != "" {
				d, perr := time.ParseDuration(w)
				if perr != nil {
					return fmt.Errorf("--window %q is not a duration (e.g. 24h, 48h): %w", w, perr)
				}
				opts.Window = d
			}
			if opts.Live {
				// Live view (v1.6, point 4): LOCAL refresh, each cycle
				// opens/reads/closes the connection (live.go). Ctrl+C exits
				// cleanly.
				raw, _ := c.Flags().GetString("interval")
				iv, iverr := resolveInterval(raw, os.Stderr)
				if iverr != nil {
					return iverr
				}
				_, _, err := runStatusLive(c.Context(), ps, cfg, opts, iv, os.Stdout, os.Stderr)
				return err
			}
			exit, _, err := runStatus(c.Context(), ps, cfg, opts, os.Stderr)
			if err != nil {
				return err
			}
			if exit == 3 {
				return ErrExit3
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&opts.Harness, "harness", "", "filter by harness (claude-code|opencode|hermes)")
	cmd.Flags().StringVar(&opts.State, "estado", "", "filter by contract state (OK|WARNING|CRITICAL|UNKNOWN)")
	cmd.Flags().StringVar(&opts.Agent, "agent", "", "filter by agent id substring")
	cmd.Flags().String("window", "", "override of status.active_window (A3; e.g. 2h)")
	cmd.Flags().BoolVar(&opts.All, "all", false, "show ALL root and child sessions, including those outside the active window (X2)")
	cmd.Flags().BoolVar(&opts.WithPaths, "with-paths", false, "in --json, include working_directory (v1.6: without the flag the JSON carries no paths — shareable by default)")
	cmd.Flags().BoolVar(&opts.Live, "live", false, "live view (v1.6, point 4): refreshes LOCALLY every --interval by reading the buffer (no network, no keyboard; Ctrl+C exits and restores the terminal)")
	cmd.Flags().String("interval", "2s", "--live refresh interval (default 2s; minimum 500ms — smaller values are rescaled with a warning)")
	return cmd
}

// runStatus runs the report (returns the §7 exit code and the view).
func runStatus(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, stderr io.Writer) (int, *StatusView, error) {
	// Assignment 6 (req 4/5): supervision is probed ONCE per invocation
	// (the header reports it; a subprocess per cycle would break §9.4).
	sup := probeSupervision()
	health, err := probeDaemonHealth(ps, cfg, opts.now(), 0, sup)
	daemonSt := daemonStatusFrom(health, err)
	window := statusWindow(opts, cfg)
	now := opts.now()

	if !fileExists(ps.Buffer) {
		return runStatusCold(ctx, ps, cfg, opts, health, daemonSt, window, now, stderr)
	}
	return runStatusHot(ctx, ps, cfg, opts, health, daemonSt, window, now)
}

// daemonStatusFrom translates ONE probed health (health.go) into the JSON
// DaemonStatus (§7) — shared by one-shot status and each --live cycle.
func daemonStatusFrom(health DaemonHealth, probeErr error) DaemonStatus {
	st := DaemonStatus{
		Running:     health.Running,
		LockPath:    health.Probe.Path,
		HolderPID:   health.Probe.HolderPID,
		PIDAlive:    health.Probe.PIDAlive,
		Reason:      health.Probe.ReasonText(),
		Supervision: health.Supervision.Header(), // "" = not probed (nil)
		DownSinceMS: health.DownSinceMS,
	}
	if probeErr != nil {
		// Lock probe unavailable (permissions/IO on the lockfile): the LOCK
		// diagnosis is honest (C2) and freshness (C1) is still evaluable
		// with the partial struct (health.go) — the report is NOT aborted
		// (unification with doctor also on the error path).
		st.Reason = "lock probe not available: " + probeErr.Error()
	}
	return st
}

// statusWindow resolves the effective active window (A3): --window flag or
// status.active_window config (shared by one-shot status and --live).
func statusWindow(opts StatusOptions, cfg config.Config) time.Duration {
	if opts.Window > 0 {
		return opts.Window
	}
	return cfg.Status.ActiveWindow.D()
}

// evaluateStateInRead applies C1 to ONE sample (pure, testable function):
//   - dead daemon → UNKNOWN daemon_not_running (with no live daemon NO
//     reading shows eternal OK, §1.5);
//   - sample older than stale_after → UNKNOWN stale;
//   - otherwise the persisted state is kept (the history is not rewritten).
//
// The result is model.EstadoConMotivo: the read state NEVER comes out
// without a reason (impossible by construction; milestone req 1). Reason
// presentation rule (path unification): a GLOBAL read reason
// (daemon_not_running/stale) overrides the sample's confidence — the
// persisted state is never presented — but it does NOT ERASE the persisted
// specific reason's information (A1): if the sample was already UNKNOWN for
// its own cause (schema_drift, schema_unverified, …), that cause survives
// as SECONDARY in the compound reason ("daemon_not_running + schema_drift"),
// same as on the cold path. A persisted sample that does not reconstruct a
// valid pair (e.g. a state without a reason in the buffer) is NOT presented
// as OK: it degrades to UNKNOWN stale (honesty, §1.5).
func evaluateStateInRead(persistedState, persistedReason string, lastSampleMS, nowMS int64, staleAfter time.Duration, daemonRunning bool) model.EstadoConMotivo {
	// Only a persisted UNKNOWN reason counts as a "specific reason" worth
	// preserving (an OK reason like "actividad" does not compose).
	secondary := model.StatusReason("")
	if r := model.StatusReason(persistedReason); r.IsUnknownReason() {
		secondary = r
	}
	if !daemonRunning {
		return model.UnknownMotivado(model.ReasonDaemonNotRunning).ConSecundaria(secondary)
	}
	if lastSampleMS <= 0 || nowMS-lastSampleMS > staleAfter.Milliseconds() {
		return model.UnknownMotivado(model.ReasonStale).ConSecundaria(secondary)
	}
	if par, err := model.EstadoConMotivoPersistido(persistedState, persistedReason); err == nil {
		return par
	}
	// Persisted sample that violates the pair (state without reason or
	// other corruption): not evaluable (§1.5: a state without a reason is
	// not a valid sample) → honest UNKNOWN stale, never a "reasonless"
	// state.
	return model.UnknownMotivado(model.ReasonStale)
}

// ---------------------------------------------------------------- hot path

func runStatusHot(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, health DaemonHealth, daemonSt DaemonStatus, window time.Duration, now time.Time) (int, *StatusView, error) {
	view, err := computeStatusHot(ctx, ps, cfg, opts, health, daemonSt, window, now)
	if err != nil {
		return 1, nil, err // the store returns clear messages (future version, D2)
	}
	health.LastSampleMS = view.LastSampleMS
	renderStatus(os.Stdout, view, opts, health)
	if view.anyUnknown() {
		return 3, view, nil
	}
	return 0, view, nil
}

// computeStatusHot builds the hot path view WITHOUT rendering.
// It is the heart shared by one-shot `status` and EVERY --live cycle
// (point 4: the live view REFRESHES this view — reuse, never a second
// evaluation logic). Point 4 req 7 lives here: the readonly
// connection is OPENED, READ and CLOSED inside the call — never held
// across cycles (D5: the daemon writes in parallel and its 60 s WAL
// checkpoints must not be blocked by a persistent reader).
func computeStatusHot(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, health DaemonHealth, daemonSt DaemonStatus, window time.Duration, now time.Time) (*StatusView, error) {
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	views, err := st.LoadAgentViews(ctx)
	if err != nil {
		return nil, err
	}
	totals, err := st.WindowTotalsByAgent(ctx, now.Add(-window).UnixMilli())
	if err != nil {
		return nil, err
	}
	// agent_locations (v1.6, LOCAL-ONLY): readable name + location per
	// agent. Buffer "1.2" not migrated → empty map (LoadAgentLocations is
	// tolerant): the presentation degrades to "(unknown)" without error.
	locations, err := st.LoadAgentLocations(ctx)
	if err != nil {
		return nil, err
	}

	view := &StatusView{
		ContractVersion: ContractVersion,
		GeneratedAtMS:   now.UnixMilli(),
		WindowMS:        window.Milliseconds(),
		Daemon:          daemonSt,
	}
	view.Summary.ByState = map[string]int{}

	windowStart := now.Add(-window).UnixMilli()
	viewOf := map[string]store.AgentView{}
	byID := map[string]*AgentStatus{}
	all := make([]*AgentStatus, 0, len(views))
	newest := int64(0)
	for i := range views {
		v := views[i]
		if v.SampleTS > newest {
			newest = v.SampleTS
		}
		viewOf[v.AgentID] = v
		a := &AgentStatus{
			AgentID:      v.AgentID,
			Harness:      v.Harness,
			ProjectHash:  v.ProjectHash,
			LastSampleMS: v.SampleTS,
			LastSeenMS:   v.LastSeen,
		}
		// C1 at read time: "daemon dead" is only asserted with a CONCLUSIVE
		// probe. With the probe unavailable (ProbeErr, permissions/IO
		// on the lockfile) daemon_not_running is not applied — the sample's
		// freshness decides (UNKNOWN stale if it expired stale_after),
		// the SAME criterion doctor reports (unification also on the
		// error path).
		daemonRunning := daemonSt.Running
		if health.ProbeErr != nil {
			daemonRunning = true
		}
		par := evaluateStateInRead(v.SampleState, v.SampleReason, v.SampleTS, now.UnixMilli(), cfg.Thresholds.StaleAfter.D(), daemonRunning)
		a.State, a.Reason = string(par.Estado()), par.Motivo()
		// Task 8 (req 6): if the read-time re-evaluation DEGRADED the sample
		// to UNKNOWN (daemon_not_running/stale) but the persisted sample
		// carried a valid contract state, the table adds that LAST KNOWN
		// STATE dimmed with its age. The pair comes out as is
		// only when the read is reliable (fresh + live daemon): every
		// UNKNOWN with a non-UNKNOWN persisted state IS a read degradation.
		if par.Estado() == model.EstadoUnknown && v.HasSample && model.Estado(v.SampleState) != model.EstadoUnknown {
			a.PreviousState = v.SampleState
		}
		if v.HasSample {
			a.Confidence = v.SampleConfidence
			a.Model = v.SampleModel
			// Task 9: the session cumulatives live in the last sample's
			// attrs — context for the TOKENS column when the
			// window is 0 (frozen buffer, no rollup in the window).
			a.TokensTotalIn, a.TokensTotalOut = totalAttrs(v.SampleAttrsJSON)
		}
		if t, ok := totals[v.AgentID]; ok {
			a.TokensWindow = t.Tokens()
			a.CostWindow = t.Cost
			a.HasCost = t.HasCost
		}
		if loc, ok := locations[v.AgentID]; ok {
			applyLocation(a, loc.WorkingDirectory, loc.DisplayName, opts.WithPaths)
		}
		byID[v.AgentID] = a
		all = append(all, a)
	}

	// Nest children under their parent (D6/X2); a child with a dangling parent (not in the
	// inventory) is presented as a root — the relation is only declared with a
	// verified parent (parser boundary).
	var roots []*AgentStatus
	for _, a := range all {
		if parent, ok := byID[viewOf[a.AgentID].ParentAgentID]; ok {
			parent.Children = append(parent.Children, a)
		} else {
			roots = append(roots, a)
		}
	}

	// Visibility: active roots within the window (A3) or all with --all;
	// presentation filters. Children follow their parent.
	var shown []*AgentStatus
	noSamples := 0
	for _, r := range roots {
		v := viewOf[r.AgentID]
		active := opts.All || v.LastSeen >= windowStart || v.SampleTS >= windowStart
		if !active {
			continue
		}
		if v.SampleTS <= 0 {
			// Agent registered with NO sample at all: not evaluable yet (§1.5:
			// the state without reason is not a valid sample) — it is reported in the
			// summary, a state is never invented.
			noSamples++
			if !opts.All {
				continue
			}
		}
		if !statusFilterMatch(opts, r) {
			continue
		}
		// Visible children: all with --all; within the active window otherwise.
		var visible []*AgentStatus
		for _, ch := range r.Children {
			cv := viewOf[ch.AgentID]
			childActive := opts.All || cv.LastSeen >= windowStart
			if !childActive || !statusFilterMatch(opts, ch) {
				continue
			}
			visible = append(visible, ch)
		}
		r.Children = visible
		shown = append(shown, r)
	}

	view.Agents = shown
	view.LastSampleMS = newest
	fillSummary(view, shown, noSamples)
	return view, nil
}

// statusFilterMatch applies the presentation filters (harness/state/agent)
// over a row (root or child).
func statusFilterMatch(opts StatusOptions, a *AgentStatus) bool {
	if opts.Harness != "" && a.Harness != opts.Harness {
		return false
	}
	if opts.State != "" && !strings.EqualFold(a.State, opts.State) {
		return false
	}
	if opts.Agent != "" && !strings.Contains(a.AgentID, opts.Agent) {
		return false
	}
	return true
}

// fillSummary aggregates the summary (X2: the count is of ROOT SESSIONS; the
// consumption sums roots + shown children — subagents consume by themselves).
func fillSummary(view *StatusView, shown []*AgentStatus, noSamples int) {
	s := &view.Summary
	s.NoSamples = noSamples
	s.ByState = map[string]int{}
	for _, r := range shown {
		s.Agents++
		s.ByState[r.State]++
		s.Tokens += r.TokensWindow
		if r.HasCost {
			s.Cost += r.CostWindow
			s.HasCost = true
		}
		for _, ch := range r.Children {
			s.Children++
			s.ByState[ch.State]++
			s.Tokens += ch.TokensWindow
			if ch.HasCost {
				s.Cost += ch.CostWindow
				s.HasCost = true
			}
		}
	}
	for _, e := range model.Estados() {
		if _, ok := s.ByState[string(e)]; !ok {
			s.ByState[string(e)] = 0
		}
	}
}

// ---------------------------------------------------------------- cold path

// runStatusCold: no buffer (A4/§13). One-shot IN-PROCESS sweep with an explicit
// warning and a config cap; the agents found come out with UNKNOWN
// daemon_not_running (no live daemon means no reliable read, C1) + what the
// sweep finds. NOTHING is written: neither buffer nor cursors.
func runStatusCold(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, health DaemonHealth, daemonSt DaemonStatus, window time.Duration, now time.Time, stderr io.Writer) (int, *StatusView, error) {
	fmt.Fprintf(stderr, "cold path: no buffer — scanning harness sources (persisting nothing; cap %s, §13 target < 30 s)...\n", humanDur(cfg.Status.ColdScanTimeout.D()))
	cold, err := daemon.ColdScan(ctx, daemon.ColdOptions{Paths: &ps, Config: &cfg})
	if err != nil {
		return 1, nil, err
	}

	view := &StatusView{
		ContractVersion: ContractVersion,
		GeneratedAtMS:   now.UnixMilli(),
		ColdPath:        true,
		WindowMS:        window.Milliseconds(),
		Daemon:          daemonSt,
	}
	view.Summary.ByState = map[string]int{}

	byID := map[string]*AgentStatus{}
	var roots []*AgentStatus
	noSamples := 0
	newest := int64(0)
	for _, h := range cold.Harnesses {
		if strings.Contains(h.Harness, ".yaml") || strings.Contains(h.Harness, "manifests.d") {
			fmt.Fprintf(stderr, "warning: %s invalid — harness disabled: %s\n", h.Harness, strings.Join(h.Errors, "; "))
			continue
		}
		if len(h.Roots) == 0 && len(h.Samples) == 0 {
			continue
		}
		if h.SourceUnreadable {
			fmt.Fprintf(stderr, "warning: unreadable source for %s: %s\n", h.Harness, h.UnreadableDetail)
		}
		for _, s := range h.Samples {
			if s.Ts > newest {
				newest = s.Ts
			}
			// C1: no live daemon — UNKNOWN daemon_not_running state
			// (impossible to construct without a reason, milestone req 1).
			par := model.UnknownMotivado(model.ReasonDaemonNotRunning)
			if h.SchemaIssue != "" {
				// A1: the shape does not match known fixtures — the specific
				// reason survives as SECONDARY in the compound one (the rule is
				// the SAME as on the hot path, ConSecundaria): the presentation
				// state is still daemon_not_running (with no live daemon NO
				// read ever shows eternal OK, C1).
				par = par.ConSecundaria(h.SchemaIssue)
			}
			a := &AgentStatus{
				AgentID:      s.AgentID,
				Harness:      h.Harness,
				State:        string(par.Estado()),
				Reason:       par.Motivo(),
				Confidence:   string(s.Confidence),
				Model:        s.Model,
				LastSampleMS: s.Ts,
				LastSeenMS:   s.Ts,
			}
			if s.Tokens != nil {
				a.TokensWindow = *s.Tokens // session cumulative (no rollup yet)
			}
			// Task 9: the cold path shares the --json semantics —
			// the session cumulatives are in the sample's attrs.
			a.TokensTotalIn, a.TokensTotalOut = totalAttrsFrom(s.Attrs)
			if c, ok := s.Attrs["cost_usd"].(float64); ok {
				a.CostWindow = c
				a.HasCost = true
			}
			byID[s.AgentID] = a
		}
		// Locations of the cold sweep (v1.6): in the sweep's own memory
		// (the cold path persists NOTHING, A4) — local presentation same
		// as the hot path.
		for _, loc := range h.Locations {
			if a, ok := byID[loc.AgentID]; ok {
				applyLocation(a, loc.WorkingDirectory, loc.DisplayName, opts.WithPaths)
			}
		}
		// Nesting (D6/X2) with the sweep's VERIFIED parent; records
		// without a sample are not evaluable (§1.5) — honest count, no state.
		parentOf := map[string]string{}
		for _, ag := range h.Agents {
			parentOf[ag.AgentID] = ag.ParentAgentID
		}
		for _, ag := range h.Agents {
			a, ok := byID[ag.AgentID]
			if !ok {
				noSamples++
				continue
			}
			if parentID := parentOf[ag.AgentID]; parentID != "" {
				if parent, ok := byID[parentID]; ok {
					parent.Children = append(parent.Children, a)
					continue
				}
			}
			roots = append(roots, a)
		}
	}

	var shown []*AgentStatus
	for _, r := range roots {
		if !statusFilterMatch(opts, r) {
			continue
		}
		var visible []*AgentStatus
		for _, ch := range r.Children {
			if statusFilterMatch(opts, ch) {
				visible = append(visible, ch)
			}
		}
		r.Children = visible
		shown = append(shown, r)
	}
	view.Agents = shown
	view.LastSampleMS = newest
	health.LastSampleMS = newest
	fillSummary(view, shown, noSamples)

	if cold.TimedOut {
		fmt.Fprintln(stderr, "warning: the cold sweep reached the time cap (config status.cold_scan_timeout): the result is PARTIAL (A4/§13)")
	}

	if len(shown) == 0 && cold.InstalledCount() == 0 {
		// No buffer and nothing to scan: clear message (never a stacktrace).
		fmt.Fprintln(os.Stdout, "no buffer and no harness data found: run `scout watch` first (creates the buffer and starts the daemon)")
		return 3, view, nil
	}

	renderStatus(os.Stdout, view, opts, health)
	return 3, view, nil // the whole cold path is UNKNOWN daemon_not_running (C1)
}

// applyLocation applies ONE location (v1.6, LOCAL-ONLY) to a row: the
// display_name ALWAYS (it is shareable: basename + short id); the clear-text
// path stays in WorkDir (the local table shows it) and in
// WorkingDirectory (JSON) ONLY with --with-paths — a shared JSON without
// paths is the default (§7 v1.6).
func applyLocation(a *AgentStatus, dir, displayName string, withPaths bool) {
	if dir != "" {
		a.WorkDir = dir
		if withPaths {
			a.WorkingDirectory = dir
		}
	}
	if displayName != "" {
		a.DisplayName = displayName
	}
}

// ---------------------------------------------------------------- render

func renderStatus(w *os.File, view *StatusView, opts StatusOptions, health DaemonHealth) {
	if opts.JSON {
		renderStatusJSON(w, view)
		return
	}
	renderStatusTable(w, view, health)
}

func renderStatusJSON(w *os.File, view *StatusView) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(view)
}

func renderStatusTable(w *os.File, view *StatusView, health DaemonHealth) {
	// Terminal width (Task 8, req 2): if there is a measurable console, the
	// table is TRUNCATED to that width (LOCATION/SESSION yield; state/reason/
	// CONF never); in a pipe nothing is measured → no cap (the script receives
	// the full row — the truncation is terminal presentation).
	width := 0
	if aw, _, ok := terminalSize(w); ok {
		width = aw
	}
	renderStatusTableWidth(w, view, health, width)
}

// renderStatusTableWidth is the one-shot render with the INJECTED width (tests
// have no measurable console; in production renderStatusTable measures the
// TTY). With width > 0 the SAME --live frame rule (Task 8, req 2)
// reaches header and summary: every render line measures ≤ width.
func renderStatusTableWidth(w io.Writer, view *StatusView, health DaemonHealth, width int) {
	// Header (req 3): the SAME daemon health doctor evaluates
	// (DaemonHealth — health.go: one logic, not two).
	fmt.Fprintln(w, line(fmt.Sprintf(
		"scout status — window %s — %s", humanDur(time.Duration(view.WindowMS)*time.Millisecond), health.HeaderText()), width))
	var rb strings.Builder
	statusSummaryText(&rb, view)
	for _, l := range strings.Split(strings.TrimRight(rb.String(), "\n"), "\n") {
		fmt.Fprintln(w, line(l, width))
	}
	buildStatusTable(view, health, nil, width).render(w)
}

// statusSummaryText writes the summary block after the title line
// (shared by one-shot `status` and each --live cycle's frame,
// point 4: a single presentation logic — reuse, not duplication).
func statusSummaryText(w io.Writer, view *StatusView) {
	s := &view.Summary
	parts := make([]string, 0, 4)
	for _, e := range model.Estados() {
		if n := s.ByState[string(e)]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", string(e), n))
		}
	}
	if parts == nil {
		parts = []string{"(no agents in the window)"}
	}
	fmt.Fprintf(w, "%d agents (root)%s — by state: %s\n", s.Agents, childSuffix(s.Children), strings.Join(parts, " · "))
	if s.HasCost {
		fmt.Fprintf(w, "window tokens: %s — window cost: %s\n", humanTokens(s.Tokens), humanMoney(s.Cost))
	} else {
		fmt.Fprintf(w, "window tokens: %s\n", humanTokens(s.Tokens))
	}
	if view.ColdPath {
		fmt.Fprintln(w, "(cold path: data from a one-shot sweep, NO live daemon — every state is UNKNOWN daemon_not_running, C1)")
	}
	if s.NoSamples > 0 {
		fmt.Fprintln(w, fmt.Sprintf("(%d agent(s) registered with no samples yet: no evaluable state, §1.5)", s.NoSamples))
	}
	fmt.Fprintln(w)
}

// buildStatusTable builds the rows table (shared by one-shot
// `status` and the --live frame, point 4). `changes` != nil highlights (point 4
// req 5) the rows whose agent_id changed since the previous refresh —
// ONLY with color (colorEnabled, unique mechanism of point 2); the STATE
// column keeps its state color inside the highlighted row.
//
// `width` (Task 8, req 2): > 0 truncates every row to that width with the clear
// yielding rule — LOCATION and SESSION (and MODEL/TOKENS if needed)
// are the FLEXIBLE ones; STATE/REASON/CONF are NEVER truncated (the state
// contract §1.5 always comes out complete). 0 = no cap (pipe: no known
// console, the row goes in full).
func buildStatusTable(view *StatusView, health DaemonHealth, changes map[string]bool, width int) *table {
	nowMS := view.GeneratedAtMS
	// REASON/CONF (req 2): the state's reason and the confidence travel TOGETHER with
	// the state in the table. Compact column: the reason is truncated with "…" and the
	// COMPLETE version is in --json (reason/confidence, full fields).
	//
	// LOCATION/SESSION (v1.6, point 3; renamed in Task 8, req 4): the
	// cryptic ROOT-hash column is REPLACED by LOCATION (directory
	// path with ~ for the home — the local table may show the path:
	// it is the user's disk, §5 v1.6) and SESSION carries the readable name
	// (project folder + short session id; falls back to the truncated
	// native id if there is no agent_locations yet). "SESSION" and not "AGENT"
	// (Task 8, req 4): what the table lists are harness SESSIONS —
	// each one a row (identity v1, Task 7) — not agent
	// definitions. The --json does not change (it uses display_name).
	home, _ := os.UserHomeDir()
	t := newTable("SESSION", "HARNESS", "STATE", "REASON", "CONF", "MODEL", "TOKENS", "COST", "LOCATION", "LAST SAMPLE")
	t.setColorFn(2, colorStateCell)
	if width > 0 {
		// Yielding rule (Task 8, req 2). (1) FLEXIBLES, in order:
		// LOCATION first (auxiliary path), then MODEL and TOKENS
		// (context), LAST SAMPLE (compact age) and SESSION last (the
		// row identity is the last to yield). STATE/REASON/CONF
		// are not in the list: they never yield. (2) Droppable right to
		// left (DESCENDING indexes: each drop only affects columns to its
		// right), never the protected ones: LAST, LOCATION, COST,
		// TOKENS, MODEL, HARNESS.
		t.setMaxWidth(width,
			[]flexCol{
				{8, 8}, // LOCATION (min = its header)
				{5, 6}, // MODEL
				{6, 6}, // TOKENS
				{9, 6}, // LAST SAMPLE (the compact age "40s"/"19.9h")
				{0, 8}, // SESSION: the identity, the last to yield
			},
			[]int{9, 8, 7, 6, 5, 1},
		)
	}
	// Row order (roots + nested children, X2/D6) for the --live per-row
	// highlight (rowPaint looks up ids by index when rendering).
	ids := make([]string, 0, len(view.Agents))
	if len(changes) > 0 && colorEnabled() {
		t.setRowPaint(func(i int, c string) string {
			if i < len(ids) && changes[ids[i]] {
				return ansiBold + c + ansiReset
			}
			return c
		})
	}
	cell := func(a *AgentStatus) []string {
		session := a.DisplayName
		if session == "" {
			session = truncate(nativeID(a.AgentID), 28) // no location yet: native id (previous boundary)
		}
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
			truncate(session, 30), a.Harness, state,
			truncate(a.Reason, 20), confidenceText(a.Confidence), truncate(a.Model, 22),
			tokensCell(a), costCell(a), location,
			humanShortAge(a.LastSampleMS, nowMS),
		}
	}
	row := func(a *AgentStatus, agentCell string) {
		ids = append(ids, a.AgentID)
		c := cell(a)
		if agentCell != "" {
			c[0] = agentCell
		}
		t.row(c...)
	}
	for _, a := range view.Agents {
		row(a, "")
		for _, ch := range a.Children {
			if ch.DisplayName == "" {
				row(ch, "└─ "+truncate(nativeID(ch.AgentID), 26))
			} else {
				row(ch, "└─ "+truncate(ch.DisplayName, 28))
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

// nativeID extracts the native id from the agent_id '<harness>:<hashed-source>:<id>'
// (C4: the hashed source; for the table the native id suffices).
// v1.6: only a FALLBACK when the agent has no agent_locations yet.
func nativeID(agentID string) string {
	if i := strings.LastIndexByte(agentID, ':'); i >= 0 {
		return agentID[i+1:]
	}
	return agentID
}

func costCell(a *AgentStatus) string {
	if !a.HasCost {
		return "-"
	}
	return humanMoney(a.CostWindow)
}

// ---------------------------------------------------------------- Task 9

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

// totalAttrs extracts the session cumulatives (attrs.tokens_input/_output)
// from the last sample's attrs JSON (§5: attrs = metrics-only with the
// harness's CUMULATIVES). nil = the sample did not bring the cumulative.
func totalAttrs(attrsJSON string) (*int64, *int64) {
	return totalAttrsFrom(store.ParseAttrsJSON(attrsJSON))
}

// totalAttrsFrom is the variant over the already decoded map (cold path).
func totalAttrsFrom(attrs map[string]any) (*int64, *int64) {
	if attrs == nil {
		return nil, nil
	}
	var in, out *int64
	if v, ok := attrNumber(attrs, "tokens_input"); ok {
		in = &v
	}
	if v, ok := attrNumber(attrs, "tokens_output"); ok {
		out = &v
	}
	return in, out
}

// attrNumber extracts an integer number from attrs (JSON attrs decode to
// float64; in-memory paths may bring int/int64).
func attrNumber(m map[string]any, k string) (int64, bool) {
	switch v := m[k].(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	default:
		return 0, false
	}
}

func childSuffix(children int) string {
	if children > 0 {
		return fmt.Sprintf(" (+%d nested children)", children)
	}
	return ""
}
