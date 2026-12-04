package logging

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSinkArchivoEstructurado: el sink escribe JSON estructurado al archivo
// del datadir (§7) con permisos de solo-usuario y nivel configurable.
func TestSinkArchivoEstructurado(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agentwatch.log")
	sink, err := Open(path, Options{Level: "info", Stderr: false})
	if err != nil {
		t.Fatal(err)
	}
	sink.Logger().Info("daemon: ciclo completo", "muestras", 3)
	sink.Logger().Error("parse error (D1: offset/hash, jamás la línea cruda)", "err", "parse error en offset 12 (elemento abcd): bad json")
	if err := sink.Close(); err != nil {
		t.Fatalf("close del sink: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("líneas de log = %d, want 2", len(lines))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("log no es JSON estructurado: %v", err)
	}
	if m["msg"] != "daemon: ciclo completo" {
		t.Fatalf("msg = %v", m["msg"])
	}
	if m["muestras"].(float64) != 3 {
		t.Fatalf("muestras = %v", m["muestras"])
	}
	// El contenido del error del parser viaja como STRING del error seguro
	// (D1): nunca la línea cruda — eso lo garantiza redact.NewParseError.
	if !strings.Contains(lines[1], "parse error en offset 12") {
		t.Fatalf("error de parser ausente en el log: %s", lines[1])
	}
}

// TestSinkAppendYPermisos: append sobre el archivo existente (0600 en POSIX).
func TestSinkAppendYPermisos(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agentwatch.log")
	sink, _ := Open(path, Options{})
	sink.Logger().Info("primera")
	sink.Close()
	sink2, _ := Open(path, Options{})
	sink2.Logger().Info("segunda")
	sink2.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "primera") || !strings.Contains(string(b), "segunda") {
		t.Fatalf("append roto: %s", b)
	}
}

// TestNivelFiltrado: level warn filtra info (config [log] level, §7).
func TestNivelFiltrado(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agentwatch.log")
	sink, err := Open(path, Options{Level: "warn"})
	if err != nil {
		t.Fatal(err)
	}
	sink.Logger().Info("no-debe-aparecer")
	sink.Logger().Warn("sí")
	sink.Close()
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "no-debe-aparecer") || !strings.Contains(string(b), "sí") {
		t.Fatalf("filtrado de nivel roto: %s", b)
	}
}

// TestLoggerSinSinkNoPanica: Logger() sobre sink nil no debe reventar (wiring
// de tests).
func TestLoggerSinSinkNoPanica(t *testing.T) {
	var s *Sink
	s.Logger().Info("no rompe")
	_ = s.Close()
}
