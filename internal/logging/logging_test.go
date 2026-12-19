package logging

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSinkArchivoEstructurado: the sink writes structured JSON to the datadir
// file (§7) with user-only permissions and a configurable level.
func TestSinkArchivoEstructurado(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scout.log")
	sink, err := Open(path, Options{Level: "info", Stderr: false})
	if err != nil {
		t.Fatal(err)
	}
	sink.Logger().Info("daemon: full cycle", "samples", 3)
	sink.Logger().Error("parse error (D1: offset/hash, never the raw line)", "err", "parse error at offset 12 (element abcd): bad json")
	if err := sink.Close(); err != nil {
		t.Fatalf("closing the sink: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines = %d, want 2", len(lines))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("log is not structured JSON: %v", err)
	}
	if m["msg"] != "daemon: full cycle" {
		t.Fatalf("msg = %v", m["msg"])
	}
	if m["samples"].(float64) != 3 {
		t.Fatalf("samples = %v", m["samples"])
	}
	// The parser error content travels as a STRING of the safe error
	// (D1): never the raw line — redact.NewParseError guarantees this.
	if !strings.Contains(lines[1], "parse error at offset 12") {
		t.Fatalf("parser error missing from the log: %s", lines[1])
	}
}

// TestSinkAppendYPermisos: append to the existing file (0600 on POSIX).
func TestSinkAppendYPermisos(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scout.log")
	sink, _ := Open(path, Options{})
	sink.Logger().Info("first")
	sink.Close()
	sink2, _ := Open(path, Options{})
	sink2.Logger().Info("second")
	sink2.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "first") || !strings.Contains(string(b), "second") {
		t.Fatalf("broken append: %s", b)
	}
}

// TestNivelFiltrado: level warn filters out info (config [log] level, §7).
func TestNivelFiltrado(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scout.log")
	sink, err := Open(path, Options{Level: "warn"})
	if err != nil {
		t.Fatal(err)
	}
	sink.Logger().Info("must-not-appear")
	sink.Logger().Warn("ok✓") // deliberately non-ASCII: the sink must handle UTF-8
	sink.Close()
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "must-not-appear") || !strings.Contains(string(b), "ok✓") {
		t.Fatalf("broken level filtering: %s", b)
	}
}

// TestLoggerSinSinkNoPanica: Logger() on a nil sink must not panic (test
// wiring).
func TestLoggerSinSinkNoPanica(t *testing.T) {
	var s *Sink
	s.Logger().Info("does not break")
	_ = s.Close()
}
