package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTaskAllowlistValidationAndCapabilities(t *testing.T) {
	cfg := Defaults()
	if len(cfg.Capabilities()) != 0 {
		t.Fatalf("default capabilities = %+v, want empty allowlist", cfg.Capabilities())
	}
	cfg.Central.Tasks = []string{"observer.config.patch", "observer.reconcile_now@1"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid allowlist rejected: %v", err)
	}
	caps := cfg.Capabilities()
	if len(caps) != 2 {
		t.Fatalf("capabilities = %+v, want 2", caps)
	}
	for _, bad := range [][]string{{"observer.nope"}, {"observer.reconcile_now@9"}, {"observer.reconcile_now", "observer.reconcile_now@1"}, {""}} {
		c := Defaults()
		c.Central.Tasks = bad
		if err := c.Validate(); err == nil {
			t.Fatalf("invalid allowlist %v accepted", bad)
		}
	}
}

func TestSaveLoadRoundTripAndManagedRevision(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scout.toml")
	cfg := Defaults()
	cfg.Thresholds.TokensWarn = 1234
	cfg.Watcher.Debounce = Duration(250_000_000) // 250ms
	cfg.Central.Tasks = []string{"observer.reconcile_now"}
	cfg, err := cfg.WithManaged(3, "task_a")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Revision() != 3 {
		t.Fatalf("revision = %d, want 3", cfg.Revision())
	}
	if rev, ok := cfg.AppliedTask("task_a"); !ok || rev != 3 {
		t.Fatalf("AppliedTask(task_a) = %d,%v, want 3,true", rev, ok)
	}
	if err := SaveFile(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load after SaveFile: %v", err)
	}
	if !reflect.DeepEqual(loaded, cfg) {
		t.Fatalf("round-trip changed config:\n got: %+v\nwant: %+v", loaded, cfg)
	}
	if got := loaded.Revision(); got != 3 {
		t.Fatalf("loaded revision = %d, want 3", got)
	}
	if rev, ok := loaded.AppliedTask("task_a"); !ok || rev != 3 {
		t.Fatalf("loaded AppliedTask = %d,%v", rev, ok)
	}
	if rev, ok := loaded.AppliedTask("task_b"); ok {
		t.Fatalf("AppliedTask(task_b) unexpectedly ok with rev %d", rev)
	}

	// A manual edit of a managed key is detected as drift: effective revision
	// becomes stored+1 and the old task_id no longer counts as applied.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), "tokens_warn = 1234", "tokens_warn = 99", 1))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	edited, err := Load(path)
	if err != nil {
		t.Fatalf("Load after manual edit: %v", err)
	}
	if edited.Revision() != 4 {
		t.Fatalf("revision after manual edit = %d, want 4", edited.Revision())
	}
	if _, ok := edited.AppliedTask("task_a"); ok {
		t.Fatal("a manually edited config must not report the old task as applied")
	}
	// The manual edit survives a managed write (full config rewrite).
	rewritten, err := edited.WithManaged(5, "task_c")
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveFile(path, rewritten); err != nil {
		t.Fatal(err)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Thresholds.TokensWarn != 99 || again.Revision() != 5 {
		t.Fatalf("after managed rewrite: tokens_warn=%d revision=%d", again.Thresholds.TokensWarn, again.Revision())
	}
	if rev, ok := again.AppliedTask("task_c"); !ok || rev != 5 {
		t.Fatalf("AppliedTask(task_c) = %d,%v", rev, ok)
	}
}
