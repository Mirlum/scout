package cli

// Build of the REAL binary for the end-to-end tests (Assignment 6:
// panic with exit 70 + log; integrated install/uninstall flow on
// Windows). Pattern from internal/resbudget: CGO_ENABLED=0 (§8.3), the build
// cache makes it instant. Moved here (no build tag) so ANY
// CLI test uses it on all three platforms.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// buildScoutBin compila el binario REAL (CGO_ENABLED=0, §8.3).
func buildScoutBin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "scout")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command(goTool(), "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/scout")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = envFilteredFor(map[string]string{"CGO_ENABLED": "0"})
	if outb, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compilando el binario real: %v\n%s", err, outb)
	}
	return out
}

func goTool() string {
	if raw := strings.TrimSpace(os.Getenv("SCOUT_GO")); raw != "" {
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
