package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/definitions"
	"github.com/mirlum/scout/internal/store"
)

// TestRenderDefinitionSections: the AGENTS/SKILLS status sections aggregate by
// (project, scope) into ONE compact line each, with the orphan alarm and the
// `scout definitions` pointer. Empty sections are omitted (no noise).
func TestRenderDefinitionSections(t *testing.T) {
	rows := []definitionRow{
		{Kind: "agent", Name: "reviewer", Harness: "opencode", Scope: "declared", Project: "ND", State: definitions.StatusWaiting},
		{Kind: "agent", Name: "architect", Harness: "opencode", Scope: "declared", Project: "ND", State: definitions.StatusWaiting},
		{Kind: "agent", Name: "reviewer", Harness: "opencode", Scope: "project", Project: "managent", State: definitions.StatusInUse, Sessions: 38},
		{Kind: "skill", Name: "python-quality-setup", Harness: "opencode", Scope: "declared", Project: "ND", State: definitions.StatusWaiting},
	}
	orphans := []definitions.SessionRef{{Harness: "opencode", Agent: "ghost", AgentID: "opencode:ses_x"}}

	var sb strings.Builder
	renderDefinitionSections(&sb, rows, orphans, nil)
	out := sb.String()

	for _, want := range []string{
		"── AGENTS ──",
		"── SKILLS ──",
		"ND · declared",
		"2 waiting", // ND's two agents
		"managent · project",
		"1 in use (38 sessions)", // managent's reviewer
		"huérfana",               // the orphan alarm
		"scout definitions",      // the details pointer
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sections missing %q:\n%s", want, out)
		}
	}
	// ND shows 2 waiting (its two agents); the skill section shows ND's skill.
	if !strings.Contains(out, "1 waiting") {
		t.Errorf("skills section should show ND's 1 waiting skill:\n%s", out)
	}
}

func TestRenderDefinitionSectionsEmpty(t *testing.T) {
	// No rows and no orphans → nothing rendered (no empty-section noise).
	var sb strings.Builder
	renderDefinitionSections(&sb, nil, nil, nil)
	if sb.Len() != 0 {
		t.Fatalf("expected no output for empty definitions, got:\n%s", sb.String())
	}
}

// TestDefinitionSectionLinesForLive is the INTEGRATION test of the --live data
// path (v1.18/paso 4b): it persists occurrences in the buffer (as the daemon
// does), builds a view with a session, and verifies definitionSectionLinesForLive
// reads the STORE (no FS scan), links workdir-aware and produces the section
// lines. The managent session (workdir /work/managent) lights up managent's
// reviewer (in use) but NOT ND's (waiting — the workdir-aware link).
func TestDefinitionSectionLinesForLive(t *testing.T) {
	ps := tmpPathSet(t)
	ctx := context.Background()
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	err = st.PersistDefinitionOccurrences(ctx, []store.DefinitionOccurrenceRow{
		{Kind: "agent", Name: "reviewer", Path: "/work/ND/.opencode/agent/reviewer.md", Harness: "opencode", Scope: "declared", Project: "ND", SourcePath: "/work/ND/.opencode/agent", Fingerprint: "f1", Certainty: "media", ReadStatus: "ok", FirstSeen: 1, LastSeen: 1},
		{Kind: "agent", Name: "reviewer", Path: "/work/managent/.opencode/agent/reviewer.md", Harness: "opencode", Scope: "project", Project: "managent", SourcePath: ".opencode/agent", Fingerprint: "f2", Certainty: "alta", ReadStatus: "ok", FirstSeen: 1, LastSeen: 1},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	view := &StatusView{Agents: []*AgentStatus{{
		AgentID: "opencode:ses_x", Harness: "opencode", Agent: "reviewer", WorkDir: "/work/managent",
	}}}
	lines := definitionSectionLinesForLive(ctx, ps, view)
	if len(lines) == 0 {
		t.Fatal("no section lines produced from the persisted occurrences")
	}
	out := strings.Join(lines, "\n")
	if !strings.Contains(out, "── AGENTS ──") {
		t.Errorf("missing the AGENTS header:\n%s", out)
	}
	if !strings.Contains(out, "managent · .opencode/agent") || !strings.Contains(out, "1 in use") {
		t.Errorf("managent should be in use (1 session) and named by its SOURCE:\n%s", out)
	}
	if !strings.Contains(out, "ND · declared · /work/ND/.opencode/agent") || !strings.Contains(out, "1 waiting") {
		t.Errorf("ND should be waiting (no session in ND) and named by its SOURCE:\n%s", out)
	}
}

// TestRenderDefinitionSectionsDistinguishSource: the sections must DIFFERENTIATE
// WHERE each definition lives (v1.19): global plugin definitions
// (~/.gemini/config/plugins), cross-tool skills (~/.agents/skills) and project
// definitions (.agents/agents, .agents/skills) are distinct lines — never lumped
// under a single "global"/"project" line, so every definition stays trackable.
// Declared sources show the "declared" scope plus their path (~ for home).
func TestRenderDefinitionSectionsDistinguishSource(t *testing.T) {
	home, _ := os.UserHomeDir()
	declaredPath := filepath.ToSlash(home) + "/Documents/ND/.opencode/agent"
	rows := []definitionRow{
		{Kind: "agent", Name: "code-reviewer", Harness: "antigravity", Scope: "global", Project: "global", Source: "~/.gemini/config/plugins", State: definitions.StatusWaiting},
		{Kind: "agent", Name: "dondo-code-reviewer", Harness: "antigravity", Scope: "project", Project: "Dondo", Source: ".agents/agents", State: definitions.StatusWaiting},
		{Kind: "agent", Name: "reviewer", Harness: "opencode", Scope: "declared", Project: "ND", Source: declaredPath, State: definitions.StatusWaiting},
		{Kind: "skill", Name: "code-review-kit:code-review", Harness: "antigravity", Scope: "global", Project: "global", Source: "~/.gemini/config/plugins", State: definitions.StatusWaiting},
		{Kind: "skill", Name: "find-skills", Harness: "antigravity", Scope: "global", Project: "global", Source: "~/.agents/skills", State: definitions.StatusWaiting},
		{Kind: "skill", Name: "dondo-code-review", Harness: "antigravity", Scope: "project", Project: "Dondo", Source: ".agents/skills", State: definitions.StatusWaiting},
		// Global definitions of the other harnesses: each source is its OWN
		// line (opencode and claude-code globals are NOT merged with each other
		// nor with the antigravity global sources).
		{Kind: "agent", Name: "global-reviewer", Harness: "opencode", Scope: "global", Project: "global", Source: "~/.config/opencode/agent", State: definitions.StatusWaiting},
		{Kind: "skill", Name: "global-skill", Harness: "opencode", Scope: "global", Project: "global", Source: "~/.config/opencode/skills", State: definitions.StatusWaiting},
		{Kind: "agent", Name: "cc-reviewer", Harness: "claude-code", Scope: "global", Project: "global", Source: "~/.claude/agents", State: definitions.StatusWaiting},
		{Kind: "skill", Name: "cc-skill", Harness: "claude-code", Scope: "global", Project: "global", Source: "~/.claude/skills", State: definitions.StatusWaiting},
	}
	var sb strings.Builder
	renderDefinitionSections(&sb, rows, nil, nil)
	out := sb.String()
	for _, want := range []string{
		"global · ~/.gemini/config/plugins — 1 waiting",
		"global · ~/.agents/skills — 1 waiting",
		"global · ~/.config/opencode/agent — 1 waiting",
		"global · ~/.config/opencode/skills — 1 waiting",
		"global · ~/.claude/agents — 1 waiting",
		"global · ~/.claude/skills — 1 waiting",
		"Dondo · .agents/agents — 1 waiting",
		"Dondo · .agents/skills — 1 waiting",
		"ND · declared · ~/Documents/ND/.opencode/agent — 1 waiting",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sections missing the source-differentiated line %q:\n%s", want, out)
		}
	}
	// Every global source is distinct (2 antigravity skill sources + 1 plugin
	// agent + 2 opencode + 2 claude-code = 7 lines).
	if got := strings.Count(out, "global · "); got != 7 {
		t.Errorf("want 7 distinct global source lines, got %d:\n%s", got, out)
	}
	if strings.Contains(out, "global — 2") {
		t.Errorf("global definitions from different sources were merged:\n%s", out)
	}
}

// TestDefinitionSectionLinesMoves: the MOVES alarm (spec §6.1) rides the
// status sections — the same fingerprint at a new path = a MOVE (the
// anti-evasion signal), shown as a compact count line.
func TestDefinitionSectionLinesMoves(t *testing.T) {
	rows := []definitionRow{{Kind: "agent", Name: "reviewer", Harness: "opencode", Scope: "project", Project: "managent", State: definitions.StatusInUse, Sessions: 1}}
	moves := []store.DefinitionMove{{Kind: "agent", Name: "reviewer", FromPath: "/old/reviewer.md", ToPath: "/new/reviewer.md"}}
	var sb strings.Builder
	renderDefinitionSections(&sb, rows, nil, moves)
	out := sb.String()
	if !strings.Contains(out, "move(s)") {
		t.Errorf("the move alarm is missing:\n%s", out)
	}
	// The section shows the COUNT (compact); the paths live in `scout definitions`.
	if strings.Contains(out, "/new/reviewer.md") {
		t.Errorf("the section must stay compact (no paths):\n%s", out)
	}
}

// TestRenderDefinitionsTableMoves: the `scout definitions` table lists the moves
// WITH their paths (the local table may show them — the user's own disk).
func TestRenderDefinitionsTableMoves(t *testing.T) {
	moves := []store.DefinitionMove{{Kind: "agent", Name: "reviewer", FromPath: "/old/reviewer.md", ToPath: "/new/reviewer.md"}}
	var sb strings.Builder
	renderDefinitionsTable(&sb, nil, nil, moves)
	out := sb.String()
	if !strings.Contains(out, "move(s)") || !strings.Contains(out, "/old/reviewer.md") || !strings.Contains(out, "/new/reviewer.md") {
		t.Errorf("the definitions table must list the moves with paths:\n%s", out)
	}
}

func TestDefinitionGroupsDeterministic(t *testing.T) {
	rows := []definitionRow{
		{Kind: "agent", Project: "zeta", Scope: "project", State: definitions.StatusWaiting},
		{Kind: "agent", Project: "alpha", Scope: "project", State: definitions.StatusInUse, Sessions: 2},
		{Kind: "agent", Project: "alpha", Scope: "project", State: definitions.StatusWaiting},
	}
	g := definitionGroups(rows, "agent")
	if len(g) != 2 {
		t.Fatalf("groups = %d, want 2 (alpha, zeta)", len(g))
	}
	if g[0].project != "alpha" || g[1].project != "zeta" {
		t.Errorf("order = %q,%q, want alpha,zeta (deterministic)", g[0].project, g[1].project)
	}
	if g[0].inUse != 1 || g[0].waiting != 1 || g[0].sessions != 2 {
		t.Errorf("alpha group = %+v, want 1 in use (2 sessions) + 1 waiting", g[0])
	}
}
