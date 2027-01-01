package definitions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/redact"
)

func testKey(t *testing.T) *redact.Key {
	t.Helper()
	k, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestFileFingerprintStableAndNormalized(t *testing.T) {
	key := testKey(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "reviewer.md")
	if err := os.WriteFile(p, []byte("---\nname: reviewer\n---\ncuerpo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fp1, err := FileFingerprint(key, p)
	if err != nil {
		t.Fatal(err)
	}
	if fp1 == "" {
		t.Fatal("empty fingerprint")
	}
	// Same content → same fingerprint (deterministic).
	fp2, err := FileFingerprint(key, p)
	if err != nil || fp2 != fp1 {
		t.Fatalf("fingerprint not stable: %q vs %q (%v)", fp1, fp2, err)
	}
	// CRLF vs LF → SAME fingerprint (line endings are normalized: a pure
	// re-ending is not a change).
	if err := os.WriteFile(p, []byte("---\r\nname: reviewer\r\n---\r\ncuerpo\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fp3, err := FileFingerprint(key, p)
	if err != nil || fp3 != fp1 {
		t.Fatalf("CRLF normalization failed: %q vs %q (%v)", fp1, fp3, err)
	}
	// Different content → different fingerprint.
	if err := os.WriteFile(p, []byte("---\nname: reviewer\n---\notro cuerpo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fp4, err := FileFingerprint(key, p)
	if err != nil || fp4 == fp1 {
		t.Fatalf("content change not detected: %q vs %q", fp1, fp4)
	}
}

func TestFileFingerprintTooLarge(t *testing.T) {
	key := testKey(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "big.md")
	// A file larger than MaxFileBytes → ErrTooLarge (never fully read).
	if err := os.WriteFile(p, make([]byte, MaxFileBytes+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := FileFingerprint(key, p); err != ErrTooLarge {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

func TestFileFingerprintNilKey(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.md")
	os.WriteFile(p, []byte("x"), 0o600)
	if _, err := FileFingerprint(nil, p); err == nil {
		t.Fatal("nil key did not error")
	}
}

func TestFileFingerprintDifferentKeysDiffer(t *testing.T) {
	// The fingerprint is keyed: the same content with different keys → different
	// fingerprints (not comparable across machines, P7).
	k1, k2 := testKey(t), testKey(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "x.md")
	os.WriteFile(p, []byte("same content"), 0o600)
	f1, _ := FileFingerprint(k1, p)
	f2, _ := FileFingerprint(k2, p)
	if f1 == f2 {
		t.Fatal("two different keys produced the same fingerprint (P7 violated)")
	}
}

func TestFolderFingerprintDeterministicAndChangeDetect(t *testing.T) {
	key := testKey(t)
	dir := t.TempDir()
	skill := filepath.Join(dir, "my-skill")
	os.MkdirAll(filepath.Join(skill, "references"), 0o700)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: my-skill\ndescription: d\n---\n"), 0o600)
	os.WriteFile(filepath.Join(skill, "references", "r.md"), []byte("ref"), 0o600)

	fp1, err := FolderFingerprint(key, skill)
	if err != nil {
		t.Fatal(err)
	}
	if fp1 == "" {
		t.Fatal("empty folder fingerprint")
	}
	// Same tree → same fingerprint.
	fp2, err := FolderFingerprint(key, skill)
	if err != nil || fp2 != fp1 {
		t.Fatalf("folder fingerprint not stable: %q vs %q (%v)", fp1, fp2, err)
	}
	// A changed file → a different fingerprint.
	os.WriteFile(filepath.Join(skill, "references", "r.md"), []byte("ref changed"), 0o600)
	fp3, err := FolderFingerprint(key, skill)
	if err != nil || fp3 == fp1 {
		t.Fatalf("folder change not detected: %q vs %q", fp1, fp3)
	}
}

func TestFolderFingerprintNilKey(t *testing.T) {
	dir := t.TempDir()
	if _, err := FolderFingerprint(nil, dir); err == nil {
		t.Fatal("nil key did not error")
	}
}

func TestFolderFingerprintBounded(t *testing.T) {
	// A pathological tree (more files than MaxTreeFiles) is TRUNCATED, never
	// grows memory without bound (RNF-D.02). It still produces a fingerprint.
	key := testKey(t)
	dir := t.TempDir()
	for i := 0; i < MaxTreeFiles+50; i++ {
		os.WriteFile(filepath.Join(dir, strings.Repeat("f", 1)+itoa(i)+".txt"), []byte("x"), 0o600)
	}
	fp, err := FolderFingerprint(key, dir)
	if err != nil {
		t.Fatal(err)
	}
	if fp == "" {
		t.Fatal("empty fingerprint for a truncated tree")
	}
}

// itoa is a tiny int→string to avoid strconv in this test file.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
