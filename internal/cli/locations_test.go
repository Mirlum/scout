package cli

// status and export with the agent location (v1.6, point 3):
//   - table: AGENT = readable name ('<carpeta> <id corto>'), LOCATION
//     replaces the cryptic RAÃZ-hash (~ path for home);
//   - --json: display_name ALWAYS; working_directory ONLY with
//     --with-paths (a shared JSON does not leak paths by accident);
//   - export: respects paths.path_policy (hash/basename/clear).

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

// writeBufferConLocation: buffer con UN agente + SU fila de agent_locations.
func writeBufferWithLocation(t *testing.T, agentID, dir string) (paths.PathSet, string) {
	t.Helper()
	ps := tmpPathSet(t)
	now := time.Now().UnixMilli()
	st := writeBuffer(t, ps, []store.AgentRow{agentRow(agentID, "opencode", "", now)},
		[]model.Sample{sampleOf(agentID, now, model.EstadoOK, "actividad_reciente", 100, nil)})
	if err := st.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		store.AgentLocationRow{
			AgentID:          agentID,
			WorkingDirectory: dir,
			Host:             "host-test",
			DisplayName:      agentloc.Display(dir, agentID),
			UpdatedAt:        now,
		}); err != nil {
		t.Fatalf("persist agent_location: %v", err)
	}
	return ps, dir
}

func TestStatusTableReadableNameAndLocation(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := filepath.ToSlash(home) + "/proyectos/mi-proyecto"
	agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a"
	ps, _ := writeBufferWithLocation(t, agentID, dir)

	_, view, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	wantDisplay := "mi-proyecto " + agentloc.ShortSessionID(agentID)
	if len(view.Agents) == 0 {
		t.Fatal("status without agents")
	}
	a := view.Agents[0]
	if a.DisplayName != wantDisplay {
		t.Errorf("display_name = %q, want %q", a.DisplayName, wantDisplay)
	}
	if a.WorkDir != dir {
		t.Errorf("workdir interno = %q, want %q", a.WorkDir, dir)
	}
	if a.WorkingDirectory != "" {
		t.Errorf("WorkingDirectory (JSON) poblado sin --with-paths: %q (v1.6: el JSON no lleva rutas por defecto)", a.WorkingDirectory)
	}
	// La tabla LOCAL muestra la etiqueta humana v1.17 â€” este fixture no trae
	// agente: "<proyecto> - <id-corto>" â€” y la ruta con ~ para el home. El
	// display_name canÃ³nico del view/json (wantDisplay) NO cambia.
	wantLabel := agentloc.SessionLabel(dir, agentID, "")
	if !strings.Contains(out, wantLabel) {
		t.Errorf("table missing the v1.17 label %q:\n%s", wantLabel, out)
	}
	if !strings.Contains(out, "LOCATION") {
		t.Errorf("table missing the LOCATION column (replacement for RAÃZ-hash, v1.6):\n%s", out)
	}
	if !strings.Contains(out, "~/proyectos/mi-proyecto") {
		t.Errorf("table missing the ~ path for home:\n%s", out)
	}
	if strings.Contains(out, "RAÃZ") {
		t.Errorf("table still has the RAÃZ column (v1.6: replaced by LOCATION):\n%s", out)
	}
}

// TestStatusSessionTitleLocalOnly (v1.7/v1.20): a real session title from
// agent_locations.title stays LOCAL-ONLY (never reaches --json; content-derived
// text) and is only a FALLBACK label when no project is known — with a known
// project the table follows the opencode convention
// "<project> · <agent> - <short-id>" (a long title never hides the short id).
// display_name keeps its canonical "<folder> <short-id>" form.
func TestStatusSessionTitleLocalOnly(t *testing.T) {
	dir := "C:/Users/demo/SyntheticProject"
	agentID := "antigravity:aaaa1111-2222-3333-4444-555566667777"
	ps := tmpPathSet(t)
	now := time.Now().UnixMilli()
	st := writeBuffer(t, ps, []store.AgentRow{agentRow(agentID, "antigravity", "", now)},
		[]model.Sample{sampleOf(agentID, now, model.EstadoOK, "actividad_reciente", 100, nil)})
	if err := st.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		store.AgentLocationRow{
			AgentID:          agentID,
			WorkingDirectory: dir,
			Host:             "host-test",
			DisplayName:      agentloc.Display(dir, agentID),
			Title:            "Refactoring Main Menu Messaging",
			UpdatedAt:        now,
		}); err != nil {
		t.Fatalf("persist agent_location: %v", err)
	}
	_, view, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if len(view.Agents) == 0 {
		t.Fatal("status without agents")
	}
	a := view.Agents[0]
	if a.Title != "Refactoring Main Menu Messaging" {
		t.Fatalf("internal title = %q", a.Title)
	}
	if !strings.Contains(out, "SyntheticProject - 67777") {
		t.Errorf("table missing the opencode-style project label SyntheticProject - 67777:\n%s", out)
	}
	if strings.Contains(out, "Refactoring Main Menu Messagi") {
		t.Errorf("table shows the long title instead of project · agent - short-id:\n%s", out)
	}
	if got := rowLabel(a, 28); got != "SyntheticProject - 67777" {
		t.Errorf("rowLabel = %q, want %q", got, "SyntheticProject - 67777")
	}
	if a.DisplayName != agentloc.Display(dir, agentID) {
		t.Errorf("display_name = %q, want canonical %q", a.DisplayName, agentloc.Display(dir, agentID))
	}

	_, _, jsonOut, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true, WithPaths: true})
	if strings.Contains(jsonOut, "Refactoring Main Menu Messaging") {
		t.Errorf("session title leaked into --json (must stay LOCAL-ONLY):\n%s", jsonOut)
	}
	if strings.Contains(jsonOut, `"title"`) {
		t.Errorf("--json carries a title key (must stay LOCAL-ONLY):\n%s", jsonOut)
	}
}

// TestStatusSubagentLabelLocalOnly (v1.8/v1.19): a verified Antigravity
// subagent display name (agent_locations.subagent, LOCAL-ONLY) becomes the
// agent token of the table label following the owner convention
// "<session> · <subagent> - <short-id>" (the session token is the real title
// when present, else the project folder). It NEVER reaches --json (no key,
// no value); display_name keeps its canonical form.
func TestStatusSubagentLabelLocalOnly(t *testing.T) {
	dir := "C:/Users/demo/pilates"
	agentID := "antigravity:e49efef9-dadd-454a-94dc-1e1876ce63b7"
	ps := tmpPathSet(t)
	now := time.Now().UnixMilli()
	st := writeBuffer(t, ps, []store.AgentRow{agentRow(agentID, "antigravity", "", now)},
		[]model.Sample{sampleOf(agentID, now, model.EstadoOK, "actividad_reciente", 100, nil)})
	if err := st.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil,
		store.AgentLocationRow{
			AgentID:          agentID,
			WorkingDirectory: dir,
			Host:             "host-test",
			DisplayName:      agentloc.Display(dir, agentID),
			Subagent:         "Contact Page UI Designer",
			UpdatedAt:        now,
		}); err != nil {
		t.Fatalf("persist agent_location: %v", err)
	}
	_, view, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if len(view.Agents) == 0 {
		t.Fatal("status without agents")
	}
	a := view.Agents[0]
	if a.Subagent != "Contact Page UI Designer" {
		t.Fatalf("internal subagent = %q", a.Subagent)
	}
	wantLabel := "pilates · Contact Page UI Designer - e63b7"
	if got := rowLabel(a, 28); got != wantLabel {
		t.Errorf("rowLabel = %q, want %q", got, wantLabel)
	}
	// The table truncates the session cell (30 runes, LAYOUT): the label
	// must appear truncated but with the convention intact (session first,
	// "·", subagent name).
	if !strings.Contains(out, "pilates · Contact Page UI Des") {
		t.Errorf("table missing the subagent label %q:\n%s", wantLabel, out)
	}
	if a.DisplayName != agentloc.Display(dir, agentID) {
		t.Errorf("display_name = %q, want canonical %q", a.DisplayName, agentloc.Display(dir, agentID))
	}

	_, _, jsonOut, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true, WithPaths: true})
	if strings.Contains(jsonOut, "Contact Page UI Designer") {
		t.Errorf("subagent name leaked into --json (must stay LOCAL-ONLY):\n%s", jsonOut)
	}
	if strings.Contains(jsonOut, `"subagent"`) {
		t.Errorf("--json carries a subagent key (must stay LOCAL-ONLY):\n%s", jsonOut)
	}
}

func TestStatusAgentWithoutLocationFallback(t *testing.T) {
	// No agent_locations yet (old buffer / new agent): honest fallback
	// to the native id and "(unknown)" â€” never a reconstructed path (R5).
	ps := tmpPathSet(t)
	now := time.Now().UnixMilli()
	agentID := "opencode:opencode.db:ses_sinloc12345"
	writeBuffer(t, ps, []store.AgentRow{agentRow(agentID, "opencode", "", now)},
		[]model.Sample{sampleOf(agentID, now, model.EstadoOK, "actividad_reciente", 100, nil)})
	_, view, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if len(view.Agents) == 0 {
		t.Fatal("status without agents")
	}
	if !strings.Contains(out, "(unknown)") {
		t.Errorf("without a known location the table must say (unknown) (R5):\n%s", out)
	}
	if !strings.Contains(out, "ses_sinloc12345") {
		t.Errorf("fallback to the native id missing:\n%s", out)
	}
}

func TestStatusJSONNoPathsByDefaultAndWithPaths(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := filepath.ToSlash(home) + "/proyectos/mi-proyecto"
	agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a"
	ps, _ := writeBufferWithLocation(t, agentID, dir)

	// Default: display_name yes; working_directory NO (shareable).
	_, _, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true})
	var v StatusView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("status --json no parsea: %v\n%s", err, out)
	}
	if len(v.Agents) == 0 || v.Agents[0].DisplayName == "" {
		t.Errorf("status --json sin display_name (v1.6: siempre presente):\n%s", out)
	}
	if strings.Contains(out, "working_directory") {
		t.Errorf("status --json por defecto lleva working_directory (v1.6: solo con --with-paths):\n%s", out)
	}

	// Con --with-paths: la ruta viaja.
	_, _, out, _ = runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true, WithPaths: true})
	v = StatusView{}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("status --json --with-paths no parsea: %v", err)
	}
	if len(v.Agents) == 0 || v.Agents[0].WorkingDirectory != dir {
		t.Errorf("status --json --with-paths sin working_directory=%q:\n%s", dir, out)
	}
}

// ---------------------------------------------------------------- export

func runExportCaptured(t *testing.T, ps paths.PathSet, cfg config.Config, opts ExportOptions) (string, string) {
	t.Helper()
	var out, errw bytes.Buffer
	if err := runExport(context.Background(), ps, cfg, opts, &out, &errw); err != nil {
		t.Fatalf("export: %v", err)
	}
	return out.String(), errw.String()
}

func TestExportPathPolicy(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := filepath.ToSlash(home) + "/proyectos/mi-proyecto"
	agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a"
	ps, _ := writeBufferWithLocation(t, agentID, dir)
	wantDisplay := "mi-proyecto " + agentloc.ShortSessionID(agentID)

	cases := []struct {
		policy    string
		wantWD    string
		wantDN    bool
		wantAdver bool
	}{
		{"hash", "", false, false}, // default: como hoy, sin rutas ni nombres
		{"basename", "mi-proyecto", true, false},
		{"clear", dir, true, true},
	}
	for _, c := range cases {
		t.Run(c.policy, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Paths.PathPolicy = c.policy
			out, errw := runExportCaptured(t, ps, cfg, ExportOptions{Format: "jsonl"})
			records := []string{}
			for _, r := range strings.Split(out, "\n") {
				if strings.TrimSpace(r) != "" {
					records = append(records, r)
				}
			}
			var agentRec map[string]any
			for _, r := range records {
				var m map[string]any
				if err := json.Unmarshal([]byte(r), &m); err != nil {
					t.Fatalf("line is not JSON: %v", err)
				}
				if m["kind"] == "agent" {
					agentRec = m
					break
				}
			}
			if agentRec == nil {
				t.Fatalf("sin registro kind=agent en el export:\n%s", out)
			}
			if c.wantWD == "" {
				if _, ok := agentRec["working_directory"]; ok {
					t.Errorf("policy %s: export lleva working_directory (debe omitirse, Â§6.2)", c.policy)
				}
			} else if agentRec["working_directory"] != c.wantWD {
				t.Errorf("policy %s: working_directory = %v, want %q", c.policy, agentRec["working_directory"], c.wantWD)
			}
			if c.wantDN {
				if agentRec["display_name"] != wantDisplay {
					t.Errorf("policy %s: display_name = %v, want %q", c.policy, agentRec["display_name"], wantDisplay)
				}
			} else if _, ok := agentRec["display_name"]; ok {
				t.Errorf("policy %s: export lleva display_name (debe omitirse)", c.policy)
			}
			if c.wantAdver != strings.Contains(errw, "PRIVACY WARNING") {
				t.Errorf("policy %s: advertencia de privacidad = %v, want %v", c.policy, strings.Contains(errw, "PRIVACY WARNING"), c.wantAdver)
			}
		})
	}
}

func TestExportCSVPathPolicy(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := filepath.ToSlash(home) + "/proyectos/mi-proyecto"
	agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a"
	ps, _ := writeBufferWithLocation(t, agentID, dir)
	cfg := config.Defaults()
	cfg.Paths.PathPolicy = "basename"
	out, _ := runExportCaptured(t, ps, cfg, ExportOptions{Format: "csv"})
	if !strings.Contains(out, "working_directory") || !strings.Contains(out, "display_name") {
		t.Errorf("CSV sin las columnas nuevas (v1.6):\n%s", out)
	}
	if !strings.Contains(out, "mi-proyecto") {
		t.Errorf("CSV sin el basename con policy=basename:\n%s", out)
	}
}
