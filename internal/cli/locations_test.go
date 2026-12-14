package cli

// status y export con la ubicación del agente (v1.6, punto 3):
//   - tabla: AGENTE = nombre legible ('<carpeta> <id corto>'), UBICACIÓN
//     reemplaza a la críptica RAÍZ-hash (ruta con ~ para el home);
//   - --json: display_name SIEMPRE; working_directory SOLO con
//     --with-paths (un JSON compartido no filtra rutas por accidente);
//   - export: respeta paths.path_policy (hash/basename/clear).

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/agentloc"
	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
)

// writeBufferConLocation: buffer con UN agente + SU fila de agent_locations.
func writeBufferConLocation(t *testing.T, agentID, dir string) (paths.PathSet, string) {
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

func TestStatusTablaNombreLegibleYUbicacion(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := filepath.ToSlash(home) + "/proyectos/mi-proyecto"
	agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a"
	ps, _ := writeBufferConLocation(t, agentID, dir)

	_, view, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	wantDisplay := "mi-proyecto " + agentloc.ShortSessionID(agentID)
	if len(view.Agents) == 0 {
		t.Fatal("status sin agentes")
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
	// La tabla LOCAL muestra el nombre legible y la ruta con ~ para el home.
	if !strings.Contains(out, wantDisplay) {
		t.Errorf("tabla sin el nombre legible %q:\n%s", wantDisplay, out)
	}
	if !strings.Contains(out, "UBICACIÓN") {
		t.Errorf("tabla sin la columna UBICACIÓN (reemplazo de RAÍZ-hash, v1.6):\n%s", out)
	}
	if !strings.Contains(out, "~/proyectos/mi-proyecto") {
		t.Errorf("tabla sin la ruta con ~ para el home:\n%s", out)
	}
	if strings.Contains(out, "RAÍZ") {
		t.Errorf("tabla aún con la columna RAÍZ (v1.6: reemplazada por UBICACIÓN):\n%s", out)
	}
}

func TestStatusAgenteSinLocationFallback(t *testing.T) {
	// Sin agent_locations aún (buffer viejo / agente nuevo): fallback honesto
	// al id nativo y "(desconocida)" — nunca una ruta reconstruida (R5).
	ps := tmpPathSet(t)
	now := time.Now().UnixMilli()
	agentID := "opencode:opencode.db:ses_sinloc12345"
	writeBuffer(t, ps, []store.AgentRow{agentRow(agentID, "opencode", "", now)},
		[]model.Sample{sampleOf(agentID, now, model.EstadoOK, "actividad_reciente", 100, nil)})
	_, view, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{})
	if len(view.Agents) == 0 {
		t.Fatal("status sin agentes")
	}
	if !strings.Contains(out, "(desconocida)") {
		t.Errorf("sin ubicación conocida la tabla debe decir (desconocida) (R5):\n%s", out)
	}
	if !strings.Contains(out, "ses_sinloc12345") {
		t.Errorf("fallback al id nativo ausente:\n%s", out)
	}
}

func TestStatusJSONSinRutasPorDefectoYConWithPaths(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := filepath.ToSlash(home) + "/proyectos/mi-proyecto"
	agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a"
	ps, _ := writeBufferConLocation(t, agentID, dir)

	// Default: display_name sí; working_directory NO (compartible).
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
	ps, _ := writeBufferConLocation(t, agentID, dir)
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
			recs := []string{}
			for _, r := range strings.Split(out, "\n") {
				if strings.TrimSpace(r) != "" {
					recs = append(recs, r)
				}
			}
			var agentRec map[string]any
			for _, r := range recs {
				var m map[string]any
				if err := json.Unmarshal([]byte(r), &m); err != nil {
					t.Fatalf("línea no JSON: %v", err)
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
					t.Errorf("policy %s: export lleva working_directory (debe omitirse, §6.2)", c.policy)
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
			if c.wantAdver != strings.Contains(errw, "ADVERTENCIA") {
				t.Errorf("policy %s: advertencia de privacidad = %v, want %v", c.policy, strings.Contains(errw, "ADVERTENCIA"), c.wantAdver)
			}
		})
	}
}

func TestExportCSVPathPolicy(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := filepath.ToSlash(home) + "/proyectos/mi-proyecto"
	agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a"
	ps, _ := writeBufferConLocation(t, agentID, dir)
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
