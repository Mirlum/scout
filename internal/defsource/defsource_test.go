package defsource

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadSeedsDefaultsWhenMissing(t *testing.T) {
	dir := t.TempDir()
	f, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(f.Sources) != len(Defaults()) {
		t.Fatalf("seeded %d sources, want %d", len(f.Sources), len(Defaults()))
	}
	// The file was WRITTEN (the perimeter is visible/editable from day one).
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("sources.toml not seeded: %v", err)
	}
	if !strings.Contains(string(b), "opencode") || !strings.Contains(string(b), ".opencode/agent") {
		t.Errorf("seeded file lacks the opencode defaults:\n%s", b)
	}
	if !strings.Contains(string(b), "antigravity") || !strings.Contains(string(b), ".agents/agents") || !strings.Contains(string(b), ".agents/skills") || !strings.Contains(string(b), ".gemini/config/plugins") {
		t.Errorf("seeded file lacks the antigravity defaults:\n%s", b)
	}
	if !strings.Contains(string(b), "harness = \"codex\"") || !strings.Contains(string(b), ".codex/agents") || !strings.Contains(string(b), ".codex/skills") {
		t.Errorf("seeded file lacks the codex defaults:\n%s", b)
	}
	// Idempotent: a second Load reads the file (no re-seed, no duplication).
	f2, err := Load(dir)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if len(f2.Sources) != len(f.Sources) {
		t.Fatalf("second load has %d sources, want %d (re-seeded?)", len(f2.Sources), len(f.Sources))
	}
}

func TestLoadInvalidFileIsClearError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("this is not = = toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("invalid sources.toml did not error (D8: never silent)")
	} else if !strings.Contains(err.Error(), "invalid") {
		t.Errorf("error does not say invalid: %v", err)
	}
}

func TestLoadValidFile(t *testing.T) {
	dir := t.TempDir()
	content := `
[[source]]
harness = "opencode"
kind = "agent"
scope = "declared"
path = "C:/Users/dev/Documents/ND"
`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(f.Sources) != 1 || f.Sources[0].Kind != KindAgent || f.Sources[0].Scope != ScopeDeclared {
		t.Fatalf("loaded %+v", f.Sources)
	}
	if f.Sources[0].Origin != OriginDeclared {
		t.Errorf("origin = %q, want declared", f.Sources[0].Origin)
	}
}

func TestLoadRejectsBadSource(t *testing.T) {
	dir := t.TempDir()
	// Unknown kind → clear error.
	content := `
[[source]]
harness = "opencode"
kind = "wizard"
scope = "global"
path = "~/.config/opencode/wizard"
`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "unknown kind") {
		t.Fatalf("bad kind did not error clearly: %v", err)
	}
}

func TestLoadRejectsDuplicates(t *testing.T) {
	dir := t.TempDir()
	content := `
[[source]]
harness = "opencode"
kind = "agent"
scope = "global"
path = "~/.config/opencode/agent"

[[source]]
harness = "opencode"
kind = "agent"
scope = "global"
path = "~/.config/opencode/agent"
`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate source did not error: %v", err)
	}
}

func TestAddIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	f, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := len(f.Sources)
	s := Source{Kind: KindAgent, Scope: ScopeDeclared, Path: "C:/Users/dev/Documents/ND"}
	if err := f.Add(s); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if len(f.Sources) != n+1 {
		t.Fatalf("after Add: %d sources, want %d", len(f.Sources), n+1)
	}
	// Adding the SAME source again does not duplicate.
	if err := f.Add(s); err != nil {
		t.Fatalf("Add again: %v", err)
	}
	if len(f.Sources) != n+1 {
		t.Fatalf("duplicate Add grew the list to %d, want %d (idempotent?)", len(f.Sources), n+1)
	}
	// It persisted.
	f2, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(f2.Sources) != n+1 {
		t.Fatalf("reloaded %d sources, want %d (not persisted?)", len(f2.Sources), n+1)
	}
}

func TestAddRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	f, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Declared source without a path.
	if err := f.Add(Source{Kind: KindAgent, Scope: ScopeDeclared, Path: "  "}); err == nil {
		t.Fatal("Add with empty path did not error")
	}
	// Global source without a harness.
	if err := f.Add(Source{Kind: KindAgent, Scope: ScopeGlobal, Path: "~/.x"}); err == nil {
		t.Fatal("global Add without harness did not error")
	}
}

func TestRemoveDoesNotTouchDisk(t *testing.T) {
	dir := t.TempDir()
	f, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := Source{Kind: KindAgent, Scope: ScopeDeclared, Path: "C:/Users/dev/Documents/ND"}
	if err := f.Add(s); err != nil {
		t.Fatal(err)
	}
	removed, err := f.Remove("opencode", KindAgent, ScopeGlobal, "~/.config/opencode/agent")
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if !removed {
		t.Fatal("Remove did not remove the opencode agent global source")
	}
	// Removing a non-existent source is a no-op (not an error).
	removed, err = f.Remove("nope", KindAgent, ScopeGlobal, "/nowhere")
	if err != nil || removed {
		t.Fatalf("Remove non-existent: removed=%v err=%v", removed, err)
	}
	// The persisted file no longer has it.
	f2, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range f2.Sources {
		if e.Kind == KindAgent && e.Scope == ScopeGlobal && strings.Contains(e.Path, "config/opencode/agent") {
			t.Fatal("removed source still persisted")
		}
	}
}

func TestResolveAt(t *testing.T) {
	// Global with ~ expands. The home must be an ABSOLUTE path on the current
	// OS (t.TempDir is absolute on Windows and POSIX), so paths.Expand yields
	// an absolute result that ResolveAt's IsAbs check accepts.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	g := Source{Kind: KindAgent, Scope: ScopeGlobal, Path: "~/.config/opencode/agent"}
	got, err := ResolveAt(g, "")
	if err != nil {
		t.Fatalf("ResolveAt global: %v", err)
	}
	if !strings.HasSuffix(filepath.ToSlash(got), ".config/opencode/agent") {
		t.Errorf("global resolve = %q", got)
	}
	// Project joins the base workdir.
	p := Source{Kind: KindAgent, Scope: ScopeProject, Path: ".opencode/agent"}
	got, err = ResolveAt(p, "/work/managent")
	if err != nil {
		t.Fatalf("ResolveAt project: %v", err)
	}
	if got != filepath.Join("/work/managent", ".opencode", "agent") {
		t.Errorf("project resolve = %q", got)
	}
	// Project without base errors.
	if _, err := ResolveAt(p, ""); err == nil {
		t.Error("project resolve without base did not error")
	}
	// Declared relative without ~ errors (surprising to resolve against cwd).
	d := Source{Kind: KindAgent, Scope: ScopeDeclared, Path: "relative/thing"}
	if _, err := ResolveAt(d, ""); err == nil {
		t.Error("declared relative path did not error")
	}
}

func TestDefaultsIncludeOpencodeVerified(t *testing.T) {
	defs := Defaults()
	var opencodeAgentProject bool
	for _, d := range defs {
		if d.Harness == "opencode" && d.Kind == KindAgent && d.Scope == ScopeProject && d.Path == ".opencode/agent" {
			opencodeAgentProject = true
		}
	}
	if !opencodeAgentProject {
		t.Error("defaults lack the verified opencode project agent path (.opencode/agent)")
	}
}
