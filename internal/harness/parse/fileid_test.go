package parse

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestFileIDPorPlataforma: el file-id/inodo de cursors.inode (§5, H5/R13) es
// estable y no vacío en POSIX (inodo) y en Windows (file-id NTFS vía
// GetFileInformationByHandle — [A VERIFICAR] del paso 3, cerrado en el paso 4
// con verificación local en el host Windows; CI re-verifica por plataforma).
func TestFileIDPorPlataforma(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(p, []byte("{\"type\":\"user\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id1 := jsonlFileID(p)
	if id1 == "" {
		t.Fatalf("file-id vacío en %s (el inodo/file-id debe estar disponible)", runtime.GOOS)
	}
	id2 := jsonlFileID(p)
	if id1 != id2 {
		t.Fatalf("file-id inestable: %q vs %q", id1, id2)
	}
	// Dos archivos distintos → ids distintos (identifica el archivo).
	p2 := filepath.Join(dir, "b2c3d4e5-f6a7-4b2c-9d3e-4f5a6b7c8d9e.jsonl")
	if err := os.WriteFile(p2, []byte("{\"type\":\"user\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if id1 == jsonlFileID(p2) {
		t.Fatalf("dos archivos comparten file-id %q (colisión)", id1)
	}
	// Inexistente → "" (best-effort; el cursor por offset sigue válido).
	if id := jsonlFileID(filepath.Join(dir, "no-existe.jsonl")); id != "" {
		t.Fatalf("archivo inexistente produjo file-id %q", id)
	}
}
