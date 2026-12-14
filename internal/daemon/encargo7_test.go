// Encargo 7 — test de regresión del conteo de agentes: contar agentes antes y
// después de REINICIAR el daemon con el MISMO árbol — la cifra NO cambia y
// los agent_ids son EXACTAMENTE los mismos (identidad v1: una sesión, una
// fila; sin filas nuevas ni re-key en cada arranque).
package daemon

import (
	"runtime"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
)

func idsAgentsDelBuffer(t *testing.T, ps paths.PathSet) (total, raices int, ids map[string]bool) {
	t.Helper()
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents WHERE parent_agent_id IS NULL`).Scan(&raices); err != nil {
		t.Fatal(err)
	}
	rows, err := st.DB().Query(`SELECT agent_id FROM agents`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids = map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return total, raices, ids
}

func TestEncargo7ConteoEstableTrasReinicioDaemon(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()

	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("primer arranque: %v", err)
	}
	total1, raices1, ids1 := idsAgentsDelBuffer(t, ps)
	if total1 == 0 {
		t.Fatal("primer ciclo sin agentes (fixture no escaneado)")
	}

	// REINICIO del daemon sobre el MISMO árbol: el conteo NO cambia.
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("segundo arranque (reinicio): %v", err)
	}
	total2, raices2, ids2 := idsAgentsDelBuffer(t, ps)
	if total2 != total1 {
		t.Fatalf("agentes tras reinicio = %d, want %d (el mismo árbol NO crea filas nuevas)", total2, total1)
	}
	if raices2 != raices1 {
		t.Fatalf("raíces tras reinicio = %d, want %d (cabecera == tabla, Encargo 7)", raices2, raices1)
	}
	for id := range ids1 {
		if !ids2[id] {
			t.Fatalf("agent_id %q desapareció en el reinicio (identidad v1: el id es estable)", id)
		}
	}
	if len(ids2) != len(ids1) {
		t.Fatalf("agent_ids tras reinicio = %d, want %d", len(ids2), len(ids1))
	}
	// Contrato de identidad v1 (I1): composición 'harness:<id-nativo>' —
	// EXACTAMENTE un ':' por id (nada derivado de ruta en el medio).
	for id := range ids2 {
		if strings.Count(id, ":") != 1 {
			t.Fatalf("agent_id %q viola la composición v1 harness:<id-nativo> (I1)", id)
		}
	}
}
