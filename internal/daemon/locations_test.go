package daemon

// agent_locations (§5 v1.6, point 3): end-to-end tests per harness.
// The plaintext path (opencode: session_v2.directory O1; claude-code: the
// JSONL's cwd H3) must land ONLY in agent_locations (LOCAL-ONLY): never in
// samples/attrs/outbox (that is pinned by the §9.2 canary) and never
// reconstructed from a slug (R5/H4 — the path here comes VERBATIM from
// the source).

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/store"
)

// TestAgentLocationsOpencodeFixture: REAL host fixture (bd-viva 2.4.3,
// O5) → one pipeline cycle → agent_locations with session_v2.directory
// (forward-slashes, O1), meta host and display_name '<folder> <short id>'.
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
		t.Fatal("agent_locations empty after a cycle with the opencode fixture (v1.6)")
	}
	hostID, err := st.GetMeta("host_id")
	if err != nil {
		t.Fatalf("meta.host_id missing (v1.6: startup leaves it in meta): %v", err)
	}
	// The fixture uses "C:/Users/<REDACTADO>/project-alpha" (O5): forward-slashes.
	var conDir int
	for id, loc := range locs {
		if loc.Host != hostID {
			t.Errorf("row %s: host %q, want meta.host_id %q", id, loc.Host, hostID)
		}
		if !strings.Contains(loc.WorkingDirectory, "project-alpha") {
			t.Errorf("row %s: working_directory %q missing the fixture dir (O5)", id, loc.WorkingDirectory)
			continue
		}
		conDir++
		if strings.Contains(loc.WorkingDirectory, "\\") {
			t.Errorf("row %s: working_directory %q with backslash (O1: forward-slashes exactly as in the source)", id, loc.WorkingDirectory)
		}
		if !strings.HasPrefix(loc.DisplayName, "project-alpha ") {
			t.Errorf("display_name %q missing the '<folder> <short id>' shape (v1.6)", loc.DisplayName)
		}
		sid := agentloc.ShortSessionID(id)
		if !strings.HasSuffix(loc.DisplayName, sid) {
			t.Errorf("display_name %q does not end with the short id %q of %s", loc.DisplayName, sid, id)
		}
	}
	if conDir == 0 {
		t.Fatal("no row with the fixture directory (agent_locations wiring broken)")
	}
	// The plaintext path is NOT in samples/attrs/outbox (the §9.2 canary
	// sweeps this thoroughly; here, a quick assertion of the pipeline wiring).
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
			t.Fatalf("project path in samples attrs (v1.6: ONLY agent_locations): %q", attrs)
		}
	}
}

// TestAgentLocationsJSONLFixture: documentation fixture of claude-code
// (ORD: schema_unverified until a real capture) — the lines' cwd (H3) must
// land in agent_locations and NOWHERE else in the buffer.
func TestAgentLocationsJSONLFixture(t *testing.T) {
	home := t.TempDir()
	slugDir := filepath.Join(home, ".claude", "projects", "proyecto-demo")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc", "base", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("documentation fixture missing: %v", err)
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
	// Fixture cwd (H3): /home/dev/CLIENTES/proyecto-demo.
	const cwdDemo = "/home/dev/CLIENTES/proyecto-demo"
	var found bool
	for id, loc := range locs {
		if !strings.HasPrefix(id, "claude-code:") {
			continue
		}
		if loc.WorkingDirectory != cwdDemo {
			t.Errorf("row %s: working_directory %q, want the fixture cwd %q (H3: verbatim, R5: never from the slug)", id, loc.WorkingDirectory, cwdDemo)
			continue
		}
		found = true
		if loc.DisplayName != "proyecto-demo "+agentloc.ShortSessionID(id) {
			t.Errorf("display_name = %q, want %q (project folder + short id)", loc.DisplayName, "proyecto-demo "+agentloc.ShortSessionID(id))
		}
	}
	if !found {
		t.Fatal("no claude-code row with the fixture cwd in agent_locations (v1.6)")
	}
	// The plaintext cwd does NOT appear in samples/attrs/outbox (§6.2 boundary intact).
	var attrs string
	if err := st.DB().QueryRow(`SELECT COALESCE(group_concat(COALESCE(attrs,'')),'') FROM samples`).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(attrs, cwdDemo) || strings.Contains(attrs, "CLIENTES") {
		t.Fatalf("plaintext cwd in samples attrs (v1.6: ONLY agent_locations)")
	}
	var payloads string
	if err := st.DB().QueryRow(`SELECT COALESCE(group_concat(payload),'') FROM sync_outbox`).Scan(&payloads); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payloads, cwdDemo) || strings.Contains(payloads, "CLIENTES") {
		t.Fatalf("plaintext cwd in sync_outbox (v1.6: ONLY agent_locations)")
	}
}

// TestAgentLocationsConservaSinLineasNuevas: second pass with NO new lines
// (offset at the end) → the previous location is kept (the cwd remembered
// by dedup feeds agent_locations; upsert, v1.6).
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
	// Second cycle: the cursor is at the end → no new lines.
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
				t.Errorf("row %s: working_directory = %q after the 2nd cycle with no new lines, want preserved", id, loc.WorkingDirectory)
			}
			if loc.UpdatedAt < time.Now().Add(-time.Hour).UnixMilli() {
				t.Errorf("row %s: updated_at %d not refreshed in the 2nd cycle", id, loc.UpdatedAt)
			}
		}
	}
	if n == 0 {
		t.Fatal("no claude-code rows after two cycles")
	}
}
