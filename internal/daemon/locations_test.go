package daemon

// agent_locations (§5 v1.6, punto 3): tests de extremo a extremo por harness.
// La ruta en claro (opencode: session_v2.directory O1; claude-code: cwd del
// JSONL H3) debe aterrizar SOLO en agent_locations (LOCAL-ONLY): jamás en
// samples/attrs/outbox (eso lo fija el canario §9.2) y jamás reconstruida
// desde un slug (R5/H4 — la ruta de aquí viene VERBATIM de la fuente).

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/agentloc"
	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/store"
)

// TestAgentLocationsOpencodeFixture: fixture REAL del host (bd-viva 2.4.3,
// O5) → un ciclo del pipeline → agent_locations con session_v2.directory
// (forward-slashes, O1), host de meta y display_name '<carpeta> <id corto>'.
func TestAgentLocationsOpencodeFixture(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	locs, err := st.LoadAgentLocations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(locs) == 0 {
		t.Fatal("agent_locations vacío tras un ciclo con fixture opencode (v1.6)")
	}
	hostID, err := st.GetMeta("host_id")
	if err != nil {
		t.Fatalf("meta.host_id ausente (v1.6: el arranque lo deja en meta): %v", err)
	}
	// El fixture usa "C:/Users/<REDACTADO>/project-alpha" (O5): forward-slashes.
	var conDir int
	for id, loc := range locs {
		if loc.Host != hostID {
			t.Errorf("fila %s: host %q, want meta.host_id %q", id, loc.Host, hostID)
		}
		if !strings.Contains(loc.WorkingDirectory, "project-alpha") {
			t.Errorf("fila %s: working_directory %q sin el dir del fixture (O5)", id, loc.WorkingDirectory)
			continue
		}
		conDir++
		if strings.Contains(loc.WorkingDirectory, "\\") {
			t.Errorf("fila %s: working_directory %q con backslash (O1: forward-slashes tal cual la fuente)", id, loc.WorkingDirectory)
		}
		if !strings.HasPrefix(loc.DisplayName, "project-alpha ") {
			t.Errorf("display_name %q sin la forma '<carpeta> <id corto>' (v1.6)", loc.DisplayName)
		}
		sid := agentloc.ShortSessionID(id)
		if !strings.HasSuffix(loc.DisplayName, sid) {
			t.Errorf("display_name %q no termina en el id corto %q de %s", loc.DisplayName, sid, id)
		}
	}
	if conDir == 0 {
		t.Fatal("ninguna fila con el directory del fixture (wiring de agent_locations roto)")
	}
	// La ruta en claro NO está en samples/attrs/outbox (el canario §9.2 barre
	// esto a fondo; aquí, aserción rápida del wiring del pipeline).
	rows, err := st.DB().Query(`SELECT COALESCE(attrs, '') FROM samples`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var attrs string
		if err := rows.Scan(&attrs); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(attrs, "project-alpha") {
			t.Fatalf("ruta del proyecto en attrs de samples (v1.6: SOLO agent_locations): %q", attrs)
		}
	}
}

// TestAgentLocationsJSONLFixture: fixture DOCUMENTAL de claude-code (ORD:
// schema_unverified hasta captura real) — el cwd de las líneas (H3) debe
// aterrizar en agent_locations y en NINGÚN otro sitio del buffer.
func TestAgentLocationsJSONLFixture(t *testing.T) {
	home := t.TempDir()
	slugDir := filepath.Join(home, ".claude", "projects", "proyecto-demo")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc", "base", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("fixture documental ausente: %v", err)
	}
	dst := filepath.Join(slugDir, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	locs, err := st.LoadAgentLocations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// cwd del fixture (H3): /home/dev/CLIENTES/proyecto-demo.
	const cwdDemo = "/home/dev/CLIENTES/proyecto-demo"
	var found bool
	for id, loc := range locs {
		if !strings.HasPrefix(id, "claude-code:") {
			continue
		}
		if loc.WorkingDirectory != cwdDemo {
			t.Errorf("fila %s: working_directory %q, want cwd del fixture %q (H3: verbatim, R5: jamás desde el slug)", id, loc.WorkingDirectory, cwdDemo)
			continue
		}
		found = true
		if loc.DisplayName != "proyecto-demo "+agentloc.ShortSessionID(id) {
			t.Errorf("display_name = %q, want %q (carpeta del proyecto + id corto)", loc.DisplayName, "proyecto-demo "+agentloc.ShortSessionID(id))
		}
	}
	if !found {
		t.Fatal("ninguna fila de claude-code con el cwd del fixture en agent_locations (v1.6)")
	}
	// El cwd en claro NO aparece en samples/attrs/outbox (frontera §6.2 intacta).
	var attrs string
	if err := st.DB().QueryRow(`SELECT COALESCE(group_concat(COALESCE(attrs,'')),'') FROM samples`).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(attrs, cwdDemo) || strings.Contains(attrs, "CLIENTES") {
		t.Fatalf("cwd en claro en attrs de samples (v1.6: SOLO agent_locations)")
	}
	var payloads string
	if err := st.DB().QueryRow(`SELECT COALESCE(group_concat(payload),'') FROM sync_outbox`).Scan(&payloads); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payloads, cwdDemo) || strings.Contains(payloads, "CLIENTES") {
		t.Fatalf("cwd en claro en sync_outbox (v1.6: SOLO agent_locations)")
	}
}

// TestAgentLocationsConservaSinLineasNuevas: segunda pasada SIN líneas nuevas
// (offset al final) → la ubicación previa se conserva (el cwd recordado del
// dedup alimenta agent_locations; upsert, v1.6).
func TestAgentLocationsConservaSinLineasNuevas(t *testing.T) {
	home := t.TempDir()
	slugDir := filepath.Join(home, ".claude", "projects", "proyecto-demo")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc", "base", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slugDir, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	// Segundo ciclo: el cursor está al final → sin líneas nuevas.
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	locs, err := st.LoadAgentLocations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for id, loc := range locs {
		if strings.HasPrefix(id, "claude-code:") {
			n++
			if loc.WorkingDirectory != "/home/dev/CLIENTES/proyecto-demo" {
				t.Errorf("fila %s: working_directory = %q tras el 2.º ciclo sin líneas nuevas, want conservado", id, loc.WorkingDirectory)
			}
			if loc.UpdatedAt < time.Now().Add(-time.Hour).UnixMilli() {
				t.Errorf("fila %s: updated_at %d no refrescado en el 2.º ciclo", id, loc.UpdatedAt)
			}
		}
	}
	if n == 0 {
		t.Fatal("sin filas de claude-code tras dos ciclos")
	}
}
