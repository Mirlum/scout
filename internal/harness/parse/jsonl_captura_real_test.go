package parse

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
)

// TestCapturaRealClaudeCodeVerificada validates the REAL claude-code
// 2.1.347 capture (mock Anthropic, 2026-12-15) against the corrected manifest:
// the schema hash matches, it is known (SchemaKnown), and the only source has
// no unknown lines or parse errors.
//
// MUTATION-REVERSAL (see §4 of the assignment):
//  1. Comment out/remove `api-request-route` from known_discarded in
//     claude-code.yaml → the test fails (unknown_lines > 0); restore → green.
//  2. Clear the hash entry in daemon.KnownSchemaHashes → the test fails
//     (SchemaKnown == false); restore → green.
func TestCapturaRealClaudeCodeVerificada(t *testing.T) {
	captureDir := filepath.Join("..", "..", "..", "testdata", "fixtures", "claude-code", "2.1.347-capture")
	expHash := "3876ed146c55a761a4174c23101482f6745e4107b86ab57275d4ae574fc02881"

	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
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
		t.Fatalf("real capture Scan: %v", err)
	}

	if res.SchemaHash != expHash {
		t.Fatalf("schema_hash = %q, want %q", res.SchemaHash, expHash)
	}
	if !res.SchemaKnown {
		t.Fatalf("schema_known = false, want true (hash %s registered in KnownSchemaHashes)", expHash)
	}
	if res.SchemaIssue != "" {
		t.Fatalf("schema_issue = %q, want '' (known hash)", res.SchemaIssue)
	}
	if len(res.Files) != 1 {
		t.Fatalf("sources = %d, want 1 (a single source in the capture)", len(res.Files))
	}
	fr := res.Files[0]
	if fr.UnknownLines != 0 {
		t.Fatalf("unknown_lines = %d, want 0 (the 8 bookkeeping types in known_discarded)", fr.UnknownLines)
	}
	if len(fr.ParseErrors) != 0 {
		t.Fatalf("parse_errors = %d, want 0", len(fr.ParseErrors))
	}
	if len(res.Samples) == 0 {
		t.Fatal("no samples (empty capture)")
	}
	s := res.Samples[0]
	if s.Estado == model.EstadoUnknown {
		t.Fatalf("state = UNKNOWN, want a different one (verified capture → not UNKNOWN)")
	}
	if s.Confidence != model.ConfidenceMeasured {
		t.Fatalf("confidence = %q, want %q", s.Confidence, model.ConfidenceMeasured)
	}
}
