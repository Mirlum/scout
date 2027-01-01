// Encargo 7 — test de aceptación: el número de raíces de la cabecera ==
// filas raíz de la tabla, contra un fixture que reproduce el árbol REAL del
// host (12 raíces + 78 hijas, con las familias que el propietario leyó como
// duplicadas: 3 sesiones Terapp en la MISMA carpeta —'Terapp 15gxl' incluida—
// y 7 filas test-agents con la misma ubicación e ids que difieren en 1
// carácter). La identidad v1 (harness:<id-nativo>) garantiza una fila por
// sesión nativa: ni la tabla ni el inventario pueden duplicar.
package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/store"
)

func TestTask7HeaderMatchesRootRowsInRealTree(t *testing.T) {
	now := time.Now().UnixMilli()
	ps := tmpPathSet(t)

	// Raíces del buffer real (diagnóstico del Encargo 7) con SU ubicación.
	roots := []struct{ id, dir string }{
		{"opencode:ses_ec7c4bdb8ffeSso5B3edx15gxl", "C:/Users/Casa/Documents/Terapp"},
		{"opencode:ses_0e2e0f750ffezIrtlSlMIBeGVy", "C:/Users/Casa/Documents/Terapp"},
		{"opencode:ses_e32e6bc81ffez5HVTwJBMtLS51", "C:/Users/Casa/Documents/Terapp"},
		{"opencode:ses_df7f6c963ffep99iUQtlQgUBFK", "C:/Users/Casa/Documents/test-agents"},
		{"opencode:ses_dbfe63755ffeLbQHtfB3f5Fi3a", "C:/Users/Casa/Documents/managent"},
		{"opencode:ses_df5a464eaffe4BfZBPHA3v55Zi", "C:/Users/Casa/Documents/managent"},
		{"opencode:ses_dde415d6cffemfm1RzjxQ2KOpp", "C:/Users/Casa/Documents/managent"},
		{"opencode:ses_e17809505ffeCuxRJ29vnXU2q6", "C:/Users/Casa/Documents/AGENCY"},
		{"opencode:ses_fe3e46036ffeB3XWjoXseQLuXc", "C:/Users/Casa/Documents/pilates"},
		{"opencode:ses_e364c1368ffeDkM74tSlL5tQhd", "C:/Users/Casa/Documents/Famigent"},
		{"opencode:ses_e3e50dfbeffeLbZPCha7exubGT", "C:/Users/Casa/Documents/Famigent"},
		{"opencode:ses_2bd0f7509ffe28oZuwPX77KZ9L", "C:/Users/Casa/Documents/Dondo"},
	}
	// Distribución de hijas del árbol real: gUBFK 5 (test-agents, ids que
	// difieren en 1 carácter), dbfe 66, df5a 7 → 78 hijas.
	childrenByRoot := map[string][]string{
		"opencode:ses_df7f6c963ffep99iUQtlQgUBFK": {
			"opencode:ses_df7f2a28cffeYWSaj7oHcTe6SM",
			"opencode:ses_df7f2a28dffeQGw0kQ8k18uNCj",
			"opencode:ses_df7efc6ffffeKt5CEgDqrF9MFL",
			"opencode:ses_df7ee6040ffeJkE57k8EEPxShb",
			"opencode:ses_df7f37096ffe0ZLtOp8nxbIXyn",
		},
	}
	remainder := 78 - 5
	childrenByRoot["opencode:ses_dbfe63755ffeLbQHtfB3f5Fi3a"] = childIDs("ses_db", 66, 0)
	childrenByRoot["opencode:ses_df5a464eaffe4BfZBPHA3v55Zi"] = childIDs("ses_df", remainder, 100)

	var agents []store.AgentRow
	var samples []model.Sample
	var locations []store.AgentLocationRow
	for _, r := range roots {
		agents = append(agents, agentRow(r.id, "opencode", "", now))
		samples = append(samples, sampleOf(r.id, now, model.EstadoOK, "actividad_reciente", 10, nil))
		locations = append(locations, store.AgentLocationRow{
			AgentID: r.id, WorkingDirectory: r.dir, Host: "host-x",
			DisplayName: baseFrom(r.dir) + " " + r.id[len(r.id)-5:], UpdatedAt: now,
		})
	}
	for root, children := range childrenByRoot {
		dir := dirFrom(root, roots)
		for _, h := range children {
			agents = append(agents, agentRow(h, "opencode", root, now))
			samples = append(samples, sampleOf(h, now, model.EstadoOK, "actividad_reciente", 5, nil))
			locations = append(locations, store.AgentLocationRow{
				AgentID: h, WorkingDirectory: dir, Host: "host-x",
				DisplayName: baseFrom(dir) + " " + h[len(h)-5:], UpdatedAt: now,
			})
		}
	}

	st := writeBuffer(t, ps, agents, samples)
	if err := st.PersistCycle(context.Background(), nil, nil, nil, nil, nil, nil, locations...); err != nil {
		t.Fatalf("persist locations: %v", err)
	}

	exit, view, out, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{All: true})
	if exit != 0 && exit != 3 {
		t.Fatalf("exit=%d", exit)
	}
	if view.Summary.Agents != 12 {
		t.Fatalf("cabecera = %d raíces, want 12 (árbol real del host)", view.Summary.Agents)
	}

	// Filas raíz de la TABLA: celdas SESIÓN sin sangría "└─" (la columna
	// AGENTE se renombró SESIÓN en el Encargo 8, req 4).
	rootRows := 0
	for _, line := range strings.Split(out, "\n") {
		cell := agentColumn(line)
		if cell == "" || strings.HasPrefix(cell, "SESSION") || strings.HasPrefix(cell, "-----") {
			continue
		}
		if !strings.HasPrefix(cell, "└─") {
			rootRows++
		}
	}
	if rootRows != view.Summary.Agents {
		t.Fatalf("filas raíz de la tabla = %d, cabecera = %d — la cuenta de la cabecera y la tabla DESACUERAN (caso 12 vs 13 del propietario)", rootRows, view.Summary.Agents)
	}

	// 'Terapp - 15gxl' existe UNA vez: una sesión nativa, una fila (identidad
	// v1). v1.17: la etiqueta humana es "<proyecto> - <id>" (sin agente en
	// este fixture, que no trae attrs de agente).
	if n := strings.Count(out, "Terapp - 15gxl"); n != 1 {
		t.Fatalf("'Terapp - 15gxl' aparece %d veces en la tabla, want 1 (una sesión una fila)", n)
	}
	// Y ninguna fila se repite (ids únicos entre las filas dibujadas).
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		cell := agentColumn(line)
		if cell == "" || strings.HasPrefix(cell, "SESSION") || strings.HasPrefix(cell, "-----") {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(cell, "└─"))
		if seen[name] {
			t.Fatalf("fila duplicada en la tabla: %q", name)
		}
		seen[name] = true
	}
}

// idsHijas genera n ids nativos de hijas con el prefijo dado (determinista;
// desde el desplazamiento start para que los ids cortos no colisionen).
func childIDs(prefix string, n, start int) []string {
	out := make([]string, 0, n)
	for i := start; i < start+n; i++ {
		out = append(out, fmt.Sprintf("opencode:%s%06dffeXxxxxx%05d", prefix, i, i))
	}
	return out
}

func baseFrom(dir string) string {
	i := strings.LastIndexByte(dir, '/')
	if i < 0 {
		return dir
	}
	return dir[i+1:]
}

func dirFrom(root string, roots []struct{ id, dir string }) string {
	for _, r := range roots {
		if r.id == root {
			return r.dir
		}
	}
	return ""
}

// columnaAgente extrae la celda SESIÓN de una línea renderizada de la tabla:
// la primera columna va antes de los dos espacios del separador (writeRow
// alinea a izquierda con relleno y separa columnas con "  ").
func agentColumn(line string) string {
	line = strings.TrimRight(line, " ")
	if line == "" || strings.HasPrefix(line, "scout status") || strings.HasSuffix(line, "—") {
		return ""
	}
	// La primera columna termina en el doble espacio que separa de STATE
	// (la columna HARNESS ya no existe: el harness es la fila padre del árbol).
	i := strings.Index(line, "  ")
	if i < 0 {
		return ""
	}
	return strings.TrimRight(line[:i], " ")
}
