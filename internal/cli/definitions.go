package cli

// Definition discovery CLI (v1.18 — spec «descubrimiento de definiciones» v0.1
// adopted): `scout sources` manages the independent routes file (sources.toml)
// and `scout definitions` discovers the agent/skill definitions on disk and
// shows their derived state (waiting / in use / huérfana).
//
// Privacy (RN-03/§6.2, spec §5.2): the local table MAY show the cleartext path
// (it is the user's own disk, like the status LOCATION column); --json carries
// paths ONLY with --with-paths. The body of the definitions is NEVER read nor
// stored (only the frontmatter metadata + the local fingerprint).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/definitions"
	"github.com/mirlum/scout/internal/defsource"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------- sources

func newSourcesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sources",
		Short: "Manage the definition-discovery routes (sources.toml, v1.18)",
	}
	cmd.AddCommand(newSourcesAddCmd(), newSourcesListCmd(), newSourcesRemoveCmd())
	return cmd
}

func newSourcesAddCmd() *cobra.Command {
	var kind, path, harness, scope string
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Declare a folder to audit (the path points AT the definitions folder)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, _, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			f, err := defsource.Load(ps.ConfigDir)
			if err != nil {
				return err
			}
			sc := defsource.Scope(strings.TrimSpace(scope))
			if sc == "" {
				sc = defsource.ScopeDeclared
			}
			src := defsource.Source{
				Harness: strings.TrimSpace(harness),
				Kind:    defsource.Kind(strings.TrimSpace(kind)),
				Scope:   sc,
				Path:    strings.TrimSpace(path),
			}
			if err := f.Add(src); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "source added (%s/%s): %s\n", src.Kind, src.Scope, src.Path)
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "definition kind: agent | skill | instruction | mcp (required)")
	cmd.Flags().StringVar(&path, "path", "", "folder to audit (required; points AT the definitions folder, e.g. .../ND/.opencode/agent)")
	cmd.Flags().StringVar(&harness, "harness", "", "harness (opencode | claude-code | hermes | antigravity); empty = declared/harness-agnostic")
	cmd.Flags().StringVar(&scope, "scope", "declared", "scope: declared | global | project")
	_ = cmd.MarkFlagRequired("kind")
	_ = cmd.MarkFlagRequired("path")
	return cmd
}

func newSourcesListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the declared definition sources",
		RunE: func(c *cobra.Command, args []string) error {
			ps, _, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			f, err := defsource.Load(ps.ConfigDir)
			if err != nil {
				return err
			}
			asJSON, _ := c.Flags().GetBool("json")
			if asJSON {
				return json.NewEncoder(c.OutOrStdout()).Encode(f.Sources)
			}
			if len(f.Sources) == 0 {
				fmt.Fprintln(c.OutOrStdout(), "no sources declared (scout reads NOTHING until you add one)")
				return nil
			}
			t := newTable("HARNESS", "KIND", "SCOPE", "ORIGIN", "PATH")
			for _, s := range f.Sources {
				t.row(s.Harness, string(s.Kind), string(s.Scope), string(s.Origin), s.Path)
			}
			t.render(c.OutOrStdout())
			return nil
		},
	}
}

func newSourcesRemoveCmd() *cobra.Command {
	var kind, path, harness, scope string
	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Stop auditing a source (deletes NOTHING on disk — RN-02/RN-13)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, _, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			f, err := defsource.Load(ps.ConfigDir)
			if err != nil {
				return err
			}
			sc := defsource.Scope(strings.TrimSpace(scope))
			if sc == "" {
				sc = defsource.ScopeDeclared
			}
			removed, err := f.Remove(strings.TrimSpace(harness), defsource.Kind(strings.TrimSpace(kind)), sc, strings.TrimSpace(path))
			if err != nil {
				return err
			}
			if !removed {
				return fmt.Errorf("no source matches (harness=%q kind=%q scope=%q path=%q)", harness, kind, scope, path)
			}
			fmt.Fprintln(c.OutOrStdout(), "source removed (nothing on disk was deleted)")
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "definition kind (required)")
	cmd.Flags().StringVar(&path, "path", "", "source path (required)")
	cmd.Flags().StringVar(&harness, "harness", "", "harness")
	cmd.Flags().StringVar(&scope, "scope", "declared", "scope")
	_ = cmd.MarkFlagRequired("kind")
	_ = cmd.MarkFlagRequired("path")
	return cmd
}

// ---------------------------------------------------------------- definitions

type definitionsOptions struct {
	Type      string // --type agent|skill
	State     string // --state waiting|in use
	Harness   string // --harness
	JSON      bool
	WithPaths bool // --with-paths: --json carries the LOCAL-ONLY path (v1.6 rule)
}

func newDefinitionsCmd() *cobra.Command {
	var opts definitionsOptions
	cmd := &cobra.Command{
		Use:   "definitions",
		Short: "Agent/skill definitions on disk and their state (discovery, v1.18)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			setupColorMode(c, cfg, os.Stdout)
			opts.JSON, _ = c.Flags().GetBool("json")
			opts.WithPaths, _ = c.Flags().GetBool("with-paths")
			return runDefinitions(c.Context(), ps, cfg, opts, c.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&opts.Type, "type", "", "filter by kind (agent|skill)")
	cmd.Flags().StringVar(&opts.State, "state", "", "filter by state (waiting|in use)")
	cmd.Flags().StringVar(&opts.Harness, "harness", "", "filter by harness")
	cmd.Flags().BoolVar(&opts.WithPaths, "with-paths", false, "in --json, include the definition path (LOCAL-ONLY; without the flag the JSON carries no paths — shareable by default)")
	return cmd
}

// definitionRow is one discovered definition with its derived state (the view
// model shared by the table, --json and the status AGENTS/SKILLS sections).
type definitionRow struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Scope   string `json:"scope"`
	Project string `json:"project,omitempty"` // LOCAL-ONLY display label (the status sections group by it)
	// Source is the declared source path the occurrence was found under
	// (LOCAL-ONLY, e.g. "~/.gemini/config/plugins", ".agents/agents",
	// "~/.agents/skills"): the status sections group by it so global plugin
	// definitions and cross-tool/personal ones are DISTINGUISHED (where the
	// definition lives), not lumped under a single "global" line.
	Source    string `json:"-"`
	Certainty string `json:"certainty"`
	State     string `json:"state"`
	Sessions  int    `json:"sessions"`
	Path      string `json:"-"` // LOCAL-ONLY: never in --json without --with-paths
}

// discoverDefinitions scans the declared sources and links them against the
// buffer's sessions, returning the discovered rows (UNFILTERED) + the orphans.
// Shared by `scout definitions` and the AGENTS/SKILLS sections of `scout
// status` (a single discovery logic, not two). No sources → nil rows (not an
// error). The buffer is read for the sessions (workdirs + agent names); without
// a buffer there are no links (everything waits) — honest, never invented.
func discoverDefinitions(ctx context.Context, ps paths.PathSet) ([]definitionRow, []definitions.SessionRef, []store.DefinitionMove, bool, error) {
	srcFile, err := defsource.Load(ps.ConfigDir)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if len(srcFile.Sources) == 0 {
		return nil, nil, nil, false, nil
	}
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		return nil, nil, nil, true, err
	}
	var workDirs []string
	var sessionRefs []definitions.SessionRef
	var moves []store.DefinitionMove
	if fileExists(ps.Buffer) {
		if st, oerr := store.Open(ps.Buffer, store.ModeReadOnly); oerr == nil {
			defer st.Close()
			views, _ := st.LoadAgentViews(ctx)
			locs, _ := st.LoadAgentLocations(ctx)
			// The MOVES are historical (absent+present fingerprint pairs in the
			// persisted store), not from the on-demand scan: load them here.
			moves, _ = st.LoadDefinitionMoves(ctx)
			dirSeen := map[string]bool{}
			for _, v := range views {
				agent := ""
				if v.SampleAttrsJSON != "" {
					if m := store.ParseAttrsJSON(v.SampleAttrsJSON); m != nil {
						agent, _ = m["agent"].(string)
					}
				}
				// The session workdir drives the WORKDIR-AWARE link (a session
				// lights up only the definition under ITS project, never a
				// same-named one in another project) and the project-scope roots.
				workdir := ""
				if loc, ok := locs[v.AgentID]; ok {
					workdir = loc.WorkingDirectory
				}
				sessionRefs = append(sessionRefs, definitions.SessionRef{AgentID: v.AgentID, Harness: v.Harness, Agent: agent, WorkDir: workdir})
				if workdir != "" && !dirSeen[workdir] {
					dirSeen[workdir] = true
					workDirs = append(workDirs, workdir)
				}
			}
		}
	}
	occs, err := (&definitions.Scanner{Key: key, Sources: srcFile.Sources, WorkDirs: workDirs}).Scan()
	if err != nil {
		return nil, nil, nil, true, err
	}
	_, states, orphans := definitions.LinkAndDerive(occs, sessionRefs)
	// State per OCCURRENCE (kind|harness|name|path): the same agent name in two
	// projects is two definitions with two states (the workdir-aware link).
	stateOf := map[string]definitions.State{}
	for _, s := range states {
		stateOf[string(s.Kind)+"|"+s.Harness+"|"+s.Name+"|"+s.Path] = s
	}
	var rows []definitionRow
	for _, o := range occs {
		st := stateOf[string(o.Kind)+"|"+o.Harness+"|"+o.Name+"|"+o.Path]
		rows = append(rows, definitionRow{
			Kind: string(o.Kind), Name: o.Name, Harness: o.Harness, Scope: o.Scope,
			Project: o.Project, Source: o.SourcePath, Certainty: o.Certainty, State: st.Status, Sessions: st.Sessions, Path: o.Path,
		})
	}
	return rows, orphans, moves, true, nil
}

func runDefinitions(ctx context.Context, ps paths.PathSet, cfg config.Config, opts definitionsOptions, out io.Writer) error {
	all, orphans, moves, hasSources, err := discoverDefinitions(ctx, ps)
	if err != nil {
		return err
	}
	if !hasSources {
		fmt.Fprintln(out, "no definition sources declared — add one with `scout sources add --kind agent --path <folder>`")
		return nil
	}
	// Filter.
	var rows []definitionRow
	for _, r := range all {
		if opts.Type != "" && r.Kind != opts.Type {
			continue
		}
		if opts.State != "" && r.State != opts.State {
			continue
		}
		if opts.Harness != "" && r.Harness != opts.Harness {
			continue
		}
		rows = append(rows, r)
	}
	if opts.JSON {
		return renderDefinitionsJSON(out, rows, orphans, moves, opts.WithPaths)
	}
	renderDefinitionsTable(out, rows, orphans, moves)
	return nil
}

// definitionSectionLinesForLive computes the AGENTS/SKILLS section lines for
// --live (v1.18/paso 4b): it reads the occurrences PERSISTED in the buffer (the
// daemon scans them on the reconcile cycle — NO per-cycle filesystem scan, §9.4)
// + the view's sessions, re-derives the states (LinkAndDerive) and returns the
// section lines (nil = nothing to show). Best-effort: any failure yields nil —
// the frame renders without the sections (the state table is the contract).
func definitionSectionLinesForLive(ctx context.Context, ps paths.PathSet, view *StatusView) []string {
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		return nil
	}
	defer st.Close()
	occRows, err := st.LoadDefinitionOccurrences(ctx)
	if err != nil || len(occRows) == 0 {
		return nil
	}
	occs := make([]definitions.Occurrence, 0, len(occRows))
	for _, r := range occRows {
		occs = append(occs, definitions.Occurrence{
			Kind: defsource.Kind(r.Kind), Name: r.Name, Path: r.Path, Harness: r.Harness,
			Scope: r.Scope, Project: r.Project, SourcePath: r.SourcePath, Fingerprint: r.Fingerprint,
			SizeBytes: r.SizeBytes, MtimeMS: r.MtimeMS, Certainty: r.Certainty, ReadStatus: definitions.ReadStatus(r.ReadStatus),
		})
	}
	// The sessions from the view (roots + children): the workdir-aware link.
	var sessions []definitions.SessionRef
	if view != nil {
		var walk func(as []*AgentStatus)
		walk = func(as []*AgentStatus) {
			for _, a := range as {
				sessions = append(sessions, definitions.SessionRef{AgentID: a.AgentID, Harness: a.Harness, Agent: a.Agent, WorkDir: a.WorkDir})
				walk(a.Children)
			}
		}
		walk(view.Agents)
	}
	_, states, orphans := definitions.LinkAndDerive(occs, sessions)
	stateOf := map[string]definitions.State{}
	for _, s := range states {
		stateOf[string(s.Kind)+"|"+s.Harness+"|"+s.Name+"|"+s.Path] = s
	}
	var rows []definitionRow
	for _, o := range occs {
		s := stateOf[string(o.Kind)+"|"+o.Harness+"|"+o.Name+"|"+o.Path]
		rows = append(rows, definitionRow{
			Kind: string(o.Kind), Name: o.Name, Harness: o.Harness, Scope: o.Scope,
			Project: o.Project, Source: o.SourcePath, Certainty: o.Certainty, State: s.Status, Sessions: s.Sessions,
		})
	}
	// The MOVES are historical (persisted absent+present fingerprint pairs).
	moves, _ := st.LoadDefinitionMoves(ctx)
	return definitionSectionLines(rows, orphans, moves)
}

func renderDefinitionsTable(out io.Writer, rows []definitionRow, orphans []definitions.SessionRef, moves []store.DefinitionMove) {
	if len(rows) == 0 {
		fmt.Fprintln(out, "no definitions found in the declared sources")
	} else {
		t := newTable("KIND", "NAME", "HARNESS", "SCOPE", "STATE", "SESSIONS", "CERT", "PATH")
		for _, r := range rows {
			state := r.State
			if r.State == definitions.StatusInUse {
				state = fmt.Sprintf("%s (%d)", r.State, r.Sessions)
			}
			t.row(r.Kind, r.Name, r.Harness, r.Scope, state, fmt.Sprint(r.Sessions), r.Certainty, truncate(r.Path, 44))
		}
		t.render(out)
	}
	// Summary (counts per kind, not conflated).
	var agentsInUse, agentsWaiting, skillsInUse, skillsWaiting int
	for _, r := range rows {
		switch {
		case r.Kind == "agent" && r.State == definitions.StatusInUse:
			agentsInUse++
		case r.Kind == "agent":
			agentsWaiting++
		case r.State == definitions.StatusInUse:
			skillsInUse++
		default:
			skillsWaiting++
		}
	}
	fmt.Fprintf(out, "\n%d agents (%d in use, %d waiting) · %d skills (%d in use, %d waiting)\n",
		agentsInUse+agentsWaiting, agentsInUse, agentsWaiting,
		skillsInUse+skillsWaiting, skillsInUse, skillsWaiting)
	if len(orphans) > 0 {
		fmt.Fprintf(out, "⚠ %d huérfana(s): sessions ran an agent with NO definition on disk (a moved/deleted definition?)\n", len(orphans))
		for _, o := range orphans {
			fmt.Fprintf(out, "  %s: agent %q (session %s)\n", o.Harness, o.Agent, o.AgentID)
		}
	}
	// MOVES (spec §6.1): the same fingerprint at a new path — the definition was
	// MOVED, not deleted+created. Paths are LOCAL-ONLY (this is the local table).
	if len(moves) > 0 {
		fmt.Fprintf(out, "↪ %d move(s): a definition kept its fingerprint at a NEW path\n", len(moves))
		for _, m := range moves {
			fmt.Fprintf(out, "  %s %s: %s → %s\n", m.Kind, m.Name, truncate(m.FromPath, 40), truncate(m.ToPath, 40))
		}
	}
}

// defGroup is one (project, scope, source, harness) group for the compact
// status sections. source is the declared source path (the WHERE: a global
// plugin ~/.gemini/config/plugins is NOT the same place as the cross-tool
// ~/.agents/skills or the project .agents/agents — they must stay distinct so
// the user can track each one).
type defGroup struct {
	project  string
	scope    string
	source   string
	harness  string
	inUse    int
	waiting  int
	sessions int
}

// definitionGroups aggregates the rows of one kind by (project, scope, source,
// harness), in a deterministic order. The status sections show ONE compact line
// per group, named with its real source path (the per-definition detail lives
// in `scout definitions`).
func definitionGroups(rows []definitionRow, kind string) []defGroup {
	byKey := map[string]*defGroup{}
	var order []string
	for _, r := range rows {
		if r.Kind != kind {
			continue
		}
		proj := r.Project
		if proj == "" {
			proj = "global"
		}
		k := proj + "|" + r.Scope + "|" + r.Source + "|" + r.Harness
		g, ok := byKey[k]
		if !ok {
			g = &defGroup{project: proj, scope: r.Scope, source: r.Source, harness: r.Harness}
			byKey[k] = g
			order = append(order, k)
		}
		if r.State == definitions.StatusInUse {
			g.inUse++
			g.sessions += r.Sessions
		} else {
			g.waiting++
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	out := make([]defGroup, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out
}

// defSourceLabel presents the WHERE of a group: the real declared source path
// shortened with ~ for the home (LOCAL table). Declared sources keep the
// "declared" word plus their path; rows without a source (older persisted
// rows) fall back to the historical project[ · scope] label.
func defSourceLabel(g defGroup) string {
	src := strings.TrimSpace(g.source)
	if src == "" {
		if g.scope != "" && g.scope != "global" {
			return g.project + " · " + g.scope
		}
		return g.project
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		src = agentloc.ShortHome(src, home)
	}
	if g.scope == "declared" {
		return g.project + " · declared · " + src
	}
	return g.project + " · " + src
}

func formatDefGroup(g defGroup) string {
	label := defSourceLabel(g)
	var parts []string
	if g.inUse > 0 {
		if g.sessions > 0 {
			parts = append(parts, fmt.Sprintf("%d in use (%d sessions)", g.inUse, g.sessions))
		} else {
			parts = append(parts, fmt.Sprintf("%d in use", g.inUse))
		}
	}
	if g.waiting > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting", g.waiting))
	}
	if len(parts) == 0 {
		return label + " —"
	}
	return label + " — " + strings.Join(parts, ", ")
}

// definitionSectionLines computes the AGENTS/SKILLS summary section lines
// (v1.18): one compact line per source/project group, PLAIN text (the state
// color lives in the SESSIONS table; the sections are a summary and do not break
// the §7 color discipline). Shared by the one-shot `scout status` (writes them)
// and `--live` (budgets them into the frame). Returns nil when there is nothing
// to show (no noise). `moves` are the detected definition MOVES (spec §6.1) —
// the anti-evasion alarm: the same agent fingerprint reappeared at a new path.
func definitionSectionLines(rows []definitionRow, orphans []definitions.SessionRef, moves []store.DefinitionMove) []string {
	agents := definitionGroups(rows, "agent")
	skills := definitionGroups(rows, "skill")
	if len(agents) == 0 && len(skills) == 0 && len(orphans) == 0 && len(moves) == 0 {
		return nil
	}
	var lines []string
	lines = append(lines, "")
	if len(agents) > 0 {
		lines = append(lines, "── AGENTS ──────────────────────────")
		for _, g := range agents {
			lines = append(lines, "  "+formatDefGroup(g))
		}
	}
	if len(skills) > 0 {
		lines = append(lines, "")
		lines = append(lines, "── SKILLS ──────────────────────────")
		for _, g := range skills {
			lines = append(lines, "  "+formatDefGroup(g))
		}
	}
	if len(orphans) > 0 {
		lines = append(lines, "")
		lines = append(lines, fmt.Sprintf("⚠ %d huérfana(s): sessions ran an agent with NO definition on disk (moved/deleted? — see `scout definitions`)", len(orphans)))
	}
	if len(moves) > 0 {
		lines = append(lines, "")
		lines = append(lines, fmt.Sprintf("↪ %d move(s): a definition kept its fingerprint at a NEW path (moved — `scout definitions`)", len(moves)))
	}
	lines = append(lines, "details: `scout definitions`")
	return lines
}

// renderDefinitionSections writes the sections (one-shot `scout status`).
func renderDefinitionSections(out io.Writer, rows []definitionRow, orphans []definitions.SessionRef, moves []store.DefinitionMove) {
	for _, l := range definitionSectionLines(rows, orphans, moves) {
		fmt.Fprintln(out, l)
	}
}

func renderDefinitionsJSON(out io.Writer, rows []definitionRow, orphans []definitions.SessionRef, moves []store.DefinitionMove, withPaths bool) error {
	type jsonRow struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Harness   string `json:"harness"`
		Scope     string `json:"scope"`
		Project   string `json:"project,omitempty"` // LOCAL-ONLY: ONLY with --with-paths (a folder name)
		Certainty string `json:"certainty"`
		State     string `json:"state"`
		Sessions  int    `json:"sessions"`
		Path      string `json:"path,omitempty"` // LOCAL-ONLY: ONLY with --with-paths (v1.6 rule)
	}
	// Empty slices marshal to [] (never null): a stable contract for consumers.
	jr := make([]jsonRow, 0, len(rows))
	for _, r := range rows {
		jr = append(jr, jsonRow{Kind: r.Kind, Name: r.Name, Harness: r.Harness, Scope: r.Scope, Project: r.Project, Certainty: r.Certainty, State: r.State, Sessions: r.Sessions, Path: r.Path})
	}
	type orphanJSON struct {
		Harness string `json:"harness"`
		Agent   string `json:"agent"`
		AgentID string `json:"agent_id"`
	}
	jo := make([]orphanJSON, 0, len(orphans))
	for _, o := range orphans {
		jo = append(jo, orphanJSON{Harness: o.Harness, Agent: o.Agent, AgentID: o.AgentID})
	}
	// MOVES (spec §6.1): from/to paths are LOCAL-ONLY (governed by --with-paths).
	type moveJSON struct {
		Kind     string `json:"kind"`
		Name     string `json:"name"`
		FromPath string `json:"from_path,omitempty"`
		ToPath   string `json:"to_path,omitempty"`
	}
	jm := make([]moveJSON, 0, len(moves))
	for _, m := range moves {
		jm = append(jm, moveJSON{Kind: m.Kind, Name: m.Name, FromPath: m.FromPath, ToPath: m.ToPath})
	}
	// The path AND the project label are LOCAL-ONLY (a folder name): they travel
	// in --json ONLY with --with-paths (the same rule as the status
	// working_directory, v1.6). Without the flag, they are dropped.
	if !withPaths {
		for i := range jr {
			jr[i].Path = ""
			jr[i].Project = ""
		}
		for i := range jm {
			jm[i].FromPath = ""
			jm[i].ToPath = ""
		}
	}
	doc := map[string]any{
		"contract_version": ContractVersion,
		"definitions":      jr,
		"orphans":          jo,
		"moves":            jm,
	}
	return json.NewEncoder(out).Encode(doc)
}
