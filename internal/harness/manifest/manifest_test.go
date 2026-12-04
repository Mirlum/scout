package manifest

import (
	"io/fs"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestEmbeddedClaudeCodeManifest verifica que el manifiesto claude-code
// embebido es el EXACTO del diseño (§3.3) y que los tres manifiestos embebidos
// decodifican en el struct consolidado. Placeholder de validación hasta la
// carga/validación estricta de M1.3 (§12 paso 3).
func TestEmbeddedClaudeCodeManifest(t *testing.T) {
	want := map[string]any{
		"harness":  "claude-code",
		"strategy": "jsonl_line_schema",
	}
	data, err := fs.ReadFile(Embedded(), "manifests/claude-code.yaml")
	if err != nil {
		t.Fatalf("leer manifiesto embebido: %v", err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("claude-code.yaml %s = %v, quiero %v", k, got[k], v)
		}
	}
	paths, ok := got["paths"].(map[string]any)
	if !ok {
		t.Fatal("claude-code.yaml: falta paths por OS")
	}
	wantPaths := map[string]any{
		"linux":   []any{"~/.claude/projects"},
		"darwin":  []any{"~/.claude/projects"},
		"windows": []any{`%USERPROFILE%\.claude\projects`},
	}
	for os, w := range wantPaths {
		if gotPaths, ok := paths[os]; !ok || !equalAnySlice(gotPaths, w) {
			t.Errorf("claude-code.yaml paths[%s] = %v, quiero %v", os, paths[os], w)
		}
	}
	if got["exec"] != nil {
		t.Errorf("claude-code.yaml exec = %v, quiero null", got["exec"])
	}
	if got["capabilities"] == nil || got["hash"] == nil || got["allow"] == nil {
		t.Error("claude-code.yaml: faltan capabilities / hash / allow")
	}
}

// TestAllEmbeddedManifestsDecode es el guard del scaffold: los tres manifiestos
// embebidos (claude-code exacto; opencode y hermes placeholders [A VERIFICAR])
// deben seguir siendo YAML válido del formato consolidado §3.1.
func TestAllEmbeddedManifestsDecode(t *testing.T) {
	for _, name := range []string{"claude-code", "opencode", "hermes"} {
		data, err := fs.ReadFile(Embedded(), "manifests/"+name+".yaml")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var m Manifest
		if err := yaml.Unmarshal(data, &m); err != nil {
			t.Errorf("%s: decodifica como manifiesto consolidado: %v", name, err)
			continue
		}
		if m.Harness != name {
			t.Errorf("%s.yaml: harness = %q", name, m.Harness)
		}
		if m.Exec != nil {
			t.Errorf("%s.yaml: exec debe ser null en hito 1 (§3.2)", name)
		}
	}
}

func equalAnySlice(a, b any) bool {
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if !aok || !bok || len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}
