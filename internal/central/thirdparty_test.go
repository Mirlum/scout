package central

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBundledContractMatchesV011 verifies that the copy of scout-contract
// bundled under third_party/scout-contract (used by CI/release through the
// local go.mod replace) is the exact v0.1.1 tree, file by file, against the
// committed sha256 manifest (LF-normalized so CRLF checkouts match).
func TestBundledContractMatchesV011(t *testing.T) {
	root := filepath.Join("..", "..", "third_party", "scout-contract")
	manifestPath := filepath.Join("..", "..", "third_party", "scout-contract.sha256")

	gomod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gomod), "github.com/mirlum/scout-contract v0.1.1") {
		t.Fatalf("go.mod does not pin github.com/mirlum/scout-contract v0.1.1")
	}

	mb, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("reading manifest: %v", err)
	}
	lines := strings.Split(strings.ReplaceAll(string(mb), "\r\n", "\n"), "\n")
	if len(lines) == 0 || !strings.Contains(lines[0], "v0.1.1") {
		t.Fatalf("manifest header must name scout-contract v0.1.1: %q", firstLine(lines))
	}
	expected := map[string]string{}
	for i, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || len(fields[0]) != 64 {
			t.Fatalf("manifest line %d malformed: %q", i+2, line)
		}
		rel := fields[1]
		if _, dup := expected[rel]; dup {
			t.Fatalf("manifest lists %s more than once", rel)
		}
		expected[rel] = fields[0]
	}
	if len(expected) == 0 {
		t.Fatal("manifest lists no files")
	}

	seen := map[string]bool{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		norm := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		sum := sha256.Sum256(norm)
		got := hex.EncodeToString(sum[:])
		want, ok := expected[rel]
		if !ok {
			t.Errorf("unexpected file in third_party/scout-contract: %s", rel)
		} else if got != want {
			t.Errorf("content mismatch for %s:\n got %s\nwant %s", rel, got, want)
		}
		seen[rel] = true
		return nil
	})
	if err != nil {
		t.Fatalf("walking bundled module: %v", err)
	}
	for rel := range expected {
		if !seen[rel] {
			t.Errorf("file listed in manifest is missing from third_party/scout-contract: %s", rel)
		}
	}
}

func firstLine(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}
