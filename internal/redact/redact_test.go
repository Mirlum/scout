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
		t.Fatalf("clave de %d bytes, want %d (§6.2)", len(k1.bytes), KeyBytes)
	}
	// Recarga idéntica: misma clave, mismo HMAC (no se rota silenciosamente, R8).
	k2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(k1.bytes) != string(k2.bytes) {
		t.Fatal("recarga devolvió una clave distinta")
	}
	if k1.HMACProject("x") != k2.HMACProject("x") {
		t.Fatal("HMAC inestable entre cargas")
	}
	// El archivo tiene exactamente 32 bytes.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != KeyBytes {
		t.Fatalf("hash.key en disco: %d bytes, want %d", len(raw), KeyBytes)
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
			t.Fatalf("hash.key con permisos %v, want 0600 (§6.2)", fi.Mode().Perm())
		}
	} else {
		// Windows: los permisos POSIX no significan nada en NTFS — la
		// restricción real es la DACL de key_windows.go, verificada
		// FUNCIONALMENTE vía GetNamedSecurityInfo (key_windows_test.go):
		// 2 ACEs (SYSTEM + usuario actual, FILE_ALL_ACCESS), DACL protegida,
		// sin ACEs heredados (§6.2).
		verificarDACLHashKey(t, path)
	}
}

func TestHashProjectDeterministaYTruncado(t *testing.T) {
	k := testKey(t)
	h1 := k.HMACProject("projects/-Users-dev-clientes-acme")
	h2 := k.HMACProject("projects/-Users-dev-clientes-acme")
	if h1 != h2 {
		t.Fatal("mismo slug → hashes distintos (se rompe la correlabilidad local, ADR-0009)")
	}
	if len(h1) != 32 { // hex de 16 bytes truncados (§6.2)
		t.Fatalf("project_hash de %d chars, want 32 (hex 16 bytes)", len(h1))
	}
	// Otro slug → otro hash.
	if k.HMACProject("projects/otro") == h1 {
		t.Fatal("slugs distintos colisionan")
	}
	// Otra clave → otro hash (la correlación depende de la clave local, R8).
	dir := t.TempDir()
	k2, err := LoadOrCreate(filepath.Join(dir, "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	if k2.HMACProject("projects/-Users-dev-clientes-acme") == h1 {
		t.Fatal("claves distintas produjeron el mismo hash")
	}
}

func TestFingerprintHashKeyID(t *testing.T) {
	k := testKey(t)
	fp := k.Fingerprint()
	if len(fp) != 32 {
		t.Fatalf("hash_key_id de %d chars, want 32 (SHA-256 truncado, §6.2)", len(fp))
	}
	if fp == k.HMACProject("x") {
		t.Fatal("fingerprint colisiona con un HMAC")
	}
	// Estable entre cargas de la misma clave.
	k2, err := Load(k.Path())
	if err != nil {
		t.Fatal(err)
	}
	if k2.Fingerprint() != fp {
		t.Fatal("fingerprint inestable para la misma clave (R8: doctor no podría detectar rotación)")
	}
}

func TestLoadDetectaClaveCorrupta(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hash.key")
	if err := os.WriteFile(path, []byte("corta"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "clave local corrupta") {
		t.Fatalf("Load sobre clave corrupta: err %v, want error claro de longitud (R8)", err)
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
			"cost_usd":      0.12, // no declarado: muere en la frontera
		},
		"project_slug": "projects/-Users-dev-CLIENTES-acme-corp",
		"message":      "contenido de transcript que jamás pasa",
		"api_key":      "sk-fake-TESTKEY",
	}
	out := r.Redact(fields)

	// Capa 1: solo allow + hash sobreviven.
	for _, no := range []string{"message", "api_key", "usage.cost_usd", "cost_usd"} {
		if _, ok := out[no]; ok {
			t.Fatalf("campo %q no declarado sobrevivió la frontera (§6.2)", no)
		}
	}
	// Capa 3: hash local.
	if out["project_hash"] != k.HMACProject("projects/-Users-dev-CLIENTES-acme-corp") {
		t.Fatalf("project_hash incorrecto: %v", out["project_hash"])
	}
	if _, ok := out["project_slug"]; ok {
		t.Fatal("project_slug persistió en claro (C4: NUNCA en claro)")
	}
	// Capa 3.ª: los strings que pasan van por el redactor de patrones.
	if out["api_key_secreto_libre"] != nil {
		t.Fatal("campo inesperado presente")
	}
	if out["model"] != "claude-sonnet-4-5" {
		t.Fatalf("allowlist eliminó un campo legítimo: model = %v", out["model"])
	}
	// Anidados declarados pasan.
	if out["usage.input_tokens"] != 120 {
		t.Fatalf("usage.input_tokens = %v, want 120", out["usage.input_tokens"])
	}
}

func TestPatternRedact(t *testing.T) {
	cases := []struct{ in, want string }{
		{"sk-abcd1234efgh", "[redacted]"},
		{"mgf_abcd1234efgh", "[redacted]"},
		{"Authorization: Bearer eyJhbGciOi.kkk", "Authorization: Bearer [redacted]"},
		{"correo del usuario juan.perez@empresa.com.ar", "correo del usuario [redacted-email]"},
		{"C:\\Users\\juanperez\\proyecto\\x.go", "C:\\Users\\[redacted-user]\\proyecto\\x.go"},
		{"/home/juanperez/proyecto/x.go", "/home/[redacted-user]/proyecto/x.go"},
		{"/Users/juanperez/proyecto/x.go", "/Users/[redacted-user]/proyecto/x.go"},
		{"palabra normal", "palabra normal"},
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
			t.Fatalf("IsContentField(%q) = false: campo de contenido no reconocido (§6.2 NUNCA)", f)
		}
	}
	for _, f := range []string{"model", "timestamp", "usage.input_tokens", "type", "project_slug"} {
		if IsContentField(f) {
			t.Fatalf("IsContentField(%q) = true: campo legítimo marcado como contenido", f)
		}
	}
	// New rechaza en la frontera cualquier allowlist que declare contenido.
	k := testKey(t)
	for _, bad := range [][]string{
		{"model", "message"},
		{"transcript"},
		{"message.content"},
		{"tool_output"},
	} {
		if _, err := New(bad, nil, k); err == nil {
			t.Fatalf("New aceptó campo de contenido %v en allow (§6.2: el contenido JAMÁS pasa)", bad)
		}
	}
	if _, err := New(nil, []string{"message"}, k); err == nil {
		t.Fatal("New aceptó campo de contenido en hash")
	}
	if _, err := New([]string{"model"}, nil, nil); err == nil {
		t.Fatal("New aceptó construir sin clave local")
	}
}

func TestParseErrorD1(t *testing.T) {
	raw := []byte(`{"type":"usage","message":"Bearer FAKE_TOKEN_secreto_y_contenido_completo`)

	pe := NewParseError(1234, raw, errUnexpectedEnd{})
	msg := pe.Error()

	// D1: la línea cruda JAMÁS aparece — ni completa ni fragmentos suyos.
	if strings.Contains(msg, string(raw)) {
		t.Fatalf("el error contiene la línea cruda (D1): %s", msg)
	}
	if strings.Contains(msg, "FAKE_TOKEN_secreto") {
		t.Fatalf("el error contiene el secreto de la línea (D1): %s", msg)
	}
	// Registra offset y hash del elemento (§6.2: "offset/hash de posición").
	if !strings.Contains(msg, "offset 1234") {
		t.Fatalf("el error no registra el offset: %s", msg)
	}
	if pe.ElemHash == "" || len(pe.ElemHash) != 32 {
		t.Fatalf("element hash inválido: %q", pe.ElemHash)
	}
	// Estable: mismo raw → mismo hash (identificación reproducible).
	if NewParseError(1, raw, nil).ElemHash != pe.ElemHash {
		t.Fatal("element hash inestable")
	}
	// La causa corta del parser sí está (diagnóstico sin fuga).
	if !strings.Contains(msg, "fin inesperado") {
		t.Fatalf("el error no conserva la causa corta: %s", msg)
	}
}

type errUnexpectedEnd struct{}

func (errUnexpectedEnd) Error() string { return "fin inesperado de la entrada JSON" }

func TestMarcadorRotacion(t *testing.T) {
	attrs := MarkHashKeyRotated(map[string]any{"status_reason": "x"})
	if attrs[AttrHashKeyRotated] != true {
		t.Fatal("marcador hash_key_rotated ausente (R8)")
	}
	if !HashKeyRotated(attrs) {
		t.Fatal("HashKeyRotated no lee el marcador")
	}
	if HashKeyRotated(map[string]any{}) {
		t.Fatal("HashKeyRotated true en attrs sin marcador")
	}
	// nil-safe.
	attrs2 := MarkHashKeyRotated(nil)
	if attrs2[AttrHashKeyRotated] != true {
		t.Fatal("MarkHashKeyRotated(nil) no crea el mapa")
	}
}

func TestFronteraDocumentoLimites(t *testing.T) {
	// Documenta la frontera de las 3 capas (§6.2): los NOMBRES DE CREDENCIAL
	// (api_key, token, secret, password, key, authorization) ya NO pueden
	// declararse en allow/hash — New los rechaza EN CONSTRUCCIÓN, la frontera
	// rota ni siquiera se puede construir (antes: se construía y había que
	// confiar en la capa de patrones + canario).
	k := testKey(t)

	// Caso 1: credencial declarada en allow o hash → rechazo en construcción.
	for _, bad := range []string{"api_key", "token", "secret", "password", "key", "authorization"} {
		if _, err := New([]string{bad}, nil, k); err == nil {
			t.Fatalf("New aceptó la credencial %q en allow — la frontera rota debe rechazarse en construcción (§6.2)", bad)
		}
		if _, err := New(nil, []string{bad}, k); err == nil {
			t.Fatalf("New aceptó la credencial %q en hash (§6.2)", bad)
		}
	}

	// Caso 2: lo que la red anterior NO cubre — un secreto de texto libre
	// cargado en un campo con nombre legítimo declarado por error. NADA en
	// redact lo detiene (ni la capa de patrones 3.ª): el canario de barrido
	// del buffer es el GATE (§9.2); cualquier extensión de la allowlist que
	// deje pasar secretos hace fallar TestCanarioPrivacidad.
	r, err := New([]string{"note"}, nil, k) // frontera ROTA a propósito (nombre legítimo)
	if err != nil {
		t.Fatal(err)
	}
	out := r.Redact(map[string]any{"note": "CANARIO_FREEFORM_secreto_libre"})
	if out["note"] != "CANARIO_FREEFORM_secreto_libre" {
		t.Fatalf("comportamiento documentado cambió: %v", out["note"])
	}
}
