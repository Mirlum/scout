package daemon

// codex harness (v1.20, strategy jsonl_rollout): end-to-end daemon cycle over
// the real-shape 0.180.0 fixture copied into <HOME>/.codex. Verifies the
// pipeline wiring (manifest → strategy → samples/agents → agent_locations):
// metrics-only sample (LOCAL-ONLY title/cwd stay out of attrs), LOCAL-ONLY
// title/cwd persisted in agent_locations (title pattern-redacted on persist).

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/store"
)

func copyFixtureTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
}

func TestCodexDaemonCycleFixture(t *testing.T) {
	home := t.TempDir()
	fixture := filepath.Join("..", "..", "testdata", "fixtures", "codex", "0.180.0-rollout")
	copyFixtureTree(t, fixture, filepath.Join(home, ".codex"))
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

	const sid = "11111111-2222-4333-8444-555566667777"
	const agentID = "codex:" + sid

	// Sample: metrics only, real state from the rollout.
	var estado, reason, model string
	var tokens int64
	if err := st.DB().QueryRow(`SELECT estado, COALESCE(json_extract(attrs, '$.status_reason'), ''), COALESCE(model, ''), COALESCE(tokens, 0) FROM samples WHERE agent_id = ? ORDER BY ts DESC LIMIT 1`, agentID).Scan(&estado, &reason, &model, &tokens); err != nil {
		t.Fatalf("codex sample missing: %v", err)
	}
	if estado != "OK" || reason != "turno_succeeded" {
		t.Errorf("codex sample state/reason = %s/%q, want OK/turno_succeeded", estado, reason)
	}
	if model != "codex-test-model" || tokens != 150 {
		t.Errorf("codex sample model/tokens = %q/%d, want codex-test-model/150", model, tokens)
	}
	// LOCAL-ONLY title/cwd never enter samples/attrs.
	var attrs string
	for rows, err := st.DB().Query(`SELECT COALESCE(attrs, '') FROM samples WHERE agent_id = ?`, agentID); err == nil && rows.Next(); {
		if serr := rows.Scan(&attrs); serr == nil {
			for _, banned := range []string{"Synthetic Codex Session Title", "/home/dev/demo", "synthetic user request"} {
				if strings.Contains(attrs, banned) {
					t.Errorf("attrs leaks LOCAL-ONLY/content value %q: %s", banned, attrs)
				}
			}
		}
	}
	// agent_locations: LOCAL-ONLY cwd + title (pattern-redacted) persisted.
	locs, err := st.LoadAgentLocations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	loc, ok := locs[agentID]
	if !ok {
		t.Fatalf("codex agent_locations row missing: %+v", locs)
	}
	if loc.WorkingDirectory != "/home/dev/demo" {
		t.Errorf("working_directory = %q, want /home/dev/demo", loc.WorkingDirectory)
	}
	if loc.Title != "Synthetic Codex Session Title" {
		t.Errorf("title = %q, want the state DB title (LOCAL-ONLY)", loc.Title)
	}
}
