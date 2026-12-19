package parse

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestFileIDPorPlataforma: the cursors.inode file-id/inode (§5, H5/R13) is
// stable and non-empty on POSIX (inode) and Windows (NTFS file-id via
// GetFileInformationByHandle — [TO VERIFY] from step 3, closed in step 4
// with local verification on the Windows host; CI re-verifies per platform).
func TestFileIDPorPlataforma(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(p, []byte("{\"type\":\"user\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id1 := jsonlFileID(p)
	if id1 == "" {
		t.Fatalf("empty file-id on %s (the inode/file-id must be available)", runtime.GOOS)
	}
	id2 := jsonlFileID(p)
	if id1 != id2 {
		t.Fatalf("unstable file-id: %q vs %q", id1, id2)
	}
	// Two different files → different ids (identifies the file).
	p2 := filepath.Join(dir, "b2c3d4e5-f6a7-4b2c-9d3e-4f5a6b7c8d9e.jsonl")
	if err := os.WriteFile(p2, []byte("{\"type\":\"user\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if id1 == jsonlFileID(p2) {
		t.Fatalf("two files share file-id %q (collision)", id1)
	}
	// Nonexistent → "" (best-effort; the offset cursor remains valid).
	if id := jsonlFileID(filepath.Join(dir, "no-existe.jsonl")); id != "" {
		t.Fatalf("nonexistent file produced file-id %q", id)
	}
}
