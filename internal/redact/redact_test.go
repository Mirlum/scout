package redact

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testKey(t *testing.T) *Key {
	t.Helper()
	k, err := LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKeyLoadOrCreateYRecarga(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hash.key")

	k1, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(k1.bytes) != KeyBytes {
		t.Fatalf("key of %d bytes, want %d (§6.2)", len(k1.bytes), KeyBytes)
	}
	// Identical reload: same key, same HMAC (it is not silently rotated, R8).
	k2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(k1.bytes) != string(k2.bytes) {
		t.Fatal("reload returned a different key")
	}
	if k1.HMACProject("x") != k2.HMACProject("x") {
		t.Fatal("unstable HMAC across loads")
	}
	// The file has exactly 32 bytes.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != KeyBytes {
		t.Fatalf("hash.key on disk: %d bytes, want %d", len(raw), KeyBytes)
	}
}

// TestKeyLoadOrCreateCreatesMissingParent: regression — the cold path
// (`scout status` without a buffer) calls LoadOrCreate before anything has
// created the datadir, and OpenFile on a missing directory failed with "the
// system cannot find the path specified". LoadOrCreate must create the key's
// parent directory.
func TestKeyLoadOrCreateCreatesMissingParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no", "existe", "hash.key")
	k, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("LoadOrCreate over a missing parent directory: %v", err)
	}
	if len(k.bytes) != KeyBytes {
		t.Fatalf("key of %d bytes, want %d (§6.2)", len(k.bytes), KeyBytes)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("reloading the created key: %v", err)
	}
}

func TestKeyPermisosSoloUsuario(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hash.key")
	if _, err := LoadOrCreate(path); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		// POSIX: 0600 (§6.2).
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("hash.key with permissions %v, want 0600 (§6.2)", fi.Mode().Perm())
		}
	} else {
		// Windows: POSIX permissions are meaningless on NTFS — the actual
		// restriction is hash.key's DACL in key_windows.go, verified
		// FUNCTIONALLY via GetNamedSecurityInfo (key_windows_test.go):
		// 2 ACEs (SYSTEM + current user, FILE_ALL_ACCESS), protected DACL,
		// no inherited ACEs (§6.2).
		verificarDACLHashKey(t, path)
	}
}

func TestHashProjectDeterministaYTruncado(t *testing.T) {
	k := testKey(t)
	h1 := k.HMACProject("projects/-Users-dev-clientes-acme")
	h2 := k.HMACProject("projects/-Users-dev-clientes-acme")
	if h1 != h2 {
		t.Fatal("same slug → different hashes (breaks local correlation, ADR-0009)")
	}
	if len(h1) != 32 { // 16-byte truncated hex (§6.2)
		t.Fatalf("project_hash of %d chars, want 32 (hex 16 bytes)", len(h1))
	}
	// Another slug → another hash.
	if k.HMACProject("projects/otro") == h1 {
		t.Fatal("different slugs collide")
	}
	// Another key → another hash (correlation depends on the local key, R8).
	dir := t.TempDir()
	k2, err := LoadOrCreate(filepath.Join(dir, "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	if k2.HMACProject("projects/-Users-dev-clientes-acme") == h1 {
		t.Fatal("different keys produced the same hash")
	}
}

func TestFingerprintHashKeyID(t *testing.T) {
	k := testKey(t)
	fp := k.Fingerprint()
	if len(fp) != 32 {
		t.Fatalf("hash_key_id of %d chars, want 32 (truncated SHA-256, §6.2)", len(fp))
	}
	if fp == k.HMACProject("x") {
		t.Fatal("fingerprint collides with an HMAC")
	}
	// Stable across loads of the same key.
	k2, err := Load(k.Path())
	if err != nil {
		t.Fatal(err)
	}
	if k2.Fingerprint() != fp {
		t.Fatal("unstable fingerprint for the same key (R8: doctor could not detect rotation)")
	}
}

func TestLoadDetectaClaveCorrupta(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hash.key")
	if err := os.WriteFile(path, []byte("corta"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "corrupt local key") {
		t.Fatalf("Load on a corrupt key: err %v, want clear length error (R8)", err)
	}
}

func TestLoadInexistenteEsErrNoKey(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "hash.key"))
	if err != ErrNoKey {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
}

func TestRedactCapas(t *testing.T) {
	k := testKey(t)
	r, err := New(
		[]string{"timestamp", "model", "usage.input_tokens", "usage.output_tokens", "type"},
		[]string{"project_slug"},
		k,
	)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{
		"type":      "usage",
		"timestamp": "2026-12-04T10:00:00Z",
		"model":     "claude-sonnet-4-5",
		"usage": map[string]any{
			"input_tokens":  120,
			"output_tokens": 45,
			"cost_usd":      0.12, // not declared: dies at the boundary
		},
		"project_slug": "projects/-Users-dev-CLIENTES-acme-corp",
		"message":      "transcript content that never passes",
		"api_key":      "sk-fake-TESTKEY",
	}
	out := r.Redact(fields)

	// Layer 1: only allow + hash survive.
	for _, no := range []string{"message", "api_key", "usage.cost_usd", "cost_usd"} {
		if _, ok := out[no]; ok {
			t.Fatalf("undeclared field %q survived the boundary (§6.2)", no)
		}
	}
	// Layer 3: local hash.
	if out["project_hash"] != k.HMACProject("projects/-Users-dev-CLIENTES-acme-corp") {
		t.Fatalf("project_hash incorrecto: %v", out["project_hash"])
	}
	if _, ok := out["project_slug"]; ok {
		t.Fatal("project_slug persisted in cleartext (C4: NEVER in clear)")
	}
	// Layer 3: strings that pass go through the pattern redactor.
	if out["api_key_secreto_libre"] != nil {
		t.Fatal("unexpected field present")
	}
	if out["model"] != "claude-sonnet-4-5" {
		t.Fatalf("allowlist dropped a legitimate field: model = %v", out["model"])
	}
	// Declared nested fields pass.
	if out["usage.input_tokens"] != 120 {
		t.Fatalf("usage.input_tokens = %v, want 120", out["usage.input_tokens"])
	}
}

func TestPatternRedact(t *testing.T) {
	cases := []struct{ in, want string }{
		{"sk-abcd1234efgh", "[redacted]"},
		{"mgf_abcd1234efgh", "[redacted]"},
		{"Authorization: Bearer eyJhbGciOi.kkk", "Authorization: Bearer [redacted]"},
		{"user's email juan.perez@empresa.com.ar", "user's email [redacted-email]"},
		{"C:\\Users\\juanperez\\project\\x.go", "C:\\Users\\[redacted-user]\\project\\x.go"},
		{"/home/juanperez/project/x.go", "/home/[redacted-user]/project/x.go"},
		{"/Users/juanperez/project/x.go", "/Users/[redacted-user]/project/x.go"},
		{"plain word", "plain word"},
	}
	for _, c := range cases {
		if got := PatternRedact(c.in); got != c.want {
			t.Errorf("PatternRedact(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestIsContentFieldYFronteraDeNew(t *testing.T) {
	for _, f := range []string{"message", "message.content", "transcript", "prompt", "args", "body", "output",
		"api_key", "token", "secret", "password", "key", "authorization"} {
		if !IsContentField(f) {
			t.Fatalf("IsContentField(%q) = false: content field not recognized (§6.2 NEVER)", f)
		}
	}
	for _, f := range []string{"model", "timestamp", "usage.input_tokens", "type", "project_slug"} {
		if IsContentField(f) {
			t.Fatalf("IsContentField(%q) = true: legitimate field marked as content", f)
		}
	}
	// New rejects at the boundary any allowlist that declares content.
	k := testKey(t)
	for _, bad := range [][]string{
		{"model", "message"},
		{"transcript"},
		{"message.content"},
		{"tool_output"},
	} {
		if _, err := New(bad, nil, k); err == nil {
			t.Fatalf("New accepted content field %v in allow (§6.2: content NEVER passes)", bad)
		}
	}
	if _, err := New(nil, []string{"message"}, k); err == nil {
		t.Fatal("New accepted a content field in hash")
	}
	if _, err := New([]string{"model"}, nil, nil); err == nil {
		t.Fatal("New accepted building without a local key")
	}
}

func TestParseErrorD1(t *testing.T) {
	raw := []byte(`{"type":"usage","message":"Bearer FAKE_TOKEN_secret_and_full_content`)

	pe := NewParseError(1234, raw, errUnexpectedEnd{})
	msg := pe.Error()

	// D1: the raw line NEVER appears — neither in full nor in fragments.
	if strings.Contains(msg, string(raw)) {
		t.Fatalf("the error contains the raw line (D1): %s", msg)
	}
	if strings.Contains(msg, "FAKE_TOKEN_secret") {
		t.Fatalf("the error contains the line's secret (D1): %s", msg)
	}
	// Records the element's offset and hash (§6.2: "positional offset/hash").
	if !strings.Contains(msg, "offset 1234") {
		t.Fatalf("the error does not record the offset: %s", msg)
	}
	if pe.ElemHash == "" || len(pe.ElemHash) != 32 {
		t.Fatalf("invalid element hash: %q", pe.ElemHash)
	}
	// Stable: same raw → same hash (reproducible identification).
	if NewParseError(1, raw, nil).ElemHash != pe.ElemHash {
		t.Fatal("unstable element hash")
	}
	// The parser's short cause IS present (diagnostic without a leak).
	if !strings.Contains(msg, "unexpected end") {
		t.Fatalf("the error does not keep the short cause: %s", msg)
	}
}

type errUnexpectedEnd struct{}

func (errUnexpectedEnd) Error() string { return "unexpected end of JSON input" }

func TestMarcadorRotacion(t *testing.T) {
	attrs := MarkHashKeyRotated(map[string]any{"status_reason": "x"})
	if attrs[AttrHashKeyRotated] != true {
		t.Fatal("hash_key_rotated marker missing (R8)")
	}
	if !HashKeyRotated(attrs) {
		t.Fatal("HashKeyRotated does not read the marker")
	}
	if HashKeyRotated(map[string]any{}) {
		t.Fatal("HashKeyRotated true in attrs without the marker")
	}
	// nil-safe.
	attrs2 := MarkHashKeyRotated(nil)
	if attrs2[AttrHashKeyRotated] != true {
		t.Fatal("MarkHashKeyRotated(nil) does not create the map")
	}
}

func TestFronteraDocumentoLimites(t *testing.T) {
	// Documents the boundary of the 3 layers (§6.2): CREDENTIAL NAMES
	// (api_key, token, secret, password, key, authorization) can NO LONGER
	// be declared in allow/hash — New rejects them AT CONSTRUCTION; the broken
	// boundary cannot even be built (previously: it could be built and you
	// had to rely on the pattern layer + canary).
	k := testKey(t)

	// Case 1: credential declared in allow or hash → rejection at construction.
	for _, bad := range []string{"api_key", "token", "secret", "password", "key", "authorization"} {
		if _, err := New([]string{bad}, nil, k); err == nil {
			t.Fatalf("New accepted credential %q in allow — a broken boundary must be rejected at construction (§6.2)", bad)
		}
		if _, err := New(nil, []string{bad}, k); err == nil {
			t.Fatalf("New accepted credential %q in hash (§6.2)", bad)
		}
	}

	// Case 2: what the previous layer DOES NOT cover — a free-text secret
	// loaded into a field with a legitimate name declared by mistake. NOTHING in
	// redact stops it (not even pattern layer 3): the buffer sweep canary
	// is the GATE (§9.2); any expansion of the allowlist that lets
	// secrets through makes TestCanarioPrivacidad fail.
	r, err := New([]string{"note"}, nil, k) // boundary BROKEN on purpose (legitimate name)
	if err != nil {
		t.Fatal(err)
	}
	out := r.Redact(map[string]any{"note": "CANARIO_FREEFORM_secreto_libre"})
	if out["note"] != "CANARIO_FREEFORM_secreto_libre" {
		t.Fatalf("documented behavior changed: %v", out["note"])
	}
}
