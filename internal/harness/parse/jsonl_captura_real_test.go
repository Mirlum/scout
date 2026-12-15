package parse

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/harness/manifest"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/redact"
)

// TestCapturaRealClaudeCodeVerificada valida la captura REAL de claude-code
// 2.1.347 (mock Anthropic, 2026-12-15) contra el manifiesto corregido:
// el hash del esquema coincide, se conoce (SchemaKnown) y no hay líneas
// desconocidas ni errores de parseo en la única fuente.
//
// MUTACIÓN-REVERSIÓN (ver §4 del encargo):
//  1. Comentar/eliminar `api-request-route` de known_discarded en
//     claude-code.yaml → el test falla (unknown_lines > 0); restaurar → verde.
//  2. Vaciar la entrada del hash en daemon.KnownSchemaHashes → el test falla
//     (SchemaKnown == false); restaurar → verde.
func TestCapturaRealClaudeCodeVerificada(t *testing.T) {
	captureDir := filepath.Join("..", "..", "..", "testdata", "fixtures", "claude-code", "2.1.347-capture")
	expHash := "3876ed146c55a761a4174c23101482f6745e4107b86ab57275d4ae574fc02881"

	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos embebidos: %v %v", err, errs)
	}
	sc, err := NewJSONLScan(*ms["claude-code"], Thresholds{
		ActiveAfter: time.Duration(goldenActiveAfterMS) * time.Millisecond,
		StaleAfter:  15 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewJSONLScan: %v", err)
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(ms["claude-code"].Allow, ms["claude-code"].Hash, key)
	if err != nil {
		t.Fatalf("redactor: %v", err)
	}
	known := map[string]struct{}{expHash: {}}
	res, err := sc.Scan(captureDir, time.UnixMilli(goldenNowMS), red, JSONLScanOptions{
		KnownSchemaHashes: known,
	})
	if err != nil {
		t.Fatalf("Scan captura real: %v", err)
	}

	if res.SchemaHash != expHash {
		t.Fatalf("schema_hash = %q, want %q", res.SchemaHash, expHash)
	}
	if !res.SchemaKnown {
		t.Fatalf("schema_known = false, want true (hash %s registrado en KnownSchemaHashes)", expHash)
	}
	if res.SchemaIssue != "" {
		t.Fatalf("schema_issue = %q, want '' (hash conocido)", res.SchemaIssue)
	}
	if len(res.Files) != 1 {
		t.Fatalf("fuentes = %d, want 1 (una sola fuente en la captura)", len(res.Files))
	}
	fr := res.Files[0]
	if fr.UnknownLines != 0 {
		t.Fatalf("unknown_lines = %d, want 0 (los 8 tipos de bookkeeping en known_discarded)", fr.UnknownLines)
	}
	if len(fr.ParseErrors) != 0 {
		t.Fatalf("parse_errors = %d, want 0", len(fr.ParseErrors))
	}
	if len(res.Samples) == 0 {
		t.Fatal("sin muestras (captura vacía)")
	}
	s := res.Samples[0]
	if s.Estado == model.EstadoUnknown {
		t.Fatalf("estado = UNKNOWN, want distinto (captura verificada → no UNKNOWN)")
	}
	if s.Confidence != model.ConfidenceMeasured {
		t.Fatalf("confidence = %q, want %q", s.Confidence, model.ConfidenceMeasured)
	}
}
