package cli

// Build del binario REAL para los tests de extremo a extremo (Encargo 6:
// pánico con exit 70 + log; flujo integrado de install/uninstall en
// Windows). Patrón de internal/resbudget: CGO_ENABLED=0 (§8.3), el cache de
// build lo hace instantáneo. Movido aquí (sin build tag) para que CUALQUIER
// test de CLI lo use en las tres plataformas.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// buildAgentwatchBin compila el binario REAL (CGO_ENABLED=0, §8.3).
func buildAgentwatchBin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "agentwatch")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command(goTool(), "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/agentwatch")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = envFilteredFor(map[string]string{"CGO_ENABLED": "0"})
	if outb, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compilando el binario real: %v\n%s", err, outb)
	}
	return out
}

func goTool() string {
	if raw := strings.TrimSpace(os.Getenv("AGENTWATCH_GO")); raw != "" {
		return raw
	}
	return "go"
}

// envFilteredFor: overrides GANAN y la clave previa se elimina (claves
// duplicadas son indefinidas en Windows).
func envFilteredFor(overrides map[string]string) []string {
	out := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, dup := overrides[key]; dup {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}
